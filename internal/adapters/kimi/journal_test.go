package kimi

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

type capturedCase struct {
	Controller, Model, SessionID, SkillManifest, SkillBody string
	ToolError                                              bool
}

func capturedFixture(t *testing.T, name string) ([]byte, []byte, capturedCase, *fileTurn) {
	t.Helper()
	directory := filepath.Join("testdata", "native-2.8.1")
	var provenance struct {
		Cases map[string]struct {
			Controller string `json:"controller"`
			Model      string `json:"model"`
			ID         string `json:"session_id"`
			Manifest   string `json:"skill_manifest"`
			Body       string `json:"skill_body"`
			Error      bool   `json:"tool_error"`
		}
	}
	if err := json.Unmarshal(mustTaskRead(t, filepath.Join(directory, "provenance.json")), &provenance); err != nil {
		t.Fatal(err)
	}
	c, ok := provenance.Cases[name]
	if !ok {
		t.Fatal("unknown captured case", name)
	}
	info := capturedCase{c.Controller, c.Model, c.ID, c.Manifest, c.Body, c.Error}
	var file *fileTurn
	if !strings.HasPrefix(name, "text-") {
		file = &fileTurn{}
		if c.Manifest != "" {
			file.skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: c.Manifest}}
			file.skillBody = c.Body
		}
	}
	return mustTaskRead(t, filepath.Join(directory, name+"-wire.jsonl")), mustTaskRead(t, filepath.Join(directory, name+"-stdout.jsonl")), info, file
}

// These derived fixtures omit builtin prose and rename temporary paths. The
// provenance manifest binds every original/derived hash; actual native restore
// only uses unmodified bytes in the opt-in suite, never these fixtures.
func TestCapturedTypedNineRounds(t *testing.T) {
	for _, kind := range []string{"file", "skill", "text"} {
		var before typedProof
		for round := range 3 {
			t.Run(fmt.Sprintf("%s-%d", kind, round), func(t *testing.T) {
				raw, stdout, info, file := capturedFixture(t, fmt.Sprintf("%s-%d", kind, round))
				proof, err := inspectTypedWire(t.Context(), raw, info.Controller, info.Model, file)
				if err != nil {
					t.Fatal(err)
				}
				trace, err := parseTypedResult(stdout, info.SessionID, file)
				if err != nil {
					t.Fatal(err)
				}
				if err := verifyTypedTurn(proof, before, trace, proof.Input, round != 0, file); err != nil {
					t.Fatal(err)
				}
				before = proof
			})
		}
	}
}

func TestActualToolErrorDoneIsRejected(t *testing.T) {
	raw, stdout, info, file := capturedFixture(t, "tool-error")
	if trace, err := parseTypedResult(stdout, info.SessionID, file); err != nil || trace.text != "done" {
		t.Fatal("control must retain real successful print terminal", trace, err)
	}
	if _, err := inspectTypedWire(t.Context(), raw, info.Controller, info.Model, file); err == nil || !strings.Contains(err.Error(), "Kimi tool failed") {
		t.Fatal("actual durable MCP error admitted", err)
	}
}

func journalRows(t *testing.T, raw []byte) []map[string]any {
	t.Helper()
	var rows []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var row map[string]any
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	return rows
}
func encodeRows(rows []map[string]any) []byte {
	var raw []byte
	for _, row := range rows {
		raw = append(raw, mustJSON(row)...)
		raw = append(raw, '\n')
	}
	return raw
}
func rowEvent(row map[string]any) map[string]any { m, _ := row["event"].(map[string]any); return m }
func findRow(t *testing.T, rows []map[string]any, kind string) int {
	t.Helper()
	for i, row := range rows {
		if row["type"] == kind || rowEvent(row)["type"] == kind {
			return i
		}
	}
	t.Fatal("missing mutation target", kind)
	return -1
}

func TestTypedJournalRejectsExecutionAndHistoryChanges(t *testing.T) {
	mutations := map[string]func(*testing.T, []map[string]any) []map[string]any{
		"unknown-control": func(t *testing.T, r []map[string]any) []map[string]any {
			return append(r, map[string]any{"type": "context.rewind", "agentId": "main"})
		},
		"profile-tools": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "profile.bind")]["activeToolNames"] = []string{reportName, "Bash"}
			return r
		},
		"profile-subagent": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "profile.bind")]["subagents"] = []string{"coder"}
			return r
		},
		"profile-callback": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "profile.bind")]["callback"] = "/outside/script"
			return r
		},
		"profile-instructions": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "profile.bind")]["agentsMdPaths"] = []string{"/synthetic/kimi/file-controller/AGENTS.md"}
			return r
		},
		"foreign-agent": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "tool.call")]["agentId"] = "another"
			return r
		},
		"call-empty-id": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.call")])["toolCallId"] = ""
			return r
		},
		"foreign-call-step": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.call")])["stepUuid"] = "foreign"
			return r
		},
		"call-raw-args": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.call")])["argsRaw"] = `{"operation":"invented"}`
			return r
		},
		"call-unknown-tool": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.call")])["name"] = "Bash"
			return r
		},
		"result-parent": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.result")])["parentUuid"] = "foreign"
			return r
		},
		"result-id": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.result")])["toolCallId"] = "foreign"
			return r
		},
		"result-error": func(t *testing.T, r []map[string]any) []map[string]any {
			rowEvent(r[findRow(t, r, "tool.result")])["result"].(map[string]any)["isError"] = true
			return r
		},
		"result-before-call": func(t *testing.T, r []map[string]any) []map[string]any {
			a, b := findRow(t, r, "tool.call"), findRow(t, r, "tool.result")
			r[a], r[b] = r[b], r[a]
			return r
		},
		"duplicate-result": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "tool.result")
			return append(append(append([]map[string]any{}, r[:i+1]...), r[i]), r[i+1:]...)
		},
		"duplicate-render": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "tool.call")
			return append(append(append([]map[string]any{}, r[:i+1]...), r[i]), r[i+1:]...)
		},
		"missing-result": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "tool.result")
			return append(r[:i], r[i+1:]...)
		},
		"missing-user": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "context.append_message")
			return append(r[:i], r[i+1:]...)
		},
		"user-id": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "context.append_message")]["message"].(map[string]any)["id"] = "foreign"
			return r
		},
		"prompt-completed-first": func(t *testing.T, r []map[string]any) []map[string]any {
			a, b := findRow(t, r, "prompt.completed"), findRow(t, r, "turn.ended")
			r[a], r[b] = r[b], r[a]
			return r
		},
		"missing-final": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "content.part")
			return append(r[:i], r[i+1:]...)
		},
		"end-error": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "turn.ended")]["reason"] = "error"
			return r
		},
		"wrong-model": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "turn.ended")]["replyModel"].(map[string]any)["model"] = "unassigned"
			return r
		},
		"native-tool-catalog-change": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "llm.tools_snapshot")]["tools"].([]any)[0].(map[string]any)["name"] = "Bash"
			return r
		},
		"new-mcp": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "mcp.tools_discovered")]["serverName"] = "outside"
			return r
		},
		"error-then-success": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "tool.result")
			raw := mustJSON(r[i])
			var extra map[string]any
			json.Unmarshal(raw, &extra)
			rowEvent(r[i])["result"].(map[string]any)["isError"] = true
			return append(append(append([]map[string]any{}, r[:i+1]...), extra), r[i+1:]...)
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			raw, _, info, file := capturedFixture(t, "file-0")
			changed := encodeRows(mutate(t, journalRows(t, raw)))
			if _, err := inspectTypedWire(t.Context(), changed, info.Controller, info.Model, file); err == nil {
				t.Fatal("unsafe durable journal admitted")
			}
		})
	}
}

func TestSkillActivationBindsOriginalInstructionsAndCurrentPath(t *testing.T) {
	for _, change := range []string{"instructions", "result-output", "name", "path", "arguments", "missing-activation"} {
		t.Run(change, func(t *testing.T) {
			raw, stdout, info, file := capturedFixture(t, "skill-0")
			rows := journalRows(t, raw)
			for i, row := range rows {
				if row["type"] != "context.append_message" {
					continue
				}
				m := row["message"].(map[string]any)
				origin := m["origin"].(map[string]any)
				if origin["kind"] != "skill_activation" {
					continue
				}
				switch change {
				case "instructions":
					m["content"].([]any)[0].(map[string]any)["text"] = "invented"
				case "name":
					origin["skillName"] = "other"
				case "arguments":
					origin["skillArgs"] = "old prompt"
				case "path":
					origin["skillPath"] = "/another/private/.kimi-code/skills/pinned-report/SKILL.md"
					m["content"].([]any)[0].(map[string]any)["text"] = skillActivationText(file, origin["skillPath"].(string), origin["skillArgs"].(string))
				case "missing-activation":
					rows = append(rows[:i], rows[i+1:]...)
				}
				break
			}
			if change == "result-output" {
				rowEvent(rows[findRow(t, rows, "tool.result")])["result"].(map[string]any)["output"] = "invented"
			}
			proof, err := inspectTypedWire(t.Context(), encodeRows(rows), info.Controller, info.Model, file)
			if change == "path" && err == nil {
				trace, e := parseTypedResult(stdout, info.SessionID, file)
				if e != nil {
					t.Fatal(e)
				}
				err = verifyTypedTurn(proof, typedProof{}, trace, proof.Input, false, file)
			}
			if err == nil {
				t.Fatal("unbound Skill activation accepted")
			}
		})
	}
}

func TestTypedCurrentTurnCannotReplaceOldRawBytes(t *testing.T) {
	beforeRaw, _, beforeInfo, file := capturedFixture(t, "file-0")
	before, err := inspectTypedWire(t.Context(), beforeRaw, beforeInfo.Controller, beforeInfo.Model, file)
	if err != nil {
		t.Fatal(err)
	}
	raw, stdout, info, file := capturedFixture(t, "file-1")
	trace, err := parseTypedResult(stdout, info.SessionID, file)
	if err != nil {
		t.Fatal(err)
	}
	// This remains a self-consistent valid old business turn. It must still be
	// rejected because native restore must append the exact frozen old bytes.
	changed := bytes.ReplaceAll(raw, []byte("ORIGINAL_SYNTHETIC_"), []byte("REWRITTEN_SYNTHETIC_"))
	proof, err := inspectTypedWire(t.Context(), changed, info.Controller, info.Model, file)
	if err != nil {
		t.Fatal("coherent control must reach prefix guard", err)
	}
	if err := verifyTypedTurn(proof, before, trace, proof.Input, true, file); err == nil {
		t.Fatal("rewritten historical bytes accepted")
	}
}

func TestPrintDurableToolOutputsMustAgree(t *testing.T) {
	raw, stdout, info, file := capturedFixture(t, "file-0")
	proof, err := inspectTypedWire(t.Context(), raw, info.Controller, info.Model, file)
	if err != nil {
		t.Fatal(err)
	}
	trace, err := parseTypedResult(bytes.Replace(stdout, []byte(`"content":"written"`), []byte(`"content":"invented"`), 1), info.SessionID, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyTypedTurn(proof, typedProof{}, trace, proof.Input, false, file); err == nil {
		t.Fatal("disconnected print/durable tool output admitted")
	}
}

func TestDerivedFixtureHashes(t *testing.T) {
	var provenance struct {
		Files map[string]struct {
			Original, Derived string `json:"-"`
			OriginalHash      string `json:"original_sha256"`
			DerivedHash       string `json:"derived_sha256"`
		}
	}
	directory := filepath.Join("testdata", "native-2.8.1")
	if err := json.Unmarshal(mustTaskRead(t, filepath.Join(directory, "provenance.json")), &provenance); err != nil {
		t.Fatal(err)
	}
	for name, file := range provenance.Files {
		raw, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("%x", sha256Bytes(raw))
		if digest != file.DerivedHash || len(file.OriginalHash) != 64 {
			t.Fatal("fixture provenance mismatch", name)
		}
	}
}

func sha256Bytes(raw []byte) [32]byte { return sha256.Sum256(raw) }
