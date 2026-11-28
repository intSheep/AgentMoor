package kimi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

const taskSessionID = "session_d0b3dd77-712f-4af0-aab0-ce01ef8790ef"

func TestPrintStreamNeedsNativeIdentityAndTerminalHint(t *testing.T) {
	version := `{"role":"meta","type":"system.version","version":"2.8.1"}` + "\n"
	answer := `{"role":"assistant","content":"answer\u2028with a paragraph separator"}` + "\n"
	hint := `{"role":"meta","type":"session.resume_hint","session_id":"` + taskSessionID + `","command":"display only"}` + "\n"
	good := version + answer + hint
	id, text, err := textResult([]byte(good), taskSessionID)
	if err != nil || id != taskSessionID || text != "answer\u2028with a paragraph separator" {
		t.Fatalf("valid native stream rejected: %q %q %v", id, text, err)
	}
	for name, stream := range map[string]string{
		"missing-hint":       version + answer,
		"hint-before-answer": version + hint + answer,
		"missing-version":    answer + hint,
		"other-version":      strings.Replace(good, "2.8.1", "2.8.2", 1),
		"duplicate-answer":   version + answer + answer + hint,
		"event-after-hint":   good + answer,
		"tool-event":         version + `{"role":"tool","content":"ran"}` + "\n" + answer + hint,
		"blank-answer":       version + `{"role":"assistant","content":" "}` + "\n" + hint,
		"nontext-answer":     version + `{"role":"assistant","content":[]}` + "\n" + hint,
		"unknown-field":      strings.Replace(good, `"content":"answer`, `"tool":"Bash","content":"answer`, 1),
		"case-confusion":     strings.Replace(good, `"session_id"`, `"Session_ID"`, 1),
		"duplicate-key":      strings.Replace(good, `"role":"assistant"`, `"role":"tool","role":"assistant"`, 1),
		"malformed":          version + "{\n" + hint,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := textResult([]byte(stream), taskSessionID); err == nil {
				t.Fatal("unsupported print stream accepted")
			}
		})
	}
	if _, _, err := textResult([]byte(good), "session_b10dedac-13ba-4c4d-aa17-d7c37506c7af"); err == nil {
		t.Fatal("another assigned session was accepted")
	}
}

type unusedRestore struct{ called bool }

func (r *unusedRestore) Files(string) error {
	r.called = true
	return errors.New("unexpected restore")
}
func (*unusedRestore) NativeDatabase(string) error { return errors.New("unexpected database restore") }

func TestNativeGoalCommandsRejectedBeforeAllocationOrRestore(t *testing.T) {
	for _, prompt := range []string{"/goal", "/goal create persistent work", " \t/goal\nwork", "\uFEFF/goal work", "\u2028/goal work"} {
		t.Run(prompt, func(t *testing.T) {
			home, workspace := t.TempDir(), t.TempDir()
			r := &unusedRestore{}
			_, err := New().ContinueTask(t.Context(), task.Environment{
				Home: home, Workspace: workspace, Executable: "/no/native/cli/should/run",
			}, taskSessionID, prompt, r)
			if err == nil || r.called {
				t.Fatal("native goal reached restore or execution", err)
			}
			if _, err := os.Lstat(filepath.Join(home, ".kimi-code")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected native command created runtime configuration", err)
			}
		})
	}
	for _, prompt := range []string{"/goals remain plain text", "please explain /goal", "/goalkeeper"} {
		if goalCommand(prompt) {
			t.Fatalf("ordinary text classified as a native goal: %q", prompt)
		}
	}
}

func TestTextExecutionHonorsPreCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := New().ExecuteTask(ctx, task.Environment{}, task.Spec{Mode: task.TextTurn, Instruction: "text"})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("pre-cancelled execution was not rejected", err)
	}
}

type policyRestore struct {
	t      *testing.T
	cwd    string
	change string
	called bool
}

func (r *policyRestore) Files(destination string) error {
	r.called = true
	directory := filepath.Join(destination, "wd_synthetic", testSessionID)
	writeTextSession(r.t, directory)
	records := textWire("stored answer")
	if r.change == "profile" {
		records[2]["activeToolNames"] = []any{"Bash"}
	} else if r.change == "later-event" {
		records = append(records, wireRecord{"type": "tools.set_active_tools", "agentId": "main", "names": []any{"Bash"}})
	}
	original, _ := json.Marshal("/synthetic/workspace")
	assigned, _ := json.Marshal(r.cwd)
	for name, raw := range map[string][]byte{
		"state.json":             mustTaskRead(r.t, filepath.Join(directory, "state.json")),
		"agents/main/wire.jsonl": encodeWire(r.t, records),
	} {
		writeKimiFile(r.t, filepath.Join(directory, name), bytes.ReplaceAll(raw, original, assigned))
	}
	if r.change == "root-cache" {
		writeKimiFile(r.t, filepath.Join(destination, ".index-cache/scan.json"), []byte("{}"))
	} else if r.change == "alternate-layout" {
		writeKimiFile(r.t, filepath.Join(destination, "wd_other", testSessionID, "session-meta/state.json"), []byte("{}"))
	} else if r.change == "other-session" {
		writeKimiFile(r.t, filepath.Join(destination, "wd_synthetic/other-session/extra.json"), []byte("{}"))
	}
	return nil
}
func (*policyRestore) NativeDatabase(string) error { return errors.New("unexpected database restore") }

func mustTaskRead(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRestoredToolChangesRejectedBeforeNativeStart(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "synthetic-fixture")
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1/v1")
	t.Setenv("KIMI_MODEL", "synthetic-model")
	for _, change := range []string{"valid-control", "profile", "later-event", "root-cache", "alternate-layout", "other-session"} {
		t.Run(change, func(t *testing.T) {
			root := t.TempDir()
			executable := filepath.Join(root, "native")
			marker := executable + ".started"
			// A valid restored profile must reach this approved synthetic CLI;
			// executable tool changes must fail before it can write the marker.
			program := "#!/bin/sh\n: > \"$0.started\"\nexit 97\n"
			if err := os.WriteFile(executable, []byte(program), 0700); err != nil {
				t.Fatal(err)
			}
			home, workspace := t.TempDir(), t.TempDir()
			cwd, err := filepath.EvalSymlinks(workspace)
			if err != nil {
				t.Fatal(err)
			}
			restore := &policyRestore{t: t, cwd: cwd, change: change}
			_, err = New().ContinueTask(t.Context(), task.Environment{Home: home, Workspace: workspace, Executable: executable}, testSessionID, "new text", restore)
			if err == nil || !restore.called {
				t.Fatal("restored-session control did not exercise admission", err)
			}
			_, markerError := os.Lstat(marker)
			if change == "valid-control" && markerError != nil {
				t.Fatal("positive control did not reach the native CLI", err, markerError)
			}
			if change != "valid-control" && !errors.Is(markerError, os.ErrNotExist) {
				t.Fatal("tool-bearing restored history reached the native CLI", markerError)
			}
		})
	}
}
