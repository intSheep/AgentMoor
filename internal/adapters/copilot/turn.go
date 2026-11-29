package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
)

func configureTurn(env task.Environment, file *fileTurn) error {
	native := filepath.Join(env.Home, ".copilot")
	if err := os.Mkdir(native, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	real, err := filepath.EvalSymlinks(native)
	if err != nil || real != native {
		return fmt.Errorf("Copilot native state must stay private")
	}
	entries, err := os.ReadDir(native)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if file == nil || len(file.skills) == 0 || e.Name() != "pinned-plugin" || !e.IsDir() {
			return fmt.Errorf("Copilot native home contains unassigned state")
		}
	}
	settings := map[string]any{"autoUpdate": false, "remoteExport": false, "ide": map[string]any{"autoConnect": false}, "toolSearch": false, "contextManagementTools": false, "disableAllHooks": true, "imageGeneration": false, "askUser": false, "sessionManagementTools": map[string]any{"enabled": false}, "disabledSkills": []string{"customize-cloud-agent", "github-pr-media", "pr-stack"}, "ignoredSkillsLocations": []string{env.Workspace, filepath.Join(env.Home, ".agents", "skills")}}
	raw, _ := json.Marshal(settings)
	if err := writePrivateFile(filepath.Join(native, "settings.json"), raw); err != nil {
		return err
	}
	if file != nil && len(file.skills) == 1 {
		plugin := filepath.Join(native, "pinned-plugin")
		entries, err := os.ReadDir(plugin)
		if err != nil || len(entries) != 1 || entries[0].Name() != "skills" || !entries[0].IsDir() {
			return fmt.Errorf("Copilot wrapper may contain only the original assigned skill before configuration")
		}
		descriptor := filepath.Join(plugin, ".claude-plugin")
		if err := os.Mkdir(descriptor, 0700); err != nil {
			return err
		}
		raw, _ := json.Marshal(map[string]string{"name": pluginName, "version": pluginVersion, "description": "Explicit assigned AgentMoor skill"})
		if err := writePrivateFile(filepath.Join(descriptor, "plugin.json"), raw); err != nil {
			return err
		}
	}
	for _, name := range []string{"cache", "gh", "config", "state", "data", "tmp"} {
		if err := os.Mkdir(filepath.Join(env.Home, name), 0700); err != nil {
			return err
		}
	}
	return nil
}
func runTurn(ctx context.Context, env task.Environment, id, prompt string, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if len(prompt) > 64<<10 || strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, '\x00') || strings.HasPrefix(strings.TrimSpace(prompt), "/") {
		return task.Execution{}, fmt.Errorf("unsupported Copilot native control prompt")
	}
	var err error
	developmentController := env.Model == nil && file == nil && env.ControlDir == ""
	if developmentController {
		if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) {
			return task.Execution{}, fmt.Errorf("Copilot development allocations must be absolute")
		}
		home, err := filepath.EvalSymlinks(env.Home)
		if err != nil {
			return task.Execution{}, err
		}
		root, err := os.OpenRoot(home)
		if err != nil {
			return task.Execution{}, err
		}
		err = root.Mkdir("controller", 0700)
		root.Close()
		if err != nil {
			return task.Execution{}, err
		}
		env.Home = home
		env.ControlDir = filepath.Join(home, "controller")
	}
	env, err = privateAllocation(env, developmentController)
	if err != nil {
		return task.Execution{}, err
	}
	m, err := modelSettings(env)
	if err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		if _, err := os.Lstat(filepath.Join(env.Workspace, file.result)); !os.IsNotExist(err) {
			return task.Execution{}, fmt.Errorf("Copilot requires a fresh report output")
		}
	}
	if err := configureTurn(env, file); err != nil {
		return task.Execution{}, err
	}
	var pinBefore [32]byte
	if file != nil {
		pinBefore, err = skillDigest(file.skills)
		if err != nil {
			return task.Execution{}, err
		}
	}
	history := filepath.Join(env.Home, ".copilot", "session-state")
	var before journalProof
	args := []string{"--no-auto-update", "--disable-client-telemetry", "--disable-builtin-mcps", "--no-ask-user", "--no-bash-env", "--no-experimental", "--sync-session=off", "--log-level", "none", "--dynamic-retrieval", "skills=off", "--secret-env-vars", "COPILOT_PROVIDER_API_KEY", "--model", m.Model, "--output-format", "json"}
	tools := []string{"agentmoor_no_builtin_tools"}
	if file != nil {
		tools = []string{reportName}
		if len(file.skills) == 1 {
			tools = append(tools, "skill")
			args = append(args, "--plugin-dir", filepath.Join(env.Home, ".copilot", "pinned-plugin"))
		} else {
			args = append(args, "--no-custom-instructions")
		}
		vars := map[string]string{"REPORT_RESULT": file.result, "REPORT_PREVIOUS": file.previous}
		if len(file.skills) == 1 {
			raw, _ := json.Marshal(map[string]string{file.skills[0].Name: file.skills[0].Manifest})
			vars["AGENTMOOR_SKILLS"] = string(raw)
		}
		raw, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"report": map[string]any{"type": "local", "command": file.tool, "cwd": env.Workspace, "tools": []string{"render"}, "env": vars}}})
		path := filepath.Join(env.Home, ".copilot", "mcp-config.json")
		if err := writePrivateFile(path, raw); err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--additional-mcp-config", "@"+path, "--allow-tool", "report(render)")
	} else {
		args = append(args, "--no-custom-instructions")
	}
	args = append(args, "--available-tools")
	args = append(args, tools...)
	if restore != nil {
		if err := restore.Files(history); err != nil {
			return task.Execution{}, err
		}
		if err := onlyAssignedHistory(history, id); err != nil {
			return task.Execution{}, err
		}
		dir, err := assignedSession(ctx, history, id)
		if err != nil {
			return task.Execution{}, err
		}
		raw, err := readSession(ctx, dir, id)
		if err != nil {
			return task.Execution{}, err
		}
		before, err = inspectJournal(ctx, raw, id, m.Model, file)
		if err != nil {
			return task.Execution{}, fmt.Errorf("Copilot restored session: %w", err)
		}
		args = append(args, "--resume", id)
	} else {
		args = append(args, "--session-id", id)
	}
	args = append(args, "-p", prompt)
	var out bytes.Buffer
	if err := adapter.RunCLI(ctx, env.Executable, env.ControlDir, modelEnvironment(env, m), &out, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	trace, err := parseResult(out.Bytes(), id, m.Model, prompt, file)
	if err != nil {
		return task.Execution{}, err
	}
	dir, err := assignedSession(ctx, history, id)
	if err != nil {
		return task.Execution{}, err
	}
	raw, err := readSession(ctx, dir, id)
	if err != nil {
		return task.Execution{}, err
	}
	after, err := inspectJournal(ctx, raw, id, m.Model, file)
	if err != nil {
		return task.Execution{}, fmt.Errorf("Copilot completed session: %w", err)
	}
	if err := verifyJournal(after, before, trace, prompt, env.ControlDir, restore != nil, file); err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		after, err := skillDigest(file.skills)
		if err != nil || after != pinBefore {
			return task.Execution{}, fmt.Errorf("Copilot changed its original assigned skill package")
		}
		info, err := os.Lstat(filepath.Join(env.Workspace, file.result))
		if err != nil || !info.Mode().IsRegular() {
			return task.Execution{}, fmt.Errorf("Copilot did not produce a fresh regular report")
		}
	}
	return task.Execution{SessionID: id, Text: trace.text, HistoryDir: history}, nil
}
