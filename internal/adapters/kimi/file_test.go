package kimi

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func TestFileToolCannotComeFromWritableAllocations(t *testing.T) {
	for _, where := range []string{"home", "workspace", "controller", "relative"} {
		t.Run(where, func(t *testing.T) {
			env := typedTestEnvironment(t)
			directory := map[string]string{"home": env.Home, "workspace": env.Workspace, "controller": env.ControlDir}[where]
			tool := filepath.Join(directory, "report-tool")
			if where == "relative" {
				tool = "relative-tool"
			} else {
				nativeWrite(t, tool, []byte("#!/bin/sh\nexit 99\n"), 0700)
			}
			env.Model.FileTool = tool
			_, err := New().ExecuteFile(t.Context(), env, task.Spec{Mode: task.FileTurn, Instruction: "report", Input: "sales.csv", Output: "report.json"}, "fresh.json", "", nil)
			if err == nil {
				t.Fatal("writable report executable admitted")
			}
		})
	}
}

func TestNativeHomePoisonIsRejectedWithoutOverwrite(t *testing.T) {
	for _, name := range []string{"config.toml", "mcp.json", "agents/unselected.md", "credentials.json"} {
		t.Run(name, func(t *testing.T) {
			env := typedTestEnvironment(t)
			path := filepath.Join(env.Home, ".kimi-code", filepath.FromSlash(name))
			original := []byte("unassigned synthetic native state")
			nativeWrite(t, path, original, 0600)
			_, err := New().ExecuteTask(t.Context(), env, task.Spec{Mode: task.TextTurn, Instruction: "text"})
			if err == nil {
				t.Fatal("native home poison admitted")
			}
			if !bytes.Equal(mustTaskRead(t, path), original) {
				t.Fatal("unassigned state overwritten")
			}
		})
	}
}

func TestPinnedSkillMustBeSingleLiteralOriginalPackage(t *testing.T) {
	for _, change := range []string{"extra", "symlink", "nested-manifest", "different-name", "context", "placeholder", "nonregular"} {
		t.Run(change, func(t *testing.T) {
			env := typedTestEnvironment(t)
			tool := filepath.Join(filepath.Dir(env.Home), "approved-report-tool")
			nativeWrite(t, tool, []byte("#!/bin/sh\nexit 99\n"), 0700)
			env.Model.FileTool = tool
			directory, err := New().SkillDirectory(env, "pinned-report")
			if err != nil {
				t.Fatal(err)
			}
			manifest := filepath.Join(directory, "SKILL.md")
			raw := "---\nname: pinned-report\ndescription: Synthetic pinned instructions\n---\nUse the assigned policy.\n"
			switch change {
			case "different-name":
				raw = strings.Replace(raw, "name: pinned-report", "name: different", 1)
			case "context":
				raw = strings.Replace(raw, "description:", "context: fork\ndescription:", 1)
			case "placeholder":
				raw += "$ARGUMENTS\n"
			}
			nativeWrite(t, manifest, []byte(raw), 0600)
			env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: manifest}}
			switch change {
			case "extra":
				nativeWrite(t, filepath.Join(filepath.Dir(directory), "other", "SKILL.md"), []byte("other"), 0600)
			case "symlink":
				nativeWrite(t, filepath.Join(directory, "resource"), []byte("owned"), 0600)
				if err := os.Symlink("resource", filepath.Join(directory, "alias")); err != nil {
					t.Fatal(err)
				}
			case "nested-manifest":
				nativeWrite(t, filepath.Join(directory, "nested", "SKILL.md"), []byte("other"), 0600)
			case "nonregular":
				if err := os.MkdirAll(filepath.Join(directory, "nested", "SKILL.md"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			_, err = New().ExecuteFile(t.Context(), env, task.Spec{Mode: task.FileTurn, Instruction: "report", Input: "sales.csv", Output: "report.json"}, "fresh.json", "", nil)
			if err == nil {
				t.Fatal("unassigned/nonliteral Skill execution admitted")
			}
		})
	}
}

type capturedRestore struct {
	tree   treeRestore
	called bool
}

func (r *capturedRestore) Files(path string) error   { r.called = true; return r.tree.Files(path) }
func (*capturedRestore) NativeDatabase(string) error { return errors.New("unexpected DB restore") }

func TestRestoredTypedControlChangesFailBeforeNativeStart(t *testing.T) {
	for _, change := range []string{"valid", "profile", "callback", "tool-error", "root-index", "extra-session", "old-cwd", "unknown-control"} {
		t.Run(change, func(t *testing.T) {
			env := typedTestEnvironment(t)
			root := filepath.Dir(env.Home)
			exe := filepath.Join(root, "synthetic-native")
			marker := exe + ".started"
			nativeWrite(t, exe, []byte("#!/bin/sh\n: > \"$0.started\"\nexit 97\n"), 0700)
			env.Executable = exe
			tool := filepath.Join(root, "approved-report")
			nativeWrite(t, tool, []byte("#!/bin/sh\nexit 99\n"), 0700)
			env.Model.FileTool = tool
			raw, _, info, _ := capturedFixture(t, "file-0")
			state := mustTaskRead(t, filepath.Join("testdata/native-2.8.1/file-0-state.json"))
			raw = bytes.ReplaceAll(raw, []byte(info.Controller), []byte(env.ControlDir))
			state = bytes.ReplaceAll(state, []byte(info.Controller), []byte(env.ControlDir))
			rows := journalRows(t, raw)
			switch change {
			case "profile":
				rows[findRow(t, rows, "profile.bind")]["activeToolNames"] = []string{"Bash"}
			case "callback":
				rows[findRow(t, rows, "profile.bind")]["callback"] = "/outside"
			case "tool-error":
				rowEvent(rows[findRow(t, rows, "tool.result")])["result"].(map[string]any)["isError"] = true
			case "unknown-control":
				rows = append(rows, map[string]any{"type": "context.clear", "agentId": "main"})
			case "old-cwd":
				state = bytes.ReplaceAll(state, []byte(env.ControlDir), []byte("/unassigned/old/controller"))
			}
			relative := "wd_synthetic/" + info.SessionID
			restore := &capturedRestore{tree: treeRestore{relative + "/state.json": state, relative + "/agents/main/wire.jsonl": encodeRows(rows)}}
			if change == "root-index" {
				restore.tree[".index-cache/data.json"] = []byte("{}")
			} else if change == "extra-session" {
				restore.tree["wd_synthetic/session_22222222-2222-4222-8222-222222222222/extra.json"] = []byte("{}")
			}
			_, err := New().ExecuteFile(t.Context(), env, task.Spec{Mode: task.FileTurn, Instruction: "report", Input: "sales.csv", Output: "report.json"}, "fresh.json", info.SessionID, restore)
			if err == nil || !restore.called {
				t.Fatal("restore admission was not exercised", err)
			}
			_, markerErr := os.Lstat(marker)
			if change == "valid" && markerErr != nil {
				t.Fatal("valid restored control failed to reach synthetic CLI", err, markerErr)
			}
			if change != "valid" && !errors.Is(markerErr, os.ErrNotExist) {
				t.Fatal("unsafe restored state reached native CLI", markerErr)
			}
		})
	}
}
