package claudecode

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func fixedTestModel() *task.ModelConfig {
	return &task.ModelConfig{Protocol: task.ModelMessages, BaseURL: "http://127.0.0.1:1", Model: "claude-sonnet-4-6", APIKey: "synthetic-test-token", MaxOutputTokens: 1024, FileTool: "/usr/bin/true"}
}

func TestMalformedOriginalHistoryIsRejectedBeforeNativeStarts(t *testing.T) {
	stdout := fixture(t, "file-0-stdout.jsonl")
	id, _, _ := initIdentity(t, stdout)
	raw := fixture(t, "file-0-native.jsonl")
	rows := objects(t, raw)
	for _, row := range rows {
		if row["type"] == "assistant" {
			rows = append(rows, row)
			break
		}
	}
	tools, home, work := t.TempDir(), t.TempDir(), t.TempDir()
	marker := filepath.Join(tools, "NATIVE_STARTED")
	exe := filepath.Join(tools, "fake-claude")
	program := "#!/bin/sh\nprintf started > " + shellQuote(marker) + "\nexit 99\n"
	if err := os.WriteFile(exe, []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := New().ContinueTask(t.Context(), task.Environment{Home: home, Workspace: work, Executable: exe, Model: fixedTestModel()}, id, "continue", fileRestore{id: id, raw: encodeRows(t, rows)})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("original validation error = %v", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("native code started before validating the original raw transcript")
	}
}

func TestNativeCannotRewriteOriginalHistoryThenUseItsOwnBaseline(t *testing.T) {
	old := fixture(t, "file-0-native.jsonl")
	next := fixture(t, "file-1-native.jsonl")
	stdout := fixture(t, "file-1-stdout.jsonl")
	id, capturedWork, _ := initIdentity(t, stdout)
	tools, home, work := t.TempDir(), t.TempDir(), t.TempDir()
	work, _ = filepath.EvalSymlinks(work)
	spec := task.Spec{Mode: task.FileTurn, Instruction: "revise", Output: "report.txt"}
	previousRows := bytes.Count(old, []byte{'\n'})
	prompt := capturedPrompt(objects(t, next), previousRows, false)
	quotedOld, _ := json.Marshal(string(prompt))
	quotedNew, _ := json.Marshal(string(spec.Prompt()))
	next = bytes.Replace(next, quotedOld, quotedNew, 1)
	next = bytes.ReplaceAll(next, []byte(capturedWork), []byte(work))
	stdout = bytes.ReplaceAll(stdout, []byte(capturedWork), []byte(work))
	// Drop a real opaque row without breaking any message IDs. Both native
	// output and the resulting transcript otherwise describe a successful turn.
	next = bytes.SplitN(next, []byte{'\n'}, 2)[1]
	marker := filepath.Join(tools, "NATIVE_STARTED")
	exe := filepath.Join(tools, "fake-claude")
	program := "#!/bin/sh\nresume=\nprevious=\nfor arg do\n if [ \"$previous\" = --resume ]; then resume=$arg; fi\n previous=$arg\ndone\nprintf started > " + shellQuote(marker) + "\ncat > \"$resume\" <<'NATIVE_TRANSCRIPT'\n" + string(next) + "NATIVE_TRANSCRIPT\nprintf report > " + shellQuote(filepath.Join(work, "staged.txt")) + "\ncat <<'NATIVE_STDOUT'\n" + string(stdout) + "NATIVE_STDOUT\n"
	if err := os.WriteFile(exe, []byte(program), 0700); err != nil {
		t.Fatal(err)
	}
	_, err := New().ExecuteFile(t.Context(), task.Environment{Home: home, Workspace: work, Executable: exe, Model: fixedTestModel()}, spec, "staged.txt", id, fileRestore{id: id, raw: old})
	if err == nil || !strings.Contains(err.Error(), "changed or lost original") {
		t.Fatalf("post-native history error = %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("negative did not reach the synthetic native rewriter", err)
	}
}
