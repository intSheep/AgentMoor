package copilot

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

type capturedCase struct {
	ID, Model, Controller string
	Skill                 *struct {
		Name, Manifest, Body, Description string
		Resources                         []string
	}
}

func capturedFixture(t *testing.T, name string) ([]byte, []byte, capturedCase, *fileTurn) {
	t.Helper()
	dir := "testdata/native-1.0.117"
	var meta struct{ Cases map[string]capturedCase }
	if err := json.Unmarshal(mustTaskRead(t, filepath.Join(dir, "provenance.json")), &meta); err != nil {
		t.Fatal(err)
	}
	c, ok := meta.Cases[name]
	if !ok {
		t.Fatal("unknown captured case", name)
	}
	var file *fileTurn
	if !strings.HasPrefix(name, "text-") {
		file = &fileTurn{}
		if c.Skill != nil {
			file.skills = []task.LoadedSkill{{Name: c.Skill.Name, Manifest: c.Skill.Manifest}}
			file.skillBody = c.Skill.Body
			file.skillDescription = c.Skill.Description
			file.resources = c.Skill.Resources
		}
	}
	return mustTaskRead(t, filepath.Join(dir, name+"-events.jsonl")), mustTaskRead(t, filepath.Join(dir, name+"-stdout.jsonl")), c, file
}

func TestCapturedNativeNineTurns(t *testing.T) {
	for _, kind := range []string{"file", "skill", "text"} {
		var before journalProof
		for round := range 3 {
			t.Run(fmt.Sprintf("%s-%d", kind, round), func(t *testing.T) {
				raw, stdout, c, file := capturedFixture(t, fmt.Sprintf("%s-%d", kind, round))
				proof, err := inspectJournal(t.Context(), raw, c.ID, c.Model, file)
				if err != nil {
					t.Fatal(err)
				}
				trace, err := parseResult(stdout, c.ID, c.Model, proof.input, file)
				if err != nil {
					t.Fatal(err)
				}
				if err := verifyJournal(proof, before, trace, proof.input, c.Controller, round != 0, file); err != nil {
					t.Fatal(err)
				}
				before = proof
			})
		}
	}
}

func TestDerivedFixtureHashes(t *testing.T) {
	var meta struct {
		Files map[string]struct {
			Original string `json:"original_sha256"`
			Derived  string `json:"derived_sha256"`
		}
	}
	dir := "testdata/native-1.0.117"
	if err := json.Unmarshal(mustTaskRead(t, filepath.Join(dir, "provenance.json")), &meta); err != nil {
		t.Fatal(err)
	}
	for name, f := range meta.Files {
		raw := mustTaskRead(t, filepath.Join(dir, name))
		if len(f.Original) != 64 || fmt.Sprintf("%x", sha256.Sum256(raw)) != f.Derived {
			t.Fatal("fixture provenance mismatch", name)
		}
	}
}

func nativeRows(t *testing.T, raw []byte) []map[string]any {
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
	for _, r := range rows {
		raw = append(raw, mustJSON(r)...)
		raw = append(raw, '\n')
	}
	return raw
}
func dataOf(row map[string]any) map[string]any { d, _ := row["data"].(map[string]any); return d }
func findRow(t *testing.T, rows []map[string]any, kind string) int {
	t.Helper()
	for i, r := range rows {
		if r["type"] == kind {
			return i
		}
	}
	t.Fatal("missing mutation target", kind)
	return -1
}

func TestJournalRejectsUnsupportedControlAndToolChanges(t *testing.T) {
	changes := map[string]func(*testing.T, []map[string]any) []map[string]any{
		"foreign-session": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[0])["sessionId"] = "22222222-2222-4222-8222-222222222222"
			return r
		},
		"unsupported-version": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[0])["copilotVersion"] = "1.0.118"
			return r
		},
		"remote-steering": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[0])["remoteSteerable"] = true
			return r
		},
		"duplicate-id": func(t *testing.T, r []map[string]any) []map[string]any { r[1]["id"] = r[0]["id"]; return r },
		"unknown-rewind": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "session.context_changed")]["type"] = "session.rewind"
			return r
		},
		"extra-main-branch": func(t *testing.T, r []map[string]any) []map[string]any {
			r[findRow(t, r, "assistant.message")]["parentId"] = r[0]["id"]
			return r
		},
		"changed-transformed-question": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "user.message")])["transformedContent"] = "different effective history"
			return r
		},
		"custom-agent-restore": func(t *testing.T, r []map[string]any) []map[string]any {
			d := dataOf(r[findRow(t, r, "system.message")])
			m := d["metadata"].(map[string]any)["variables"].(map[string]any)["systemPromptRestoreV1"].(map[string]any)
			m["inputs"].(map[string]any)["selectedAgentInstructions"] = "deadbeef0000"
			return r
		},
		"model-changed": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "assistant.message")])["model"] = "other-model"
			return r
		},
		"tool-baseline": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "session.tool_baseline")])["tools"].([]any)[0].(map[string]any)["name"] = "bash"
			return r
		},
		"foreign-interaction": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "assistant.message")])["interactionId"] = "foreign"
			return r
		},
		"foreign-origin": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "assistant.message")])["originatingMessageId"] = "foreign"
			return r
		},
		"empty-call-id": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "assistant.message")])["toolRequests"].([]any)[0].(map[string]any)["toolCallId"] = ""
			return r
		},
		"wrong-mcp-server": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "tool.execution_start")])["mcpServerName"] = "foreign"
			return r
		},
		"changed-start-args": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "tool.execution_start")])["arguments"] = map[string]any{"operation": "invented"}
			return r
		},
		"result-error": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "tool.execution_complete")])["success"] = false
			return r
		},
		"hidden-result-error": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "tool.execution_complete")])["result"].(map[string]any)["isError"] = true
			return r
		},
		"result-before-start": func(t *testing.T, r []map[string]any) []map[string]any {
			a, b := findRow(t, r, "tool.execution_start"), findRow(t, r, "tool.execution_complete")
			r[a], r[b] = r[b], r[a]
			return r
		},
		"duplicate-result": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "tool.execution_complete")
			return append(append(append([]map[string]any{}, r[:i+1]...), r[i]), r[i+1:]...)
		},
		"missing-result": func(t *testing.T, r []map[string]any) []map[string]any {
			i := findRow(t, r, "tool.execution_complete")
			return append(r[:i], r[i+1:]...)
		},
		"builtin-edits": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "session.shutdown")])["codeChanges"].(map[string]any)["linesAdded"] = 1
			return r
		},
		"new-agent": func(t *testing.T, r []map[string]any) []map[string]any {
			dataOf(r[findRow(t, r, "session.shutdown")])["agentInvocationCounts"] = map[string]any{"coder": 1}
			return r
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			raw, _, c, file := capturedFixture(t, "file-0")
			if _, err := inspectJournal(t.Context(), encodeRows(change(t, nativeRows(t, raw))), c.ID, c.Model, file); err == nil {
				t.Fatal("unsupported native control/history admitted")
			}
		})
	}
}

func TestOriginalJournalMustRemainCompleteAndUnchanged(t *testing.T) {
	raw, _, c, file := capturedFixture(t, "file-0")
	if _, err := inspectJournal(t.Context(), bytes.TrimSuffix(raw, []byte{'\n'}), c.ID, c.Model, file); err == nil {
		t.Fatal("truncated native tail admitted")
	}
	duplicate := bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)
	if bytes.Equal(raw, duplicate) {
		t.Fatal("bad duplicate control")
	}
	if _, err := inspectJournal(t.Context(), duplicate, c.ID, c.Model, file); err == nil {
		t.Fatal("duplicate nested key admitted")
	}
	before, err := inspectJournal(t.Context(), raw, c.ID, c.Model, file)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, stdout, current, file := capturedFixture(t, "file-1")
	rows := nativeRows(t, afterRaw)
	oldUser := dataOf(rows[findRow(t, rows, "user.message")])
	for _, field := range []string{"content", "transformedContent"} {
		oldUser[field] = strings.ReplaceAll(oldUser[field].(string), "ORIGINAL_SYNTHETIC_", "REWRITTEN_SYNTHETIC_")
	}
	changed := encodeRows(rows)
	after, err := inspectJournal(t.Context(), changed, current.ID, current.Model, file)
	if err != nil {
		t.Fatal("coherent old prompt mutation should reach frozen-prefix guard", err)
	}
	trace, err := parseResult(stdout, current.ID, current.Model, after.input, file)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyJournal(after, before, trace, after.input, current.Controller, true, file); err == nil {
		t.Fatal("coherent old business bytes were rewritten")
	}
}

func TestSkillContextMustBindOriginalBodyAndResources(t *testing.T) {
	for _, change := range []string{"body", "reference-hash", "resource-path", "plugin-name"} {
		t.Run(change, func(t *testing.T) {
			raw, _, c, file := capturedFixture(t, "skill-0")
			rows := nativeRows(t, raw)
			switch change {
			case "body":
				dataOf(rows[findRow(t, rows, "skill.invoked")])["content"] = "INVENTED"
			case "plugin-name":
				dataOf(rows[findRow(t, rows, "skill.invoked")])["pluginName"] = "unassigned"
			case "reference-hash":
				dataOf(rows[findRow(t, rows, "skill.context_delivered_ref")])["contentId"] = "sha256:" + strings.Repeat("0", 64)
			case "resource-path":
				d := dataOf(rows[findRow(t, rows, "skill.context_delivered_ref")])
				d["prefix"] = d["prefix"].(string) + "  - /outside/secret\n"
			}
			if _, err := inspectJournal(t.Context(), encodeRows(rows), c.ID, c.Model, file); err == nil {
				t.Fatal("unbound original Skill context admitted")
			}
		})
	}
}

func removeNativeRow(rows []map[string]any, index int) []map[string]any {
	removed, parent := rows[index]["id"], rows[index]["parentId"]
	for _, row := range rows {
		if row["parentId"] == removed {
			row["parentId"] = parent
		}
	}
	return append(rows[:index], rows[index+1:]...)
}

func TestRestoredNativeContextAndToolBaselineCannotBeOmitted(t *testing.T) {
	for _, kind := range []string{"system.message", "session.tool_baseline"} {
		t.Run(kind, func(t *testing.T) {
			raw, _, c, file := capturedFixture(t, "file-0")
			rows := nativeRows(t, raw)
			rows = removeNativeRow(rows, findRow(t, rows, kind))
			if _, err := inspectJournal(t.Context(), encodeRows(rows), c.ID, c.Model, file); err == nil {
				t.Fatal("native effective context omitted while preserving parent chain")
			}
		})
	}
}

func TestSkillContextReferenceCannotMoveToAnotherMainParent(t *testing.T) {
	for _, reparent := range []bool{false, true} {
		t.Run(fmt.Sprintf("reparent-%t", reparent), func(t *testing.T) {
			raw, stdout, c, file := capturedFixture(t, "skill-0")
			rows := nativeRows(t, raw)
			index := findRow(t, rows, "skill.context_delivered_ref")
			ref := rows[index]
			rows = append(rows[:index], rows[index+1:]...)
			end := findRow(t, rows, "assistant.turn_end")
			if reparent {
				ref["parentId"] = rows[end]["id"]
			}
			rows = append(rows[:end+1], append([]map[string]any{ref}, rows[end+1:]...)...)
			proof, err := inspectJournal(t.Context(), encodeRows(rows), c.ID, c.Model, file)
			if err != nil {
				return
			}
			trace, err := parseResult(stdout, c.ID, c.Model, proof.input, file)
			if err == nil && verifyJournal(proof, journalProof{}, trace, proof.input, c.Controller, false, file) == nil {
				t.Fatal("Skill reference moved from its original invocation was accepted")
			}
		})
	}
}

func TestPrintedToolCopiesAndCurrentEventIdentityStayBound(t *testing.T) {
	for _, mutation := range []string{"content", "detailedContent", "contents", "event-id", "foreign-parent"} {
		t.Run(mutation, func(t *testing.T) {
			raw, stdout, c, file := capturedFixture(t, "file-0")
			proof, err := inspectJournal(t.Context(), raw, c.ID, c.Model, file)
			if err != nil {
				t.Fatal(err)
			}
			rows := nativeRows(t, stdout)
			row := rows[findRow(t, rows, "tool.execution_complete")]
			switch mutation {
			case "event-id":
				row["id"] = "11111111-1111-4111-8111-111111111111"
			case "foreign-parent":
				row["parentId"] = "11111111-1111-4111-8111-111111111111"
			case "contents":
				dataOf(row)["result"].(map[string]any)["contents"].([]any)[0].(map[string]any)["text"] = "INVENTED"
			default:
				dataOf(row)["result"].(map[string]any)[mutation] = "INVENTED"
			}
			trace, err := parseResult(encodeRows(rows), c.ID, c.Model, proof.input, file)
			if err == nil && verifyJournal(proof, journalProof{}, trace, proof.input, c.Controller, false, file) == nil {
				t.Fatal("stdout display or current event proof detached from durable result")
			}
		})
	}
}

func TestCapturedStableContextReusesOriginalSystemAndCheckpoint(t *testing.T) {
	var before journalProof
	for round := range 2 {
		raw, stdout, c, file := capturedFixture(t, fmt.Sprintf("text-stable-%d", round))
		proof, err := inspectJournal(t.Context(), raw, c.ID, c.Model, file)
		if err != nil {
			t.Fatal(err)
		}
		trace, err := parseResult(stdout, c.ID, c.Model, proof.input, file)
		if err != nil {
			t.Fatal(err)
		}
		if err := verifyJournal(proof, before, trace, proof.input, c.Controller, round != 0, file); err != nil {
			t.Fatal(err)
		}
		if round == 1 {
			counts := map[string]int{}
			for _, event := range proof.events {
				counts[event.kind]++
			}
			if proof.users != 2 || counts["system.message"] != 1 || counts["session.usage_checkpoint"] != 1 {
				t.Fatal("fixture no longer demonstrates original effective context/checkpoint reuse")
			}
		}
		before = proof
	}
}

func TestInheritedSystemRequiresSameCWDAndValidatedOriginalContext(t *testing.T) {
	for _, mutation := range []string{"missing-original", "different-cwd", "duplicate-current", "late-current"} {
		t.Run(mutation, func(t *testing.T) {
			raw, _, c, file := capturedFixture(t, "text-stable-1")
			rows := nativeRows(t, raw)
			system := findRow(t, rows, "system.message")
			switch mutation {
			case "missing-original":
				rows = removeNativeRow(rows, system)
			case "different-cwd":
				dataOf(rows[findRow(t, rows, "session.resume")])["context"].(map[string]any)["cwd"] = "/different-controller"
			case "duplicate-current", "late-current":
				// Add a second system with an otherwise valid, unique main-chain
				// identity so rejection is about context placement, not duplicate IDs.
				copy := nativeRows(t, encodeRows([]map[string]any{rows[system]}))[0]
				copy["id"] = "11111111-1111-4111-8111-111111111111"
				insert := system + 1
				if mutation == "late-current" {
					insert = findRow(t, rows, "assistant.turn_start") + 1
				}
				copy["parentId"] = rows[insert-1]["id"]
				for _, row := range rows[insert:] {
					if row["parentId"] == copy["parentId"] {
						row["parentId"] = copy["id"]
					}
				}
				rows = append(rows[:insert], append([]map[string]any{copy}, rows[insert:]...)...)
			}
			if _, err := inspectJournal(t.Context(), encodeRows(rows), c.ID, c.Model, file); err == nil {
				t.Fatal("invalid inherited native system context accepted")
			}
		})
	}
}

func TestInheritedSystemPrintParentExceptionCannotEscapeItsFirstCurrentStart(t *testing.T) {
	for _, mutation := range []string{"known-parent", "noncore-parent", "null-parent", "event-id", "timestamp", "assistant-parent", "user-parent", "fresh-context"} {
		t.Run(mutation, func(t *testing.T) {
			name := "text-stable-1"
			if mutation == "fresh-context" {
				name = "text-0"
			}
			raw, stdout, c, file := capturedFixture(t, name)
			proof, err := inspectJournal(t.Context(), raw, c.ID, c.Model, file)
			if err != nil {
				t.Fatal(err)
			}
			var before journalProof
			continuation := mutation != "fresh-context"
			if continuation {
				beforeRaw, _, _, _ := capturedFixture(t, "text-stable-0")
				before, err = inspectJournal(t.Context(), beforeRaw, c.ID, c.Model, file)
				if err != nil {
					t.Fatal(err)
				}
			}
			baseline, err := parseResult(stdout, c.ID, c.Model, proof.input, file)
			if err != nil || verifyJournal(proof, before, baseline, proof.input, c.Controller, continuation, file) != nil {
				t.Fatal("negative control has no valid original baseline", err)
			}
			rows := nativeRows(t, stdout)
			start := rows[findRow(t, rows, "assistant.turn_start")]
			switch mutation {
			case "known-parent":
				start["parentId"] = rows[0]["id"]
			case "noncore-parent":
				start["parentId"] = rows[findRow(t, rows, "session.skills_loaded")]["id"]
			case "null-parent":
				start["parentId"] = nil
			case "event-id":
				start["id"] = "11111111-1111-4111-8111-111111111111"
			case "timestamp":
				start["timestamp"] = "2026-11-28T00:00:00.000Z"
			case "assistant-parent":
				rows[findRow(t, rows, "assistant.message")]["parentId"] = "11111111-1111-4111-8111-111111111111"
			case "user-parent":
				rows[findRow(t, rows, "user.message")]["parentId"] = "11111111-1111-4111-8111-111111111111"
			case "fresh-context":
				start["parentId"] = "11111111-1111-4111-8111-111111111111"
			}
			trace, err := parseResult(encodeRows(rows), c.ID, c.Model, proof.input, file)
			if err == nil && verifyJournal(proof, before, trace, proof.input, c.Controller, continuation, file) == nil {
				t.Fatal("native inherited parent exception escaped its observed scope")
			}
		})
	}
}
