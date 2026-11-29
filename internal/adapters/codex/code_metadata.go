package codex

import (
	"encoding/json"
	"fmt"
)

// Ordinals plus history/sample counters are native control state, not an
// excuse to discard old messages or accept incomplete retained user content.
func checkCodeMetadata(raw []byte, p map[string]json.RawMessage, t *codeTurn, history, sampled, input *int64, seen map[string]bool) error {
	bad := func() error { return fmt.Errorf("code native history control changed") }
	m, e := codeObject(raw)
	if e != nil || !codeKeys(m, "history_sequence", "sampled_through_sequence", "client_authored", "mcp_attribution", "model_search_state", "retained_source", "user_input_order", "fallback_token_limit_override") || !codeSame(m["client_authored"], []byte(`false`)) || !codeEqual(m, "model_search_state", "unused") {
		return bad()
	}
	n, e := codeInt(m, "history_sequence")
	if e != nil || n != *history+1 {
		return bad()
	}
	kind, _ := codeString(p, "type")
	if kind == "reasoning" && !codeKeys(m, "history_sequence", "sampled_through_sequence", "client_authored", "model_search_state") {
		return bad()
	}
	role, _ := codeString(p, "role")
	if kind == "reasoning" || !t.reasonReady && (kind == "function_call" || kind == "custom_tool_call" || kind == "message" && role == "assistant") {
		*sampled = *history
	}
	n, e = codeInt(m, "sampled_through_sequence")
	if e != nil || n != *sampled {
		return bad()
	}
	*history++
	if v, ok := m["mcp_attribution"]; ok && !codeSame(v, []byte(`{"status":"none"}`)) {
		return bad()
	}
	if _, ok := m["fallback_token_limit_override"]; ok {
		n, e := codeInt(m, "fallback_token_limit_override")
		if e != nil || n != 12000 {
			return bad()
		}
	}
	if _, ok := m["user_input_order"]; ok {
		n, e := codeInt(m, "user_input_order")
		if e != nil || n != *input {
			return bad()
		}
		*input++
	}
	if kind == "message" && (role == "assistant" || (role == "user" && m["user_input_order"] != nil)) {
		if m["retained_source"] == nil {
			return bad()
		}
	}
	if v, ok := m["retained_source"]; ok {
		source, e := codeObject(v)
		if e != nil || !codeKeys(source, "id", "revision", "complete") || !codeSame(source["complete"], []byte(`true`)) {
			return bad()
		}
		identity, e := codeObject(source["id"])
		id, _ := codeString(p, "id")
		if e != nil || !codeKeys(identity, "message_id", "turn_id", "role") || !codeEqual(identity, "message_id", id) || !codeEqual(identity, "turn_id", t.ID) || !codeEqual(identity, "role", role) {
			return bad()
		}
		revision, e := codeString(source, "revision")
		if e != nil || revision == "" || seen[revision] {
			return bad()
		}
		seen[revision] = true
	}
	return nil
}
