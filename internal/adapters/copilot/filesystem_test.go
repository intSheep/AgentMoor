package copilot

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func sessionFixtureTree(t *testing.T) (treeRestore, capturedCase) {
	t.Helper()
	raw, _, c, _ := capturedFixture(t, "text-0")
	return treeRestore{
		filepath.Join(c.ID, "events.jsonl"):                        raw,
		filepath.Join(c.ID, "workspace.yaml"):                      []byte("id: " + c.ID + "\ncwd: " + c.Controller + "\nclient_name: github/cli\nlast_client_name: github/cli\nuser_named: false\nsummary_count: 0\nfork_count: 0\n"),
		filepath.Join(c.ID, ".workspace-fork.lock"):                nil,
		filepath.Join(c.ID, "rewind-file-snapshots/tracking.json"): []byte(`{"schema":1,"tracking":true}`),
		filepath.Join(c.ID, "checkpoints/index.md"):                []byte("# Checkpoint History\n\nCheckpoints are listed in chronological order. Checkpoint 1 is the oldest, higher numbers are more recent.\n\n| # | Title | File |\n|---|-------|------|\n"),
	}, c
}

func TestSessionArchiveKeepsNativeTreeAndRawBytes(t *testing.T) {
	tree, c := sessionFixtureTree(t)
	path := filepath.Join(canonicalTemp(t), "history")
	if err := tree.Files(path); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"files", "research"} {
		if err := os.Mkdir(filepath.Join(path, c.ID, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	found, err := New().Sessions(t.Context(), root)
	if err != nil || len(found) != 1 || found[0].ID != c.ID || found[0].Raw || found[0].Format != "copilot-session-tree.v1" || len(found[0].Entries) != 1 || found[0].Entries[0].Source != c.ID || found[0].Entries[0].Name != c.ID {
		t.Fatal("native session tree contract changed", found, err)
	}
	raw, err := readSession(t.Context(), filepath.Join(path, c.ID), c.ID)
	if err != nil || !bytes.Equal(raw, tree[filepath.Join(c.ID, "events.jsonl")]) {
		t.Fatal("native bytes changed", err)
	}
}

func TestPoisonedNativeRestoreNeverStartsCLI(t *testing.T) {
	for _, mutation := range []string{"extra-root", "extra-session-file", "extra-research-file", "symlink", "fork", "checkpoint", "tracking", "workspace-client", "foreign-event", "truncated"} {
		t.Run(mutation, func(t *testing.T) {
			env := typedTestEnvironment(t)
			tree, c := sessionFixtureTree(t)
			switch mutation {
			case "extra-root":
				tree["sessions.db"] = []byte("unassigned")
			case "extra-session-file":
				tree[filepath.Join(c.ID, "config.json")] = []byte("{}")
			case "extra-research-file":
				tree[filepath.Join(c.ID, "research/extra.md")] = []byte("extra")
			case "fork":
				tree[filepath.Join(c.ID, ".workspace-fork.lock")] = []byte("fork")
			case "checkpoint":
				tree[filepath.Join(c.ID, "checkpoints/index.md")] = []byte("changed")
			case "tracking":
				tree[filepath.Join(c.ID, "rewind-file-snapshots/tracking.json")] = []byte(`{"schema":1,"tracking":false}`)
			case "workspace-client":
				tree[filepath.Join(c.ID, "workspace.yaml")] = []byte("id: " + c.ID + "\ncwd: /outside\nclient_name: unknown\n")
			case "foreign-event":
				tree[filepath.Join(c.ID, "events.jsonl")] = bytes.ReplaceAll(tree[filepath.Join(c.ID, "events.jsonl")], []byte(c.ID), []byte("22222222-2222-4222-8222-222222222222"))
			case "truncated":
				tree[filepath.Join(c.ID, "events.jsonl")] = bytes.TrimSuffix(tree[filepath.Join(c.ID, "events.jsonl")], []byte{'\n'})
			}
			marker := filepath.Join(filepath.Dir(env.Home), "started")
			env.Executable = filepath.Join(filepath.Dir(env.Home), "fake-cli")
			nativeWrite(t, env.Executable, []byte("#!/bin/sh\n: > '"+marker+"'\nexit 77\n"), 0700)
			restore := task.RestoreHistory(tree)
			if mutation == "symlink" {
				restore = symlinkRestore{tree, c.ID}
			}
			if _, err := New().ContinueTask(t.Context(), env, c.ID, "next question", restore); err == nil {
				t.Fatal("poisoned restore accepted")
			}
			if _, err := os.Lstat(marker); !os.IsNotExist(err) {
				t.Fatal("CLI started before native restore was validated", err)
			}
		})
	}
}

type symlinkRestore struct {
	tree treeRestore
	id   string
}

func (r symlinkRestore) Files(path string) error {
	if err := r.tree.Files(path); err != nil {
		return err
	}
	return os.Symlink("events.jsonl", filepath.Join(path, r.id, "alias"))
}
func (symlinkRestore) NativeDatabase(string) error { panic("unexpected database restore") }

func TestReportExecutableCannotResolveIntoWritableAllocation(t *testing.T) {
	for _, allocation := range []string{"home", "work", "control"} {
		t.Run(allocation, func(t *testing.T) {
			env := typedTestEnvironment(t)
			dir := map[string]string{"home": env.Home, "work": env.Workspace, "control": env.ControlDir}[allocation]
			target := filepath.Join(dir, "tool")
			nativeWrite(t, target, []byte("#!/bin/sh\nexit 0\n"), 0700)
			alias := filepath.Join(filepath.Dir(env.Home), "tool-alias")
			if err := os.Symlink(target, alias); err != nil {
				t.Fatal(err)
			}
			env.Model.FileTool = alias
			_, err := New().ExecuteFile(t.Context(), env, task.Spec{Mode: task.FileTurn, Instruction: "report", Input: "sales.csv", Output: "report.json"}, "fresh.json", "", nil)
			if err == nil {
				t.Fatal("writable executable final target accepted")
			}
			if _, err := os.Lstat(filepath.Join(env.Home, ".copilot")); !os.IsNotExist(err) {
				t.Fatal("unsafe tool reached native configuration", err)
			}
		})
	}
}
