package opencode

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
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/task"
)

func (a Adapter) ExecuteTask(ctx context.Context, env task.Environment, spec task.Spec) (task.Execution, error) {
	if len(env.Skills) != 0 {
		return task.Execution{}, fmt.Errorf("OpenCode text turns do not load skill pins")
	}
	return runTurn(ctx, env, spec.Prompt(), "", nil, nil)
}

func (a Adapter) ContinueTask(ctx context.Context, env task.Environment, id, message string, restore task.RestoreHistory) (task.Execution, error) {
	if !sessionfile.OpenCodeID.MatchString(id) || restore == nil || len(env.Skills) != 0 {
		return task.Execution{}, fmt.Errorf("OpenCode continuation requires pinned history and no text skill pins")
	}
	return runTurn(ctx, env, []byte(message), id, restore, nil)
}

func runTurn(ctx context.Context, env task.Environment, prompt []byte, id string, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) {
		return task.Execution{}, fmt.Errorf("OpenCode requires private absolute allocation paths")
	}
	workspace, err := filepath.EvalSymlinks(env.Workspace)
	if err != nil {
		return task.Execution{}, err
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		return task.Execution{}, err
	}
	env.Home = home
	// A task's private database and configuration must also be used by its exporter.
	cfg, vars, model, err := modelConfiguration(env)
	if err != nil {
		return task.Execution{}, err
	}
	strict := file != nil || env.Model != nil
	if strict {
		for key, value := range map[string]any{"snapshot": false, "lsp": false, "formatter": false, "share": "disabled", "autoupdate": false} {
			cfg[key] = value
		}
	}
	if file != nil {
		file.configure(cfg, workspace)
	}
	vars, err = configurationEnvironment(vars, cfg)
	if err != nil {
		return task.Execution{}, err
	}
	args := []string{"run", "--pure", "--model", model, "--format", "json", "--title", "AgentMoor task"}
	var previous nativeExport
	if restore != nil {
		if err := restore.NativeDatabase(filepath.Join(env.Home, "data")); err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--session", id)
		if strict {
			dir, err := os.MkdirTemp(env.Home, ".previous-export-")
			if err != nil {
				return task.Execution{}, err
			}
			defer os.RemoveAll(dir)
			if err := exportSession(ctx, env.Executable, workspace, vars, dir, id); err != nil {
				return task.Execution{}, err
			}
			previous, err = readExport(filepath.Join(dir, id+".json"), id, workspace)
			if err != nil {
				return task.Execution{}, err
			}
		}
	}
	var out bytes.Buffer
	if err := adapter.RunCLIInput(ctx, env.Executable, workspace, vars, bytes.NewReader(prompt), &out, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	var result task.Execution
	var trace *turnTrace
	if strict {
		trace, err = parseNativeTurn(out.Bytes(), id, file)
		if err == nil {
			result = task.Execution{SessionID: trace.id, Text: trace.text}
		}
	} else {
		result, err = decodeTurn(&out)
	}
	if err != nil {
		return task.Execution{}, err
	}
	if id != "" && result.SessionID != id {
		return task.Execution{}, fmt.Errorf("OpenCode native session changed during continuation")
	}
	result.HistoryDir = filepath.Join(env.Home, "export")
	if err = os.Mkdir(result.HistoryDir, 0700); err != nil {
		return task.Execution{}, err
	}
	if err = exportSession(ctx, env.Executable, workspace, vars, result.HistoryDir, result.SessionID); err != nil {
		return task.Execution{}, err
	}
	if strict {
		current, err := readExport(filepath.Join(result.HistoryDir, result.SessionID+".json"), result.SessionID, workspace)
		if err != nil {
			return task.Execution{}, err
		}
		if err := verifyExport(current, previous, trace, prompt, workspace, env.Model != nil); err != nil {
			return task.Execution{}, err
		}
	}
	return result, nil
}

func decodeTurn(r io.Reader) (task.Execution, error) {
	var id string
	var text strings.Builder
	var started, done bool
	dec := json.NewDecoder(r)
	for {
		var e struct {
			Type, SessionID string
			Part            struct{ Text, Reason string }
		}
		err := dec.Decode(&e)
		if err == io.EOF {
			break
		}
		if err != nil {
			return task.Execution{}, err
		}
		if done || (!started && e.Type != "step_start") {
			return task.Execution{}, fmt.Errorf("unexpected OpenCode event order")
		}
		if !sessionfile.OpenCodeID.MatchString(e.SessionID) || (id != "" && e.SessionID != id) {
			return task.Execution{}, fmt.Errorf("unexpected OpenCode session identity")
		}
		id = e.SessionID
		switch e.Type {
		case "step_start":
			if started {
				return task.Execution{}, fmt.Errorf("duplicate OpenCode step")
			}
			started = true
		case "text":
			text.WriteString(e.Part.Text)
		case "reasoning":
		case "step_finish":
			if e.Part.Reason != "stop" {
				return task.Execution{}, fmt.Errorf("OpenCode did not finish a text turn")
			}
			done = true
		default:
			return task.Execution{}, fmt.Errorf("unexpected event in OpenCode text turn")
		}
	}
	if !started || !done || strings.TrimSpace(text.String()) == "" {
		return task.Execution{}, fmt.Errorf("incomplete OpenCode result")
	}
	return task.Execution{SessionID: id, Text: text.String()}, nil
}
