package codex

import (
	"encoding/json"
	"fmt"
	"strings"
)

type codeReasoning struct {
	ID        string
	Summary   []string
	Encrypted string
	At        int
	complete  bool
}
type codeOutputView struct {
	Kind, Text string
	At         int
}

func codeReasoningItem(t *codeTurn, p map[string]json.RawMessage) error {
	if !t.context || !t.userItem || t.done || t.Text != "" || t.projectedText != "" || t.projection != nil || len(t.Actions) > 0 && !t.Actions[len(t.Actions)-1].returned || len(t.Reasoning) > 0 && (!t.Reasoning[len(t.Reasoning)-1].complete || t.Reasoning[len(t.Reasoning)-1].At == len(t.Actions)) || !codeKeys(p, "type", "id", "summary_text", "raw_content") || !codeSame(p["raw_content"], []byte(`[]`)) {
		return fmt.Errorf("unmatched native reasoning item")
	}
	id, e := codeString(p, "id")
	if e != nil || !strings.HasPrefix(id, "rs_") || len(id) > 256 {
		return fmt.Errorf("invalid native reasoning identity")
	}
	var summary []string
	if json.Unmarshal(p["summary_text"], &summary) != nil || codeSame(p["summary_text"], []byte(`null`)) || len(summary) > 2 {
		return fmt.Errorf("unsupported native reasoning summary")
	}
	for _, v := range summary {
		if v == "" || len(v) > 64<<10 {
			return fmt.Errorf("unbounded native reasoning summary")
		}
	}
	t.Reasoning = append(t.Reasoning, codeReasoning{ID: id, Summary: summary, At: len(t.Actions)})
	if len(summary) > 0 {
		t.Views = append(t.Views, codeOutputView{Kind: "reasoning", Text: strings.Join(summary, "\n"), At: len(t.Actions)})
	}
	return nil
}
func codeReasoningResponse(t *codeTurn, p map[string]json.RawMessage) error {
	if len(t.Reasoning) == 0 || t.reasonReady || !codeKeys(p, "type", "id", "summary", "content", "encrypted_content", "internal_chat_message_metadata_passthrough") || !codeSame(p["content"], []byte(`null`)) {
		return fmt.Errorf("unsupported native reasoning response")
	}
	meta, e := codeObject(p["internal_chat_message_metadata_passthrough"])
	if e != nil || !codeKeys(meta, "turn_id") || !codeEqual(meta, "turn_id", t.ID) {
		return fmt.Errorf("foreign reasoning turn identity")
	}
	r := &t.Reasoning[len(t.Reasoning)-1]
	if r.complete || !codeEqual(p, "id", r.ID) {
		return fmt.Errorf("foreign native reasoning response")
	}
	parts, e := codeArray(p["summary"])
	if e != nil || len(parts) != len(r.Summary) {
		return fmt.Errorf("native reasoning summaries differ")
	}
	for i, raw := range parts {
		o, e := codeObject(raw)
		if e != nil || !codeKeys(o, "type", "text") || !codeEqual(o, "type", "summary_text") || !codeEqual(o, "text", r.Summary[i]) {
			return fmt.Errorf("native reasoning summary differs from completed item")
		}
	}
	encrypted, e := codeString(p, "encrypted_content")
	if e != nil || encrypted == "" || len(encrypted) > 64<<10 || strings.ContainsRune(encrypted, 0) {
		return fmt.Errorf("unsupported native reasoning encrypted data")
	}
	r.Encrypted = encrypted
	r.complete = true
	t.reasonReady = true
	return nil
}
