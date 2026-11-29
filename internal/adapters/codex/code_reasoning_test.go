package codex

import (
	"bytes"
	"strings"
	"testing"
)

// These harmless complete graphs exercise the real reader in ordinary CI.
// Their profile and paths are explicitly synthetic, not native restore bytes.
func TestCodeReasoningAndCommentaryGraphs(t *testing.T) {
	var before codeJournal
	for _, name := range []string{"round-0", "round-1", "round-2"} {
		raw, stdout, format := codeUnitFixtureAt(t, "code-reasoning-synthetic", name)
		trace, err := parseCodeStdout(stdout)
		if err != nil {
			t.Fatal(name, err)
		}
		proof, err := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
		if err != nil {
			t.Fatal(name, err)
		}
		last := proof.Turns[len(proof.Turns)-1]
		if err = verifyCodeJournal(proof, before, trace, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")); err != nil {
			t.Fatal(name, err)
		}
		if len(last.Reasoning) < 4 || len(last.Views) < 4 || last.Views[len(last.Views)-1].Kind != "agent_message" {
			t.Fatal("fixture did not cover the complete reasoning/commentary/final graph")
		}
		if _, err = parseCodeJournal(t.Context(), raw, trace.ID, "gpt-5.5", "operator"); err == nil {
			t.Fatal("production accepted synthetic bundled instructions")
		}
		before = proof
	}
}

func codeUnitReorder(rows []map[string]any, from, to int) []map[string]any {
	row := rows[from]
	rows = append(rows[:from], rows[from+1:]...)
	rows = append(rows, nil)
	copy(rows[to+1:], rows[to:])
	rows[to] = row
	for i := range rows {
		rows[i]["ordinal"] = i
	}
	return rows
}

func TestCodeFinalProjectionCannotPrecedeNativeActions(t *testing.T) {
	raw, stdout, format := codeUnitFixture(t, "round-0")
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format); err != nil {
		t.Fatal("invalid baseline", err)
	}
	for _, afterOneAction := range []bool{false, true} {
		rows := codeUnitRows(raw)
		projection, target := -1, -1
		calls := 0
		for i, row := range rows {
			p := codeUnitPayload(row)
			item, _ := p["item"].(map[string]any)
			if item["type"] == "AgentMessage" {
				projection = i
			}
			if p["type"] == "function_call" || p["type"] == "custom_tool_call" {
				if (!afterOneAction && calls == 0) || (afterOneAction && calls == 1) {
					target = i
				}
				calls++
			}
		}
		if projection < 0 || target < 0 || target >= projection {
			t.Fatal("missing mutation target")
		}
		if _, err = parseCodeJournalWithFormat(t.Context(), codeUnitEncode(codeUnitReorder(rows, projection, target)), trace.ID, "gpt-5.5", "operator", format); err == nil {
			t.Fatalf("accepted final projection before native action (one complete action=%v)", afterOneAction)
		}
	}
}

func TestCodeReasoningAndCommentaryRejectsChangedEvidence(t *testing.T) {
	raw, stdout, format := codeUnitFixtureAt(t, "code-reasoning-synthetic", "round-0")
	trace, err := parseCodeStdout(stdout)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
	if err != nil {
		t.Fatal("invalid baseline", err)
	}
	mutations := map[string]func([]map[string]any){
		"reasoning-summary": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["type"] == "reasoning" {
					p["summary"].([]any)[0].(map[string]any)["text"] = "invented summary"
					return
				}
			}
		},
		"reasoning-id": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["type"] == "reasoning" {
					p["id"] = "rs_foreign"
					return
				}
			}
		},
		"reasoning-turn": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["type"] == "reasoning" {
					p["internal_chat_message_metadata_passthrough"].(map[string]any)["turn_id"] = "foreign"
					return
				}
			}
		},
		"reasoning-empty-encrypted": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["type"] == "reasoning" {
					p["encrypted_content"] = ""
					return
				}
			}
		},
		"reasoning-nonempty-raw": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["type"] == "Reasoning" {
					item["raw_content"] = []any{"unobserved"}
					return
				}
			}
		},
		"reasoning-unknown-field": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["type"] == "Reasoning" {
					item["overwrite"] = true
					return
				}
			}
		},
		"unpaired-reasoning": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["type"] == "Reasoning" {
					item["id"] = "rs_without_response"
					return
				}
			}
		},
		"commentary-phase-mismatch": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["phase"] == "commentary" {
					p["phase"] = "final_answer"
					return
				}
			}
		},
		"commentary-id-mismatch": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["phase"] == "commentary" {
					item["id"] = "msg_other"
					return
				}
			}
		},
		"commentary-text-mismatch": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				if p["phase"] == "commentary" {
					p["content"].([]any)[0].(map[string]any)["text"] = "invented commentary"
					return
				}
			}
		},
		"unknown-phase": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["phase"] == "commentary" {
					item["phase"] = "unobserved"
					return
				}
			}
		},
		"null-phase": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["phase"] == "commentary" {
					item["phase"] = nil
					return
				}
			}
		},
		"commentary-cannot-finish": func(rows []map[string]any) {
			for _, row := range rows {
				p := codeUnitPayload(row)
				item, _ := p["item"].(map[string]any)
				if item["phase"] == "final_answer" {
					item["phase"] = "commentary"
				}
				if p["phase"] == "final_answer" {
					p["phase"] = "commentary"
				}
			}
		},
	}
	for name, change := range mutations {
		t.Run(name, func(t *testing.T) {
			rows := codeUnitRows(raw)
			change(rows)
			if _, err := parseCodeJournalWithFormat(t.Context(), codeUnitEncode(rows), trace.ID, "gpt-5.5", "operator", format); err == nil {
				t.Fatal("accepted changed native reasoning/commentary evidence")
			}
		})
	}
	for _, swapViews := range []bool{false, true} {
		rows := codeUnitRows(stdout)
		var indices []int
		for i, row := range rows {
			item, _ := row["item"].(map[string]any)
			if item["type"] == "reasoning" || item["type"] == "agent_message" {
				indices = append(indices, i)
			}
		}
		if swapViews {
			first := rows[indices[0]]["item"].(map[string]any)
			second := rows[indices[1]]["item"].(map[string]any)
			first["type"], second["type"] = second["type"], first["type"]
			first["text"], second["text"] = second["text"], first["text"]
		} else {
			rows[indices[0]]["item"].(map[string]any)["text"] = "invented printed summary"
		}
		changed, err := parseCodeStdout(codeUnitEncode(rows))
		if err != nil {
			t.Fatal("projection control must reach journal cross-check", err)
		}
		last := baseline.Turns[0]
		if err = verifyCodeJournal(baseline, codeJournal{}, changed, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")); err == nil {
			t.Fatal("accepted altered printed view or cross-kind order")
		}
	}
}

func TestCodeOldReasoningMustRemainOriginalPrefix(t *testing.T) {
	raw, stdout, format := codeUnitFixtureAt(t, "code-reasoning-synthetic", "round-0")
	trace, _ := parseCodeStdout(stdout)
	before, err := parseCodeJournalWithFormat(t.Context(), raw, trace.ID, "gpt-5.5", "operator", format)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, afterStdout, _ := codeUnitFixtureAt(t, "code-reasoning-synthetic", "round-1")
	afterRaw = bytes.Replace(afterRaw, []byte("opaque-synthetic-code-reasoning-0"), []byte("different-synthetic-code-reasoning"), 1)
	after, err := parseCodeJournalWithFormat(t.Context(), afterRaw, trace.ID, "gpt-5.5", "operator", format)
	if err != nil {
		t.Fatal("otherwise coherent changed encrypted history", err)
	}
	current, _ := parseCodeStdout(afterStdout)
	last := after.Turns[len(after.Turns)-1]
	if err = verifyCodeJournal(after, before, current, last.Prompt, last.CWD, strings.TrimSuffix(last.SkillRoot, "/.codex/skills/.system")); err == nil {
		t.Fatal("accepted changed original reasoning history")
	}
}
