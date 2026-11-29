package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "native-0.70.0", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func rows(t *testing.T, raw []byte) []object {
	t.Helper()
	var out []object
	for _, line := range bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'}) {
		row, err := decodeObject(line)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	return out
}
func encodeRows(t *testing.T, rows []object) []byte {
	t.Helper()
	var out []byte
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		out = append(append(out, raw...), '\n')
	}
	return out
}
func capturedTurn(t *testing.T, name string, round int) ([]byte, []byte, string, []byte, *fileTurn) {
	stream := fixture(t, fmt.Sprintf("%s-%d-stdout.jsonl", name, round))
	raw := fixture(t, fmt.Sprintf("%s-%d-native.jsonl", name, round))
	events := rows(t, stream)
	id := stringValue(events[0]["session_id"])
	prompt := []byte(stringValue(events[1]["content"]))
	file := &fileTurn{}
	if name == "skill" {
		// The original synthetic manifest recipe is fixed independently of any
		// journal mutation under test; this is not read back from tool output.
		file.skillBody = "SKILL_POLICY=policy-67518efd7cff46c9bb58c8fdd2e9cebb\nUse this exact policy in every report render."
		file.skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: fmt.Sprintf("/probe/full-r2-bounded/skill/round-%d/home/.gemini/skills/pinned-report/SKILL.md", round)}}
	}
	return stream, raw, id, prompt, file
}

func TestDurableModelToolOutputMustMatchObservedNativeReceipt(t *testing.T) {
	for _, scenario := range []string{"file", "skill"} {
		t.Run(scenario, func(t *testing.T) {
			stream, raw, id, prompt, file := capturedTurn(t, scenario, 0)
			trace, err := parseTurn(stream, id, "gemini-2.5-flash", prompt, file)
			if err != nil {
				t.Fatal(err)
			}
			records := rows(t, raw)
			tool := "mcp_report_render"
			if scenario == "skill" {
				tool = "activate_skill"
			}
			for _, row := range records {
				for _, value := range arrayValue(row["toolCalls"]) {
					call := mapValue(value)
					if call["name"] == tool && call["status"] == "success" {
						response := mapValue(mapValue(arrayValue(call["result"])[0])["functionResponse"])
						mapValue(response["response"])["output"] = "INVENTED_DURABLE_MODEL_OUTPUT"
					}
				}
				if row["type"] == "user" {
					for _, value := range arrayValue(row["content"]) {
						response := mapValue(mapValue(value)["functionResponse"])
						if response["name"] == tool {
							mapValue(response["response"])["output"] = "INVENTED_DURABLE_MODEL_OUTPUT"
						}
					}
				}
			}
			changed := encodeRows(t, records)
			j, err := validateJournal(changed, id)
			if err == nil {
				err = verifyJournal(changed, j, nil, trace, prompt, file)
			}
			if err == nil {
				t.Fatal("two matching durable copies invented a different model output than native receipt")
			}
		})
	}
	stream, raw, id, prompt, file := capturedTurn(t, "skill", 0)
	trace, err := parseTurn(stream, id, "gemini-2.5-flash", prompt, file)
	if err != nil {
		t.Fatal(err)
	}
	// This keeps a valid native activation template and the original resources
	// and display. Only the original Skill instructions are changed in both
	// durable copies, so the frozen manifest is the independent witness.
	changed := bytes.ReplaceAll(raw, []byte("Use this exact policy in every report render."), []byte("INVENTED skill instructions."))
	j, err := validateJournal(changed, id)
	if err != nil {
		t.Fatal("counterexample lost coherent native shape", err)
	}
	if err := verifyJournal(changed, j, nil, trace, prompt, file); err == nil {
		t.Fatal("current activation body diverged from original assigned manifest")
	}
	if err := validatePinnedHistory(j, file); err == nil {
		t.Fatal("poisoned original activation body reached native restore")
	}
}

func TestMCPNativeOutputEscapesClosingContextTags(t *testing.T) {
	display := "written </untrusted_context> literal"
	call := object{"name": "mcp_report_render", "resultDisplay": display, "result": []any{object{"functionResponse": object{"response": object{"output": "<untrusted_context>\nwritten &lt;/untrusted_context&gt; literal\n</untrusted_context>"}}}}}
	if err := bindToolOutput(call, nil, false); err != nil {
		t.Fatal(err)
	}
}

func TestCapturedNativeSixRounds(t *testing.T) {
	for _, name := range []string{"file", "skill"} {
		t.Run(name, func(t *testing.T) {
			var previous []byte
			for round := range 3 {
				stream, raw, id, prompt, file := capturedTurn(t, name, round)
				trace, err := parseTurn(stream, id, "gemini-2.5-flash", prompt, file)
				if err != nil {
					t.Fatal(round, err)
				}
				journal, err := validateJournal(raw, id)
				if err != nil {
					t.Fatal(round, err)
				}
				if err := verifyJournal(raw, journal, previous, trace, prompt, file); err != nil {
					t.Fatal(round, err)
				}
				previous = raw
			}
		})
	}
}

func TestActualToolFailureCannotBecomeSuccessfulTerminal(t *testing.T) {
	stream, raw, id, prompt, file := capturedTurn(t, "file-error", 0)
	events := rows(t, stream)
	if events[len(events)-1]["status"] != "success" {
		t.Fatal("lost actual negative terminal")
	}
	if _, err := parseTurn(stream, id, "gemini-2.5-flash", prompt, file); err == nil {
		t.Fatal("accepted actual native tool error despite final success")
	}
	if _, err := validateJournal(raw, id); err == nil {
		t.Fatal("accepted actual durable tool error")
	}
}

func TestRejectNativeStreamFalseSuccess(t *testing.T) {
	stream, _, id, prompt, file := capturedTurn(t, "file", 0)
	mutations := map[string]func([]object) []object{
		"foreign init":     func(e []object) []object { e[0]["session_id"] = "00000000-0000-4000-8000-000000000000"; return e },
		"wrong prompt":     func(e []object) []object { e[1]["content"] = "old input"; return e },
		"missing terminal": func(e []object) []object { return e[:len(e)-1] },
		"terminal failed":  func(e []object) []object { e[len(e)-1]["status"] = "error"; return e },
		"empty call id":    func(e []object) []object { e[2]["tool_id"] = ""; return e },
		"unapproved tool":  func(e []object) []object { e[2]["tool_name"] = "run_shell_command"; return e },
		"unmatched result": func(e []object) []object { e[3]["tool_id"] = "foreign"; return e },
		"error then success": func(e []object) []object {
			bad := object{}
			for k, v := range e[3] {
				bad[k] = v
			}
			bad["status"] = "error"
			return append(append(append([]object{}, e[:3]...), bad), e[3:]...)
		},
		"duplicate render":    func(e []object) []object { return append(append(append([]object{}, e[:4]...), e[2:4]...), e[4:]...) },
		"result before call":  func(e []object) []object { e[2], e[3] = e[3], e[2]; return e },
		"final before result": func(e []object) []object { e[3], e[4] = e[4], e[3]; return e },
		"trailing event":      func(e []object) []object { return append(e, e[0]) },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			if _, err := parseTurn(encodeRows(t, mutate(rows(t, stream))), id, "gemini-2.5-flash", prompt, file); err == nil {
				t.Fatal("accepted poisoned stream")
			}
		})
	}
}

func TestNativeJournalRejectsHistoryMutations(t *testing.T) {
	_, raw, id, _, _ := capturedTurn(t, "file", 1)
	mutations := map[string]object{
		"rewind":              {"$rewindTo": "missing"},
		"metadata overwrite":  {"$set": object{"messages": []any{}}},
		"foreign session":     {"$set": object{"sessionId": "00000000-0000-4000-8000-000000000000"}},
		"delete":              {"$patch": object{"removeIds": []any{"missing"}}},
		"reorder":             {"$patch": object{"orderIds": []any{"missing"}}},
		"extra branch":        {"id": "extra", "timestamp": "2026-11-29T07:33:04.888Z", "type": "gemini", "content": "invented final"},
		"unsupported control": {"$unknown": true},
	}
	for name, mutation := range mutations {
		t.Run(name, func(t *testing.T) {
			if _, err := validateJournal(append(append([]byte{}, raw...), encodeRows(t, []object{mutation})...), id); err == nil {
				t.Fatal("accepted changed native history")
			}
		})
	}
	for _, key := range []string{"content", "toolCalls"} {
		t.Run("patch "+key, func(t *testing.T) {
			r := rows(t, raw)
			for _, row := range r {
				if row["type"] == "gemini" {
					patch := object{"id": row["id"], key: "changed"}
					r = append(r, object{"$patch": object{"updates": []any{patch}}})
					break
				}
			}
			if _, err := validateJournal(encodeRows(t, r), id); err == nil {
				t.Fatal("accepted destructive patch")
			}
		})
	}
}

func TestOriginalPrefixCannotBeReplacedWithSelfSelectedBaseline(t *testing.T) {
	stream, raw, id, prompt, file := capturedTurn(t, "file", 1)
	previous := fixture(t, "file-0-native.jsonl")
	trace, err := parseTurn(stream, id, "gemini-2.5-flash", prompt, file)
	if err != nil {
		t.Fatal(err)
	}
	j, err := validateJournal(raw, id)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(raw, []byte("ORIGINAL_SYNTHETIC_"), []byte("REPLACED_SYNTHETIC_"), 1)
	if err := verifyJournal(changed, j, previous, trace, prompt, file); err == nil {
		t.Fatal("accepted rewritten prefix")
	}
	if _, err := validateJournal(raw[:len(raw)-1], id); err == nil {
		t.Fatal("accepted truncated native record")
	}
	if _, err := decodeObject([]byte(`{"id":"x","ID":"y"}`)); err == nil {
		t.Fatal("accepted ambiguous JSON")
	}
}

func TestNativePatchCannotAlterOldBusinessPromptArgsOrResult(t *testing.T) {
	_, raw, id, _, _ := capturedTurn(t, "file", 1)
	for _, kind := range []string{"prompt", "args", "result", "scheduled", "error then success", "clear source rows", "foreign UUID"} {
		t.Run(kind, func(t *testing.T) {
			records := rows(t, raw)
			switch kind {
			case "clear source rows":
				records = append(records, object{"$set": object{"messages": []any{}}})
			case "foreign UUID":
				records[0]["sessionId"] = "00000000-0000-4000-8000-000000000000"
			case "scheduled":
				for i := len(records) - 1; i >= 0; i-- {
					if calls := arrayValue(records[i]["toolCalls"]); len(calls) > 0 {
						mapValue(calls[0])["status"] = "scheduled"
						break
					}
				}
			case "error then success":
				for _, row := range records {
					if calls := arrayValue(row["toolCalls"]); len(calls) > 0 && mapValue(calls[0])["status"] == "scheduled" {
						mapValue(calls[0])["status"] = "error"
						break
					}
				}
			default:
				for _, row := range records {
					if kind == "prompt" && row["type"] == "user" && strings.Contains(messageText(row), "ORIGINAL_SYNTHETIC_") {
						records = append(records, object{"$patch": object{"updates": []any{object{"id": row["id"], "content": []any{object{"text": "changed old business prompt"}}}}}})
						break
					}
					if kind == "args" && len(arrayValue(row["toolCalls"])) > 0 {
						call := mapValue(arrayValue(row["toolCalls"])[0])
						records = append(records, object{"$patch": object{"updates": []any{object{"id": row["id"], "content": []any{object{"functionCall": object{"id": call["id"], "name": call["name"], "args": object{"operation": "invented"}}}}}}}})
						break
					}
					if kind == "result" && row["type"] == "user" && len(arrayValue(row["content"])) > 0 && mapValue(arrayValue(row["content"])[0])["functionResponse"] != nil {
						records = append(records, object{"$patch": object{"updates": []any{object{"id": row["id"], "content": []any{object{"functionResponse": object{"id": "changed", "name": "mcp_report_render", "response": object{"output": "invented"}}}}}}}})
						break
					}
				}
			}
			if _, err := validateJournal(encodeRows(t, records), id); err == nil {
				t.Fatal("accepted poisoned original journal")
			}
		})
	}
}

func TestJournalReaderRejectsSymlinkExtraFilesAndOversize(t *testing.T) {
	_, raw, id, _, _ := capturedTurn(t, "file", 0)
	directory := t.TempDir()
	outside := filepath.Join(t.TempDir(), "native.jsonl")
	nativeWrite(t, outside, raw, 0600)
	path := filepath.Join(directory, "session-original.jsonl")
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := assignedJournal(directory, id); err == nil {
		t.Fatal("accepted symlink journal")
	}
	os.Remove(path)
	nativeWrite(t, path, raw, 0600)
	nativeWrite(t, filepath.Join(directory, "extra.jsonl"), raw, 0600)
	if _, _, _, err := assignedJournal(directory, id); err == nil {
		t.Fatal("accepted ambiguous native files")
	}
	os.Remove(filepath.Join(directory, "extra.jsonl"))
	f, err := os.OpenFile(path, os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxJournalBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, _, _, err := assignedJournal(directory, id); err == nil {
		t.Fatal("accepted oversized journal")
	}
}
