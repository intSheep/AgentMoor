package kimi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const testSessionID = "session_554238cc-c792-4c79-a97e-f7e8bce45a00"

type wireRecord map[string]any

// Synthetic records use the fixed 2.8.1 durable protocol, not private user data.
func textWire(turns ...string) []wireRecord {
	records := []wireRecord{
		{"type": "metadata", "protocol_version": "1.5", "min_protocol_version": "1.5"},
		{"type": "environment.set_binding", "agentId": "main", "environmentId": "local"},
		{"type": "profile.bind", "agentId": "main", "profileName": textProfile, "modelAlias": modelAlias,
			"thinkingEffort": "off", "systemPrompt": textPrompt, "environmentDisclosure": wireRecord{"cwd": "/synthetic/workspace"},
			"agentsMdPaths": []any{}, "activeToolNames": []any{}, "disallowedTools": []any{"select_tools"}, "subagents": []any{}},
		{"type": "permission.set_mode", "agentId": "main", "mode": "auto"},
	}
	for turn, answer := range turns {
		promptID := "synthetic-prompt-" + strings.Repeat("x", turn+1)
		stepID := "synthetic-step-" + strings.Repeat("x", turn+1)
		records = append(records,
			wireRecord{"type": "turn.prompt", "agentId": "main", "turnId": turn, "promptId": promptID, "trigger": "normal", "input": []any{wireRecord{"type": "text", "text": "synthetic input"}}},
			wireRecord{"type": "context.append_message", "agentId": "main", "message": wireRecord{"role": "user", "content": []any{wireRecord{"type": "text", "text": "synthetic input"}}, "toolCalls": []any{}}},
			wireRecord{"type": "context.append_loop_event", "agentId": "main", "event": wireRecord{"type": "step.begin", "uuid": stepID, "turnId": turnString(turn), "step": 1}},
			wireRecord{"type": "llm.tools_snapshot", "agentId": "main", "tools": []any{}},
			wireRecord{"type": "context.append_loop_event", "agentId": "main", "event": wireRecord{"type": "content.part", "uuid": "synthetic-part", "turnId": turnString(turn), "step": 1, "stepUuid": stepID, "block": 0, "part": wireRecord{"type": "text", "text": answer}}},
			wireRecord{"type": "context.append_loop_event", "agentId": "main", "event": wireRecord{"type": "step.end", "uuid": stepID, "turnId": turnString(turn), "step": 1, "finishReason": "end_turn", "providerFinishReason": "completed", "rawFinishReason": "stop"}},
			wireRecord{"type": "turn.ended", "agentId": "main", "turnId": turn, "reason": "completed", "continuation": "none"},
			wireRecord{"type": "prompt.completed", "agentId": "main", "promptId": promptID, "reason": "completed"},
		)
	}
	return records
}

func turnString(turn int) string {
	return strconv.Itoa(turn)
}

func encodeWire(t *testing.T, records []wireRecord) []byte {
	t.Helper()
	var raw bytes.Buffer
	for _, record := range records {
		if err := json.NewEncoder(&raw).Encode(record); err != nil {
			t.Fatal(err)
		}
	}
	return raw.Bytes()
}

func nestedRecord(record wireRecord, field string) wireRecord {
	return record[field].(wireRecord)
}

func TestWireRebuildsCompleteDurableTextForCurrentTurn(t *testing.T) {
	records := textWire("old answer", "first ")
	// Each content.part is a whole content block, not a stream delta. The
	// native reducer appends blocks in order within its matching open step.
	part := wireRecord{"type": "context.append_loop_event", "agentId": "main", "event": wireRecord{"type": "content.part", "turnId": "1", "step": 1, "stepUuid": "synthetic-step-xx", "block": 1, "part": wireRecord{"type": "text", "text": "second\n"}}}
	records = append(records[:17], append([]wireRecord{part}, records[17:]...)...)
	proof, err := inspectWire(t.Context(), encodeWire(t, records), "/synthetic/workspace")
	if err != nil || proof.Text != "first second\n" || proof.Turn != 1 || proof.Input != "synthetic input" || proof.PromptID != "synthetic-prompt-xx" || !proof.StepOK || !proof.Ended || !proof.Complete {
		t.Fatalf("durable proof = %+v, error = %v", proof, err)
	}
}

func TestWireRejectsExecutableOrUnsupportedHistory(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func([]wireRecord) []wireRecord
	}{
		{"profile-tools", func(r []wireRecord) []wireRecord { r[2]["activeToolNames"] = []any{"Bash"}; return r }},
		{"missing-tools", func(r []wireRecord) []wireRecord { delete(r[2], "activeToolNames"); return r }},
		{"null-delegates", func(r []wireRecord) []wireRecord { r[2]["subagents"] = nil; return r }},
		{"missing-deny-select-tools", func(r []wireRecord) []wireRecord { delete(r[2], "disallowedTools"); return r }},
		{"missing-thinking", func(r []wireRecord) []wireRecord { delete(r[2], "thinkingEffort"); return r }},
		{"unknown-profile-callback", func(r []wireRecord) []wireRecord { r[2]["onResume"] = "Bash"; return r }},
		{"mixed-case-profile-field", func(r []wireRecord) []wireRecord { r[2]["ActiveToolNames"] = []any{"Bash"}; return r }},
		{"another-profile", func(r []wireRecord) []wireRecord { r[2]["profileName"] = "default"; return r }},
		{"another-model", func(r []wireRecord) []wireRecord { r[2]["modelAlias"] = "customer-model"; return r }},
		{"another-workspace", func(r []wireRecord) []wireRecord { r[1]["cwd"] = "/elsewhere"; return r }},
		{"remote-environment", func(r []wireRecord) []wireRecord { r[1]["environmentId"] = "remote"; return r }},
		{"another-agent", func(r []wireRecord) []wireRecord { r[7]["agentId"] = "other"; return r }},
		{"missing-agent", func(r []wireRecord) []wireRecord { delete(r[7], "agentId"); return r }},
		{"unsafe-permission-mode", func(r []wireRecord) []wireRecord { r[3]["mode"] = "yolo"; return r }},
		{"executable-tool-snapshot", func(r []wireRecord) []wireRecord { r[7]["tools"] = []any{wireRecord{"name": "Bash"}}; return r }},
		{"context-tool-call", func(r []wireRecord) []wireRecord {
			nestedRecord(r[5], "message")["toolCalls"] = []any{"Bash"}
			return r
		}},
		{"non-text-part", func(r []wireRecord) []wireRecord {
			nestedRecord(nestedRecord(r[8], "event"), "part")["type"] = "image"
			return r
		}},
		{"tool-loop-event", func(r []wireRecord) []wireRecord { nestedRecord(r[8], "event")["type"] = "tool.call"; return r }},
		{"config-activation", func(r []wireRecord) []wireRecord {
			return append(r, wireRecord{"type": "config.update", "agentId": "main", "activeToolNames": []any{"Bash"}})
		}},
		{"dynamic-tools", func(r []wireRecord) []wireRecord {
			return append(r, wireRecord{"type": "tools.set_active_tools", "agentId": "main", "names": []any{"Bash"}})
		}},
		{"registered-tool", func(r []wireRecord) []wireRecord {
			return append(r, wireRecord{"type": "tools.register", "agentId": "main"})
		}},
		{"unknown-event", func(r []wireRecord) []wireRecord {
			return append(r, wireRecord{"type": "future.execution", "agentId": "main"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := inspectWire(t.Context(), encodeWire(t, tc.edit(textWire("answer"))), "/synthetic/workspace"); err == nil {
				t.Fatal("accepted unsupported text execution history")
			}
		})
	}
}

func TestWireRejectsIncompleteOrMismatchedStepEvidence(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func([]wireRecord) []wireRecord
	}{
		{"missing-begin", func(r []wireRecord) []wireRecord { return append(r[:6], r[7:]...) }},
		{"missing-part", func(r []wireRecord) []wireRecord { return append(r[:8], r[9:]...) }},
		{"missing-step-end", func(r []wireRecord) []wireRecord { return append(r[:9], r[10:]...) }},
		{"empty-answer", func(r []wireRecord) []wireRecord {
			nestedRecord(nestedRecord(r[8], "event"), "part")["text"] = " \n"
			return r
		}},
		{"wrong-part-turn", func(r []wireRecord) []wireRecord { nestedRecord(r[8], "event")["turnId"] = "1"; return r }},
		{"wrong-part-step", func(r []wireRecord) []wireRecord { nestedRecord(r[8], "event")["step"] = 2; return r }},
		{"wrong-part-uuid", func(r []wireRecord) []wireRecord { nestedRecord(r[8], "event")["stepUuid"] = "another-step"; return r }},
		{"nonconsecutive-block", func(r []wireRecord) []wireRecord { nestedRecord(r[8], "event")["block"] = 1; return r }},
		{"wrong-end-uuid", func(r []wireRecord) []wireRecord { nestedRecord(r[9], "event")["uuid"] = "another-step"; return r }},
		{"wrong-end-step", func(r []wireRecord) []wireRecord { nestedRecord(r[9], "event")["step"] = 2; return r }},
		{"length-finish", func(r []wireRecord) []wireRecord { nestedRecord(r[9], "event")["rawFinishReason"] = "length"; return r }},
		{"another-prompt-completed", func(r []wireRecord) []wireRecord { r[11]["promptId"] = "another-prompt"; return r }},
		{"duplicate-end", func(r []wireRecord) []wireRecord { return append(r, r[10]) }},
		{"duplicate-completed", func(r []wireRecord) []wireRecord { return append(r, r[11]) }},
		{"open-step-after-completed", func(r []wireRecord) []wireRecord { return append(r, r[6]) }},
		{"part-after-completed", func(r []wireRecord) []wireRecord { return append(r, r[8]) }},
		{"second-step", func(r []wireRecord) []wireRecord { return append(r[:10], append([]wireRecord{r[6]}, r[10:]...)...) }},
		{"new-incomplete-turn", func(r []wireRecord) []wireRecord { return append(r, textWire("old", "new")[12]) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := inspectWire(t.Context(), encodeWire(t, tc.edit(textWire("answer"))), "/synthetic/workspace"); err == nil {
				t.Fatal("accepted stale, incomplete or unrelated response proof")
			}
		})
	}
}

func TestWireRejectsMalformedAndCancelledInput(t *testing.T) {
	raw := encodeWire(t, textWire("answer"))
	for label, input := range map[string][]byte{
		"empty": nil, "partial-line": bytes.TrimSuffix(raw, []byte("\n")), "oversized": bytes.Repeat([]byte{'x'}, maxWire+1),
		"duplicate-sensitive-key": bytes.Replace(raw, []byte(`"activeToolNames":[]`), []byte(`"activeToolNames":[],"activeToolNames":["Bash"]`), 1),
		"bad-protocol":            bytes.Replace(raw, []byte(`"protocol_version":"1.5"`), []byte(`"protocol_version":"1.6"`), 1),
	} {
		t.Run(label, func(t *testing.T) {
			if _, err := inspectWire(t.Context(), input, "/synthetic/workspace"); err == nil {
				t.Fatal("accepted malformed durable history")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := inspectWire(ctx, raw, "/synthetic/workspace"); !errors.Is(err, context.Canceled) {
		t.Fatal("wire validation ignored cancellation", err)
	}
}

func writeTextSession(t *testing.T, directory string) {
	t.Helper()
	writeKimiFile(t, filepath.Join(directory, "state.json"), []byte(`{"id":"`+testSessionID+`","version":2,"cwd":"/synthetic/workspace","archived":false,"agents":{"main":{"type":"main","homedir":"/original/home"}},"custom":{},"lastTurnReason":"completed"}`))
	writeKimiFile(t, filepath.Join(directory, "agents/main/wire.jsonl"), encodeWire(t, textWire("answer")))
	writeKimiFile(t, filepath.Join(directory, "notify/state.json"), []byte(`{"enabled":false}`))
}

func TestTextSessionRejectsExecutableFilesAndState(t *testing.T) {
	for label, change := range map[string]func(*testing.T, string){
		"unexpected-config": func(t *testing.T, dir string) {
			writeKimiFile(t, filepath.Join(dir, "config.toml"), []byte("hooks = []"))
		},
		"extra-agent": func(t *testing.T, dir string) {
			writeKimiFile(t, filepath.Join(dir, "agents/other/wire.jsonl"), []byte("{}\n"))
		},
		"notify-enabled": func(t *testing.T, dir string) {
			writeKimiFile(t, filepath.Join(dir, "notify/state.json"), []byte(`{"enabled":true}`))
		},
		"custom-state": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `"custom":{}`, `"custom":{"onResume":"Bash"}`)
		},
		"archived": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `"archived":false`, `"archived":true`)
		},
		"symlink-wire": func(t *testing.T, dir string) {
			name := filepath.Join(dir, "agents/main/wire.jsonl")
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "wire.jsonl"), name); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			writeTextSession(t, dir)
			change(t, dir)
			if _, err := inspectTextSession(t.Context(), dir, testSessionID, "/synthetic/workspace"); err == nil {
				t.Fatal("accepted unsupported executable session tree")
			}
		})
	}
	dir := t.TempDir()
	writeTextSession(t, dir)
	proof, err := inspectTextSession(t.Context(), dir, testSessionID, "/synthetic/workspace")
	if err != nil || proof.Text != "answer" || len(proof.Raw) == 0 {
		t.Fatal("rejected synthetic supported text session", err)
	}
}

func TestOmittedOutcomeSummaryStillRequiresCompleteWire(t *testing.T) {
	for _, tc := range []struct {
		name   string
		wire   func([]wireRecord) []byte
		accept bool
	}{
		{"complete-wire", func(r []wireRecord) []byte { return encodeWire(t, r) }, true},
		{"missing-prompt-completion", func(r []wireRecord) []byte { return encodeWire(t, r[:11]) }, false},
		{"missing-turn-end", func(r []wireRecord) []byte { return encodeWire(t, append(r[:10], r[11:]...)) }, false},
		{"truncated-wire", func(r []wireRecord) []byte { return bytes.TrimSuffix(encodeWire(t, r), []byte("\n")) }, false},
		{"new-unfinished-step", func([]wireRecord) []byte { return encodeWire(t, textWire("old answer", "new answer")[:15]) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeTextSession(t, dir)
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `,"lastTurnReason":"completed"`, "")
			writeKimiFile(t, filepath.Join(dir, "agents/main/wire.jsonl"), tc.wire(textWire("answer")))
			proof, err := inspectTextSession(t.Context(), dir, testSessionID, "/synthetic/workspace")
			if tc.accept {
				if err != nil || proof.Text != "answer" || !proof.Complete {
					t.Fatal("optional summary rejected despite complete durable proof", proof, err)
				}
			} else if err == nil {
				t.Fatal("omitting the summary bypassed complete durable proof")
			}
		})
	}
	for _, value := range []string{`null`, `"failed"`, `"cancelled"`, `"unknown"`, `42`} {
		t.Run("present-"+value, func(t *testing.T) {
			dir := t.TempDir()
			writeTextSession(t, dir)
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `"lastTurnReason":"completed"`, `"lastTurnReason":`+value)
			if _, err := inspectTextSession(t.Context(), dir, testSessionID, "/synthetic/workspace"); err == nil {
				t.Fatal("accepted invalid or contradictory explicit outcome summary")
			}
		})
	}
}
