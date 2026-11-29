package gemini

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func TestProjectHistoryUsesOnlyTheAssignedWorkspace(t *testing.T) {
	home := t.TempDir()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"work-2", "../other", "nested/work", ".", ""} {
		raw, err := json.Marshal(map[string]map[string]string{"projects": {work: slug, "/other": "another-project"}})
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(home, "projects.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		path, err := projectHistory(home, work)
		if slug == "work-2" {
			if err != nil || path != filepath.Join(home, "tmp", slug, "chats") {
				t.Fatalf("path = %q, error = %v", path, err)
			}
		} else if err == nil {
			t.Errorf("accepted invalid project slug %q", slug)
		}
	}
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }

func TestNativeCannotRewriteOriginalJournalThenSelectItsOwnBaseline(t *testing.T) {
	stdout, next, id, prompt, _ := capturedTurn(t, "file", 1)
	old := fixture(t, "file-0-native.jsonl")
	home, work, tools := t.TempDir(), t.TempDir(), t.TempDir()
	home, _ = filepath.EvalSymlinks(home)
	work, _ = filepath.EvalSymlinks(work)
	spec := task.Spec{Mode: task.FileTurn, Instruction: "revise", Output: "report.txt"}
	quotedOld, _ := json.Marshal(string(prompt))
	quotedNew, _ := json.Marshal(string(spec.Prompt()))
	next = bytes.Replace(next, quotedOld, quotedNew, 1)
	stdout = bytes.Replace(stdout, quotedOld, quotedNew, 1)
	// Keep a coherent journal, stream, calls and result, but replace the old
	// business marker. Only a before-execution frozen baseline can reject it.
	next = bytes.ReplaceAll(next, []byte("ORIGINAL_SYNTHETIC_"), []byte("REPLACED_SYNTHETIC_"))
	marker := filepath.Join(tools, "native-started")
	exe := filepath.Join(tools, "native")
	registry, _ := json.Marshal(map[string]any{"projects": map[string]string{filepath.Join(home, "controller"): "controller"}})
	target := filepath.Join(home, ".gemini", "tmp", "controller", "chats", "session-original.jsonl")
	program := "#!/bin/sh\ncase \"$*\" in *--list-sessions*)\ncat > " + shellQuote(filepath.Join(home, ".gemini", "projects.json")) + " <<'PROJECTS'\n" + string(registry) + "\nPROJECTS\nexit 0\n;; esac\nprintf started > " + shellQuote(marker) + "\ncat > " + shellQuote(target) + " <<'NATIVE_JOURNAL'\n" + string(next) + "NATIVE_JOURNAL\nprintf report > " + shellQuote(filepath.Join(work, "result.txt")) + "\ncat <<'NATIVE_STDOUT'\n" + string(stdout) + "NATIVE_STDOUT\n"
	nativeWrite(t, exe, []byte(program), 0700)
	model := fixedTestModel()
	model.FileTool = "/usr/bin/true"
	_, err := New().ExecuteFile(t.Context(), task.Environment{Home: home, Workspace: work, Executable: exe, Model: model}, spec, "result.txt", id, fileRestore{raw: old, name: "session-original.jsonl"})
	if err == nil || !strings.Contains(err.Error(), "rewrote original native journal bytes") {
		t.Fatalf("post-native original prefix check=%v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("negative did not reach synthetic native rewrite", err)
	}
}
