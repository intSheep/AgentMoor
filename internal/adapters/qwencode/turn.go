package qwencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var bareTools = []string{"read_file", "run_shell_command", "get_goal", "update_goal", "notebook_edit", "edit"}
var metaTools = []string{"skill", "list_agents", "task_stop", "enter_worktree", "exit_worktree", "record_artifact", "tool_search", "report_findings", "tool_call", "agent", "send_message"}

func configureTurn(env task.Environment, file *fileTurn) error {
	native := filepath.Join(env.Home, ".qwen")
	if err := os.Mkdir(native, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	real, err := filepath.EvalSymlinks(native)
	if err != nil || real != native {
		return fmt.Errorf("Qwen native state must stay private")
	}
	entries, err := os.ReadDir(native)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if file == nil || len(file.skills) == 0 || e.Name() != "extensions" || !e.IsDir() {
			return fmt.Errorf("Qwen home contains unassigned native state")
		}
	}
	settings := map[string]any{"general": map[string]any{"enableAutoUpdate": false}, "disableAllHooks": true, "telemetry": map[string]any{"enabled": false}, "context": map[string]any{"fileName": []string{}}, "memory": map[string]any{"enableManagedAutoMemory": false, "enableManagedAutoDream": false, "enableAutoSkill": false, "enableTeamMemory": false, "enableTeamMemorySync": false, "enableStructuredRecall": false}, "tools": map[string]any{"toolSearch": map[string]any{"enabled": false, "threshold": 0}}, "skills": map[string]any{"disabledLevels": []string{"project", "user", "bundled"}}}
	raw, _ := json.Marshal(settings)
	if err := writePrivateFile(filepath.Join(env.Home, "system-settings.json"), raw); err != nil {
		return err
	}
	if err := writePrivateFile(filepath.Join(env.Home, "system-defaults.json"), []byte("{}")); err != nil {
		return err
	}
	for _, name := range []string{"config", "cache", "state", "data", "tmp"} {
		if err := os.Mkdir(filepath.Join(env.Home, name), 0700); err != nil {
			return err
		}
	}
	if err := os.Mkdir(filepath.Join(native, "conversations"), 0700); err != nil {
		return err
	}
	if file != nil && len(file.skills) == 1 {
		extensions := filepath.Join(native, "extensions")
		es, err := os.ReadDir(extensions)
		if err != nil || len(es) != 1 || es[0].Name() != pluginName || !es[0].IsDir() {
			return fmt.Errorf("Qwen requires only its assigned private extension")
		}
		extension := filepath.Join(extensions, pluginName)
		es, err = os.ReadDir(extension)
		if err != nil || len(es) != 1 || es[0].Name() != "skills" || !es[0].IsDir() {
			return fmt.Errorf("Qwen extension contains unassigned configuration")
		}
		raw, _ := json.Marshal(map[string]string{"name": pluginName, "version": pluginVersion})
		if err := writePrivateFile(filepath.Join(extension, "qwen-extension.json"), raw); err != nil {
			return err
		}
	}
	return nil
}

func runTurn(ctx context.Context, env task.Environment, id, prompt string, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if strings.TrimSpace(prompt) == "" || len(prompt) > 64<<10 || strings.ContainsRune(prompt, '\x00') || strings.HasPrefix(strings.TrimSpace(prompt), "/") {
		return task.Execution{}, fmt.Errorf("unsupported Qwen native control prompt")
	}
	var err error
	env, err = privateAllocation(env)
	if err != nil {
		return task.Execution{}, err
	}
	model, err := modelSettings(env)
	if err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		if _, err := os.Lstat(filepath.Join(env.Workspace, file.result)); !os.IsNotExist(err) {
			return task.Execution{}, fmt.Errorf("Qwen requires a fresh report output")
		}
	}
	if err = configureTurn(env, file); err != nil {
		return task.Execution{}, err
	}
	var pin [32]byte
	if file != nil {
		pin, err = skillDigest(file.skills)
		if err != nil {
			return task.Execution{}, err
		}
	}
	args := []string{"--auth-type", "openai", "--model", model.Model, "--advisor", "off", "--workflow-mode", "off", "--output-format", "stream-json", "--chat-recording", "true"}
	left := task.Timeout
	if deadline, ok := ctx.Deadline(); ok {
		left = min(left, time.Until(deadline))
	}
	if left <= 0 {
		return task.Execution{}, context.DeadlineExceeded
	}
	args = append(args, "--max-wall-time", fmt.Sprintf("%ds", int(math.Ceil(left.Seconds()))))
	limit := "0"
	if file != nil {
		limit = "1"
	}
	args = append(args, "--max-tool-calls", limit)
	exclusions := append([]string(nil), bareTools...)
	if file == nil || len(file.skills) == 0 {
		args = append(args, "--bare")
	} else {
		exclusions = append(exclusions, metaTools...)
		args = append(args, "--core-tools", reportName, "--extensions", pluginName)
	}
	args = append(args, "--exclude-tools")
	args = append(args, exclusions...)

	if file != nil {
		// The fixed native client inherits its model environment into MCP. Clear
		// that environment in this approved image executable before FileTool entry.
		// No shell, empty credential override, request-selected command or PATH.
		launch := []string{"-i", "PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + env.Home, "TMPDIR=" + filepath.Join(env.Home, "tmp"), "REPORT_RESULT=" + file.result, "REPORT_PREVIOUS=" + file.previous}
		if len(file.skills) == 1 {
			raw, _ := json.Marshal(map[string]string{file.skills[0].Name: file.skills[0].Manifest})
			launch = append(launch, "AGENTMOOR_SKILLS="+string(raw))
		}
		launch = append(launch, file.tool)
		raw, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"report": map[string]any{"command": "/usr/bin/env", "args": launch, "cwd": env.Workspace, "includeTools": []string{"render"}, "trust": true}}})
		path := filepath.Join(env.Home, "mcp.json")
		if err := writePrivateFile(path, raw); err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--mcp-config", path, "--allowed-mcp-server-names", "report")
	}
	history := filepath.Join(env.Home, ".qwen", "projects")
	var before journalProof
	if restore != nil {
		if err := restore.Files(history); err != nil {
			return task.Execution{}, err
		}
		_, raw, err := assignedSession(ctx, history, id, env.ControlDir)
		if err != nil {
			return task.Execution{}, err
		}
		before, err = inspectJournal(ctx, raw, id, env.ControlDir, model.Model, file)
		if err != nil {
			return task.Execution{}, fmt.Errorf("Qwen restored session: %w", err)
		}
		args = append(args, "--resume", id)
	} else {
		args = append(args, "--session-id", id)
	}
	if file != nil && len(file.skills) == 1 {
		prompt = "/" + pluginName + ":" + file.skills[0].Name + " " + prompt
	}
	var out bytes.Buffer
	if err = adapter.RunCLIInput(ctx, env.Executable, env.ControlDir, modelEnvironment(env, model), strings.NewReader(prompt), &out, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	trace, err := parseResult(out.Bytes(), id, env.ControlDir, model.Model, file)
	if err != nil {
		return task.Execution{}, err
	}
	_, raw, err := completedSession(ctx, history, id, env.ControlDir)
	if err != nil {
		return task.Execution{}, err
	}
	after, err := inspectJournal(ctx, raw, id, env.ControlDir, model.Model, file)
	if err != nil {
		return task.Execution{}, fmt.Errorf("Qwen completed session: %w", err)
	}
	if err = verifyJournal(after, before, trace, prompt, restore != nil, file); err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		after, err := skillDigest(file.skills)
		if err != nil || after != pin {
			return task.Execution{}, fmt.Errorf("Qwen changed its original assigned Skill package")
		}
		info, err := os.Lstat(filepath.Join(env.Workspace, file.result))
		if err != nil || !info.Mode().IsRegular() {
			return task.Execution{}, fmt.Errorf("Qwen did not produce a fresh regular report")
		}
	}
	return task.Execution{Text: trace.text, SessionID: id, HistoryDir: history}, nil
}
