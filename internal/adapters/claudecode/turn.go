package claudecode

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/task"
)

func runTurn(ctx context.Context, env task.Environment, id string, prompt []byte, restore task.RestoreHistory, file *fileTurn) (task.Execution, error) {
	if err := ctx.Err(); err != nil {
		return task.Execution{}, err
	}
	if !filepath.IsAbs(env.Home) || !filepath.IsAbs(env.Workspace) {
		return task.Execution{}, fmt.Errorf("Claude requires private absolute allocation paths")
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
	vars, model, err := modelEnvironment(env)
	if err != nil {
		return task.Execution{}, err
	}
	for _, directory := range []string{".claude", "tmp", "config", "data", "state", "cache"} {
		if err := privateDirectory(home, filepath.Join(home, directory)); err != nil {
			return task.Execution{}, err
		}
	}
	args := []string{"--bare", "--restricted", "--setting-sources", "", "--tools", "", "--strict-mcp-config", "--permission-prompts", "none",
		"--model", model, "--output-format", "stream-json", "--verbose"}
	if file == nil {
		args = append(args, "--mcp-config", `{"mcpServers":{}}`)
	} else {
		if _, err := os.Lstat(filepath.Join(work, file.result)); !os.IsNotExist(err) {
			return task.Execution{}, fmt.Errorf("Claude requires a fresh result file")
		}
		config, err := file.configure(home)
		if err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--mcp-config", config, "--allowedTools", "mcp__report__render")
		if len(file.skills) == 1 {
			args = append(args, "--plugin-dir", filepath.Join(home, "pinned-plugin"))
		}
	}
	var previous []byte
	if restore != nil {
		history := filepath.Join(home, ".claude", "projects", "restored")
		if err := restore.Files(history); err != nil {
			return task.Execution{}, err
		}
		// Validate and freeze the exact original bytes before starting native code.
		// A normalized or rewritten transcript is never used as the baseline.
		previous, _, err = readTranscript(filepath.Join(history, id+".jsonl"), id)
		if err != nil {
			return task.Execution{}, err
		}
		args = append(args, "--resume", filepath.Join(history, id+".jsonl"))
	} else {
		args = append(args, "--session-id", id)
	}
	args = append(args, "-p")
	var output bytes.Buffer
	if err := adapter.RunCLIInput(ctx, env.Executable, work, vars, bytes.NewReader(prompt), &output, 2<<20, args...); err != nil {
		return task.Execution{}, err
	}
	trace, err := parseTurn(output.Bytes(), id, work, model, file)
	if err != nil {
		return task.Execution{}, err
	}
	history, raw, rows, err := assignedTranscript(filepath.Join(home, ".claude", "projects"), id)
	if err != nil {
		return task.Execution{}, err
	}
	if err := verifyTranscript(raw, rows, previous, trace, work, prompt, file); err != nil {
		return task.Execution{}, err
	}
	if file != nil {
		info, err := os.Lstat(filepath.Join(work, file.result))
		if err != nil || !info.Mode().IsRegular() {
			return task.Execution{}, fmt.Errorf("Claude report tool did not produce a fresh regular result")
		}
	}
	return task.Execution{Text: trace.text, SessionID: id, HistoryDir: history}, nil
}
