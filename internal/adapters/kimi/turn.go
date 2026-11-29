package kimi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
)

func configureTurn(env task.Environment, m task.ModelConfig, file *fileTurn) (string, error) {
	native := filepath.Join(env.Home, ".kimi-code")
	if err := os.Mkdir(native, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	real, err := filepath.EvalSymlinks(native)
	if err != nil || real != native {
		return "", fmt.Errorf("Kimi native home must stay private")
	}
	entries, err := os.ReadDir(native)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.Name() != "skills" || !entry.IsDir() {
			return "", fmt.Errorf("Kimi native home contains unassigned configuration or state")
		}
	}
	skills := filepath.Join(native, "skills")
	if err := os.Mkdir(skills, 0700); err != nil && !os.IsExist(err) {
		return "", err
	}
	real, err = filepath.EvalSymlinks(skills)
	if err != nil || real != skills {
		return "", fmt.Errorf("Kimi native skills must stay private")
	}
	entries, err = os.ReadDir(skills)
	if err != nil {
		return "", err
	}
	if (file == nil || len(file.skills) == 0) && len(entries) != 0 {
		return "", fmt.Errorf("Kimi has unassigned private skills")
	}
	profile, prompt, tools := textProfile, textPrompt, "[]"
	steps := 1
	if file != nil {
		profile, prompt, tools, steps = fileProfile, filePrompt, "[mcp__report__render]", 8
		if len(file.skills) == 1 {
			tools = "[Skill, mcp__report__render]"
		}
		vars := map[string]string{"REPORT_RESULT": file.result, "REPORT_PREVIOUS": file.previous}
		if len(file.skills) == 1 {
			raw, _ := json.Marshal(map[string]string{file.skills[0].Name: file.skills[0].Manifest})
			vars["AGENTMOOR_SKILLS"] = string(raw)
		}
		// Native 2.8.1 merges the explicit MCP env with its parent. Do not insert
		// empty credential names: the parent holds only this run's delegated key.
		raw, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"report": map[string]any{"transport": "stdio", "command": file.tool, "cwd": env.Workspace,
			"enabledTools": []string{"render"}, "toolTimeoutMs": 15000, "startupTimeoutMs": 10000, "env": vars}}})
		if err := writePrivateFile(filepath.Join(native, "mcp.json"), raw); err != nil {
			return "", err
		}
	}
	config := "default_model=\"agentmoor\"\ntelemetry=false\nauto_session_title=false\nbuiltin_product_skills=false\nmerge_all_available_skills=false\nhooks=[]\n" +
		"[providers.agentmoor]\ntype=\"openai\"\nbase_url=" + strconv.Quote(m.BaseURL) + "\napi_key_env=\"OPENAI_API_KEY\"\n" +
		"[models.agentmoor]\nprovider=\"agentmoor\"\nmodel=" + strconv.Quote(m.Model) + "\nmax_context_size=262144\nmax_output_size=" + strconv.Itoa(m.MaxOutputTokens) + "\ncapabilities=[\"tool_use\"]\n" +
		"[thinking]\nenabled=false\n[tools]\ndisabled=[\"select_tools\"]\n[workspace]\nrequire_trust=true\n" +
		"[loop_control]\nmax_steps_per_turn=" + strconv.Itoa(steps) + "\nmax_attempts_per_step=1\n[watch]\nenabled=false\n[task]\nkeep_alive_on_exit=false\nprint_background_mode=\"exit\"\n"
	if file != nil {
		config += "[[permission.rules]]\ndecision=\"allow\"\npattern=\"mcp__report__render\"\n"
		if len(file.skills) == 1 {
			config += "[[permission.rules]]\ndecision=\"allow\"\npattern=" + strconv.Quote("Skill("+file.skills[0].Name+")") + "\n"
		}
	}
	if err := writePrivateFile(filepath.Join(native, "config.toml"), []byte(config)); err != nil {
		return "", err
	}
	agent := "---\nname: " + profile + "\ndescription: AgentMoor approved task profile\ntools: " + tools + "\ndisallowedTools: [select_tools]\nsubagents: []\n---\n" + prompt + "\n"
	path := filepath.Join(native, profile+".md")
	return path, writePrivateFile(path, []byte(agent))
}

func runTurn(ctx context.Context, env task.Environment, assigned, prompt string, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if len(prompt) > 64<<10 || strings.TrimSpace(prompt) == "" || strings.ContainsRune(prompt, '\x00') || goalCommand(prompt) || (file == nil && len(env.Skills) != 0) {
		return task.Execution{}, fmt.Errorf("unsupported Kimi task prompt or text pins")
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
			return task.Execution{}, fmt.Errorf("Kimi requires a fresh report file")
		}
	}
	var pinBefore [32]byte
	if file != nil {
		pinBefore, err = skillDigest(file.skills)
		if err != nil {
			return task.Execution{}, err
		}
	}
	profile, err := configureTurn(env, model, file)
	if err != nil {
		return task.Execution{}, err
	}
	history := filepath.Join(env.Home, ".kimi-code", "sessions")
	var before typedProof
	args := []string{"--skills-dir", filepath.Join(env.Home, ".kimi-code", "skills"), "-m", modelAlias, "--output-format", "stream-json"}
	if restore != nil {
		if err := restore.Files(history); err != nil {
			return task.Execution{}, err
		}
		directory, err := assignedSession(ctx, history, assigned, env.ControlDir)
		if err != nil {
			return task.Execution{}, err
		}
		if err := onlyAssignedHistory(ctx, history, directory); err != nil {
			return task.Execution{}, err
		}
		before, err = inspectTypedSession(ctx, directory, assigned, env.ControlDir, model.Model, file)
		if err != nil {
			return task.Execution{}, fmt.Errorf("Kimi restored session: %w", err)
		}
		args = append(args, "-S", assigned)
	} else {
		args = append(args, "--agent-file", profile)
	}
	args = append(args, "-p", prompt)
	var stdout bytes.Buffer
	if err := adapter.RunCLI(ctx, env.Executable, env.ControlDir, modelEnvironment(env, model), &stdout, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	trace, err := parseTypedResult(stdout.Bytes(), assigned, file)
	if err != nil {
		return task.Execution{}, err
	}
	directory, err := assignedSession(ctx, history, trace.id, env.ControlDir)
	if err != nil {
		return task.Execution{}, err
	}
	after, err := inspectTypedSession(ctx, directory, trace.id, env.ControlDir, model.Model, file)
	if err != nil {
		return task.Execution{}, fmt.Errorf("Kimi completed session: %w", err)
	}
	if err := verifyTypedTurn(after, before, trace, prompt, restore != nil, file); err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		digest, err := skillDigest(file.skills)
		if err != nil || digest != pinBefore {
			return task.Execution{}, fmt.Errorf("Kimi changed its original assigned skill package")
		}
		info, err := os.Lstat(filepath.Join(env.Workspace, file.result))
		if err != nil || !info.Mode().IsRegular() {
			return task.Execution{}, fmt.Errorf("Kimi report tool did not produce a fresh regular file")
		}
	}
	return task.Execution{Text: trace.text, SessionID: trace.id, HistoryDir: history}, nil
}
