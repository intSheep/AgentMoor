package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
)

func (a Adapter) ExecuteTask(ctx context.Context, env task.Environment, spec task.Spec) (task.Execution, error) {
	return runText(ctx, env, uuid.NewString(), spec.Prompt(), nil)
}

func (a Adapter) ContinueTask(ctx context.Context, env task.Environment, id, message string, restore task.RestoreHistory) (task.Execution, error) {
	if !nativeID(id) || restore == nil {
		return task.Execution{}, fmt.Errorf("Pi continuation requires a valid native ID and pinned history")
	}
	return runText(ctx, env, id, []byte(message), restore)
}

func runText(ctx context.Context, env task.Environment, id string, prompt []byte, restore task.RestoreHistory) (task.Execution, error) {
	if len(env.Skills) != 0 {
		return task.Execution{}, fmt.Errorf("Pi text turns do not load pinned skills")
	}
	return runTurn(ctx, env, id, prompt, restore, nil)
}

func runTurn(ctx context.Context, env task.Environment, id string, prompt []byte, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) {
		return task.Execution{}, fmt.Errorf("Pi requires private absolute allocation paths")
	}
	work, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return task.Execution{}, err
	}
	model, err := modelSettings(env)
	if err != nil {
		return task.Execution{}, err
	}
	piDir := filepath.Join(env.Home, ".pi")
	if err := privateDirectory(env.Home, piDir); err != nil {
		return task.Execution{}, err
	}
	agentDir := filepath.Join(piDir, "agent")
	if err := privateDirectory(env.Home, agentDir); err != nil {
		return task.Execution{}, err
	}
	modelConfig := map[string]any{"providers": map[string]any{"agentmoor": map[string]any{
		"baseUrl": model.BaseURL, "api": "openai-completions", "apiKey": "$OPENAI_API_KEY",
		"models": []any{map[string]any{"id": model.Model, "name": model.Model, "reasoning": false, "input": []string{"text"},
			"contextWindow": 128000, "maxTokens": model.MaxOutputTokens,
			"cost": map[string]int{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0}}},
	}}}
	settings, err := json.Marshal(modelConfig)
	if err != nil {
		return task.Execution{}, err
	}
	if err := writePrivateFile(filepath.Join(agentDir, "models.json"), settings); err != nil {
		return task.Execution{}, err
	}
	history := filepath.Join(agentDir, "sessions")
	args := []string{"--mode", "json", "--provider", "agentmoor", "--model", model.Model,
		"--agent-dir", agentDir, "--session-dir", history,
		"--no-tools", "--no-extensions", "--no-mcp", "--no-skills", "--no-prompt-templates",
		"--no-themes", "--no-context-files", "--no-approve", "--offline"}
	if file != nil {
		args = []string{"--mode", "json", "--provider", "agentmoor", "--model", model.Model,
			"--agent-dir", agentDir, "--session-dir", history,
			"--tools", "read,mcp__report__render", "--no-extensions", "--extension", "builtin:mcp", "--no-skills", "--no-prompt-templates",
			"--no-themes", "--no-context-files", "--no-approve", "--offline"}
		if err := file.configure(agentDir, work); err != nil {
			return task.Execution{}, err
		}
		for _, skill := range file.skills {
			args = append(args, "--skill", skill.Manifest)
		}
	}
	if restore != nil {
		if err := restore.Files(history); err != nil {
			return task.Execution{}, err
		}
		file, err := assignedTranscript(ctx, history, id, work)
		if err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--session", file)
	} else {
		args = append(args, "--session-id", id)
	}
	vars := []string{"HOME=" + env.Home, "PI_CODING_AGENT_DIR=" + agentDir, "PI_OFFLINE=1", "OPENAI_API_KEY=" + model.APIKey}
	if model.CAFile != "" {
		vars = append(vars, "NODE_EXTRA_CA_CERTS="+model.CAFile)
	}
	var output bytes.Buffer
	if err := adapter.RunCLIInput(ctx, env.Executable, work, vars, bytes.NewReader(prompt), &output, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	var text string
	if file == nil {
		text, err = textResult(output.Bytes(), id, work)
	} else {
		text, err = fileResult(output.Bytes(), id, work)
	}
	if err != nil {
		return task.Execution{}, err
	}
	if _, err := assignedTranscript(ctx, history, id, work); err != nil {
		return task.Execution{}, err
	}
	return task.Execution{Text: text, SessionID: id, HistoryDir: history}, nil
}

func textResult(raw []byte, id, workspace string) (string, error) {
	var text string
	var header, active, successful, ended, settled bool
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var event struct {
			sessionHeader
			Aborted   *bool           `json:"aborted"`
			WillRetry *bool           `json:"willRetry"`
			Message   json.RawMessage `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil || event.Type == "" || settled {
			return "", fmt.Errorf("invalid Pi JSON event stream")
		}
		if !header && event.Type != "session" {
			return "", fmt.Errorf("Pi omitted the assigned session header")
		}
		switch event.Type {
		case "session":
			if header || event.Version != 3 || event.ID != id || event.CWD != workspace {
				return "", fmt.Errorf("Pi returned a different session identity or workspace")
			}
			header = true
		case "agent_start":
			if active {
				return "", fmt.Errorf("Pi started overlapping agent runs")
			}
			active = true
			successful, ended = false, false
		case "message_end":
			// System messages use string content, while assistant messages use
			// content blocks. Only decode the assistant's authoritative result.
			var role struct{ Role string }
			if json.Unmarshal(event.Message, &role) != nil || role.Role == "" {
				return "", fmt.Errorf("Pi returned an invalid message")
			}
			if role.Role != "assistant" {
				if role.Role == "system" || role.Role == "user" {
					continue
				}
				return "", fmt.Errorf("Pi text turn returned a tool or unsupported message")
			}
			if !active {
				return "", fmt.Errorf("Pi returned text outside an active run")
			}
			var message struct {
				StopReason string `json:"stopReason"`
				Content    []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
			}
			if json.Unmarshal(event.Message, &message) != nil {
				return "", fmt.Errorf("Pi returned invalid assistant content")
			}
			var parts []string
			for _, part := range message.Content {
				if part.Type != "text" {
					return "", fmt.Errorf("Pi text turn returned non-text assistant content")
				}
				parts = append(parts, part.Text)
			}
			text = strings.Join(parts, "")
			successful = message.StopReason == "stop" && strings.TrimSpace(text) != ""
		case "agent_end":
			if !active {
				return "", fmt.Errorf("Pi ended an inactive agent run")
			}
			active = false
			ended = event.WillRetry != nil && !*event.WillRetry
		case "agent_settled":
			if event.Aborted == nil || *event.Aborted || active || !successful || !ended {
				return "", fmt.Errorf("Pi returned no successful settled text turn")
			}
			settled = true
		case "error", "extension_error", "tool_execution_start", "tool_execution_update", "tool_execution_end":
			return "", fmt.Errorf("Pi reported a runtime error")
		}
	}
	if scanner.Err() != nil || !header || !settled {
		return "", fmt.Errorf("Pi returned an incomplete text turn")
	}
	return text, nil
}
