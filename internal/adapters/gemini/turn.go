package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
)

func configureTurn(env task.Environment, model string, maxTokens int, file *fileTurn) (string, error) {
	core := []string{}
	servers := map[string]any{}
	policy := "[[rule]]\ntoolName=\"*\"\ndecision=\"deny\"\npriority=900\n"
	if file != nil {
		// The fixed native MCP launcher sanitizes model credentials. Explicit
		// empty overrides would reintroduce those variable names into tools.
		vars := map[string]string{"REPORT_RESULT": file.result, "REPORT_PREVIOUS": file.previous}
		if len(file.skills) == 1 {
			core = append(core, "activate_skill")
			paths, _ := json.Marshal(map[string]string{file.skills[0].Name: file.skills[0].Manifest})
			vars["AGENTMOOR_SKILLS"] = string(paths)
			policy += "\n[[rule]]\ntoolName=\"activate_skill\"\nargsPattern='\"name\":\"" + file.skills[0].Name + "\"'\ndecision=\"allow\"\npriority=999\n"
		}
		servers["report"] = map[string]any{"command": file.tool, "cwd": env.Workspace, "includeTools": []string{"render"}, "timeout": 15000, "env": vars}
		policy += "\n[[rule]]\ntoolName=\"render\"\nmcpName=\"report\"\ndecision=\"allow\"\npriority=999\n"
	}
	settings := map[string]any{"security": map[string]any{"auth": map[string]any{"selectedType": "gemini-api-key"}},
		"general": map[string]any{"disableAutoUpdate": true}, "privacy": map[string]any{"usageStatisticsEnabled": false}, "telemetry": map[string]any{"enabled": false},
		"hooksConfig": map[string]any{"enabled": false}, "tools": map[string]any{"core": core}, "skills": map[string]any{"enabled": len(core) > 0, "disabled": []string{"skill-creator", "antigravity-support"}},
		"mcpServers": servers, "modelConfigs": map[string]any{"customOverrides": []any{map[string]any{"match": map[string]any{"model": model}, "modelConfig": map[string]any{"generateContentConfig": map[string]any{
			"maxOutputTokens": maxTokens, "thinkingConfig": map[string]any{"thinkingBudget": 0, "includeThoughts": false}}}}}}}
	raw, err := json.Marshal(settings)
	if err != nil {
		return "", err
	}
	if err := writePrivateFile(filepath.Join(env.Home, ".gemini", "settings.json"), raw); err != nil {
		return "", err
	}
	path := filepath.Join(env.Home, ".gemini", "agentmoor-policy.toml")
	return path, writePrivateFile(path, []byte(policy))
}

func runTurn(ctx context.Context, env task.Environment, id string, prompt []byte, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) {
		return task.Execution{}, fmt.Errorf("Gemini requires private absolute allocation paths")
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return task.Execution{}, err
	}
	work, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return task.Execution{}, err
	}
	env.Home, env.Workspace = home, work
	for _, pair := range [][2]string{{home, work}, {work, home}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return task.Execution{}, fmt.Errorf("Gemini private home and business workspace must be separate allocations")
		}
	}
	vars, model, maxTokens, err := modelEnvironment(env)
	if err != nil {
		return task.Execution{}, err
	}
	for _, name := range []string{".gemini", "tmp", "config", "data", "state", "cache"} {
		if err := privateDirectory(home, filepath.Join(home, name)); err != nil {
			return task.Execution{}, err
		}
	}
	controller := filepath.Join(home, "controller")
	if err := os.Mkdir(controller, 0700); err != nil {
		return task.Execution{}, fmt.Errorf("Gemini requires a fresh private controller: %w", err)
	}
	if file != nil {
		if _, err := os.Lstat(filepath.Join(work, file.result)); !os.IsNotExist(err) {
			return task.Execution{}, fmt.Errorf("Gemini requires a fresh report file")
		}
	}
	policy, err := configureTurn(env, model, maxTokens, file)
	if err != nil {
		return task.Execution{}, err
	}
	var skillBefore [32]byte
	if file != nil {
		skillBefore, err = skillDigest(file.skills)
		if err != nil {
			return task.Execution{}, err
		}
	}
	args := []string{"--skip-trust", "--admin-policy", policy, "--allowed-mcp-server-names", "report", "--model", model, "--output-format", "stream-json"}
	var previous []byte
	var history string
	if restore != nil {
		staging := filepath.Join(home, "restored-history")
		if err := restore.Files(staging); err != nil {
			return task.Execution{}, err
		}
		name, original, old, err := assignedJournal(staging, id)
		if err != nil {
			return task.Execution{}, err
		}
		if err := validatePinnedHistory(old, file); err != nil {
			return task.Execution{}, err
		}
		previous = original
		// The fixed CLI allocates its own project slug. This metadata-only call
		// uses our controller, never the old asset cwd or customer workspace.
		if err := adapter.RunCLI(ctx, env.Executable, controller, vars, io.Discard, 64<<10, "--skip-trust", "--list-sessions"); err != nil {
			return task.Execution{}, err
		}
		history, err = projectHistory(filepath.Join(home, ".gemini"), controller)
		if err != nil {
			return task.Execution{}, err
		}
		if err := privateDirectory(home, history); err != nil {
			return task.Execution{}, err
		}
		if err := writePrivateFile(filepath.Join(history, name), previous); err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--resume", id)
	} else {
		args = append(args, "--session-id", id)
	}
	var output bytes.Buffer
	if err := adapter.RunCLIInput(ctx, env.Executable, controller, vars, bytes.NewReader(prompt), &output, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	trace, err := parseTurn(output.Bytes(), id, model, prompt, file)
	if err != nil {
		return task.Execution{}, err
	}
	if history == "" {
		history, err = projectHistory(filepath.Join(home, ".gemini"), controller)
	}
	if err != nil {
		return task.Execution{}, err
	}
	_, raw, journal, err := assignedJournal(history, id)
	if err != nil {
		return task.Execution{}, err
	}
	if err := verifyJournal(raw, journal, previous, trace, prompt, file); err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		after, err := skillDigest(file.skills)
		if err != nil || after != skillBefore {
			return task.Execution{}, fmt.Errorf("Gemini changed its original assigned skill package")
		}
		info, err := os.Lstat(filepath.Join(work, file.result))
		if err != nil || !info.Mode().IsRegular() {
			return task.Execution{}, fmt.Errorf("Gemini report tool did not produce a fresh regular file")
		}
	}
	return task.Execution{Text: trace.text, SessionID: id, HistoryDir: history}, nil
}
