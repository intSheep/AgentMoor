package qwencode

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

func nonnegative(o map[string]json.RawMessage, keys ...string) bool {
	for _, k := range keys {
		var n int64
		if json.Unmarshal(o[k], &n) != nil || n < 0 {
			return false
		}
	}
	return true
}
func timestampField(o map[string]json.RawMessage, key string) bool {
	v, e := stringField(o, key)
	if e != nil {
		return false
	}
	_, e = time.Parse(time.RFC3339Nano, v)
	return e == nil
}

func (s *journalState) system(o map[string]json.RawMessage, row int) error {
	bad := func() error { return fmt.Errorf("unsupported, reordered or failed Qwen system evidence") }
	if onlyKeys(o, "uuid", "parentUuid", "sessionId", "timestamp", "type", "provenance", "cwd", "version", "subtype", "systemPayload", "message") != nil {
		return bad()
	}
	kind, err := stringField(o, "subtype")
	if err != nil {
		return err
	}
	if kind == "permission_context_snapshot" {
		t := s.current()
		if t == nil || !t.attributed || s.permission || s.activeRequest != "" || s.apiReady || len(t.semantics) != 0 || o["systemPayload"] != nil {
			return bad()
		}
		parts, err := nativeParts(o["message"], "user")
		if err != nil || len(parts) != 1 {
			return bad()
		}
		p, err := object(parts[0])
		if err != nil || onlyKeys(p, "text", "partMetadata") != nil {
			return bad()
		}
		m, err := object(p["partMetadata"])
		if err != nil || onlyKeys(m, "qwen-code:permission-context") != nil || equalField(m, "qwen-code:permission-context", s.mode) != nil {
			return bad()
		}
		text, err := stringField(p, "text")
		if err != nil {
			return bad()
		}
		sum := sha256.Sum256([]byte(text))
		want := "ffacfef7c8bbd0dc29b8b47e7fca19c74d5addfaaefdc9523a95770a15fb5b9a"
		if s.mode == "auto" {
			want = "574be692c8ee9347aa1aebdc989aabc6fd0f307e749a0735c4631ec7fe2e1963"
		}
		if hex.EncodeToString(sum[:]) != want {
			return fmt.Errorf("Qwen permission context differs from the fixed native profile")
		}
		s.permission = true
		return nil
	}
	if o["message"] != nil {
		return bad()
	}
	p, err := object(o["systemPayload"])
	if err != nil {
		return err
	}
	switch kind {
	case "session_workflow_mode":
		if row != 1 || s.workflow || onlyKeys(p, "enabled") != nil || !boolField(p, "enabled", false) {
			return bad()
		}
		s.workflow = true
	case "attribution_snapshot":
		t := s.current()
		if t == nil || t.attributed || len(t.semantics) != 0 || s.activeRequest != "" || s.apiReady || onlyKeys(p, "snapshot") != nil {
			return bad()
		}
		snap, e := object(p["snapshot"])
		if e != nil || onlyKeys(snap, "type", "version", "surface", "fileStates", "promptCount", "promptCountAtLastCommit") != nil || equalField(snap, "type", "attribution-snapshot") != nil || !intField(snap, "version", 1) || equalField(snap, "surface", "cli") != nil || !sameJSON(snap["fileStates"], []byte("{}")) || !intField(snap, "promptCount", len(s.turns)) || !intField(snap, "promptCountAtLastCommit", 0) {
			return bad()
		}
		t.attributed = true
	case "ui_telemetry":
		if onlyKeys(p, "uiEvent") != nil {
			return bad()
		}
		event, e := object(p["uiEvent"])
		if e != nil {
			return e
		}
		if err = s.telemetry(event); err != nil {
			return err
		}
	default:
		return bad()
	}
	return nil
}
func (s *journalState) telemetry(e map[string]json.RawMessage) error {
	bad := func() error { return fmt.Errorf("unsupported, unmatched or failed Qwen native telemetry") }
	t := s.current()
	if t == nil || !t.attributed || !s.permission || t.text != "" {
		return bad()
	}
	name, err := stringField(e, "event.name")
	if err != nil {
		return err
	}
	switch name {
	case "request_lifecycle":
		if onlyKeys(e, "v", "kind", "executionId", "sessionId", "promptId", "model", "startedAt", "phase", "endedAt", "durationMs", "outcome", "event.name") != nil || !intField(e, "v", 1) || equalField(e, "kind", "request") != nil || equalField(e, "sessionId", s.id) != nil || equalField(e, "promptId", t.promptID) != nil || equalField(e, "model", s.model) != nil || !nonnegative(e, "startedAt") {
			return bad()
		}
		id, err := stringField(e, "executionId")
		if err != nil || !sessionfile.UUID(id) {
			return bad()
		}
		phase, err := stringField(e, "phase")
		if err != nil {
			return bad()
		}
		if phase == "started" {
			if len(t.calls) > 0 && !t.calls[0].returned || s.activeRequest != "" || s.apiReady || s.started[id] || e["endedAt"] != nil || e["durationMs"] != nil || e["outcome"] != nil {
				return bad()
			}
			s.started[id] = true
			s.activeRequest = id
			s.requestStart = bytes.Clone(e["startedAt"])
		} else if phase == "ended" {
			if s.activeRequest != id || !s.started[id] || s.ended[id] || !bytes.Equal(e["startedAt"], s.requestStart) || !nonnegative(e, "endedAt", "durationMs") || equalField(e, "outcome", "success") != nil {
				return bad()
			}
			var start, end, duration int64
			_ = json.Unmarshal(e["startedAt"], &start)
			_ = json.Unmarshal(e["endedAt"], &end)
			_ = json.Unmarshal(e["durationMs"], &duration)
			if end < start || end-start != duration {
				return bad()
			}
			s.ended[id] = true
		} else {
			return bad()
		}
	case "qwen-code.api_response":
		if onlyKeys(e, "event.name", "event.timestamp", "response_id", "execution_id", "model", "status_code", "duration_ms", "input_token_count", "output_token_count", "cached_content_token_count", "thoughts_token_count", "total_token_count", "prompt_id", "auth_type", "ttft_ms", "generation_ms", "first_visible_offset_ms", "response_text") != nil || !timestampField(e, "event.timestamp") || equalField(e, "execution_id", s.activeRequest) != nil || s.activeRequest == "" || !s.ended[s.activeRequest] || s.api[s.activeRequest] || s.apiReady || equalField(e, "model", s.model) != nil || !intField(e, "status_code", 200) || equalField(e, "prompt_id", t.promptID) != nil || equalField(e, "auth_type", "openai") != nil || !nonnegative(e, "duration_ms", "input_token_count", "output_token_count", "cached_content_token_count", "thoughts_token_count", "total_token_count", "ttft_ms", "generation_ms", "first_visible_offset_ms") {
			return bad()
		}
		var in, out, total, cached int64
		_ = json.Unmarshal(e["input_token_count"], &in)
		_ = json.Unmarshal(e["output_token_count"], &out)
		_ = json.Unmarshal(e["total_token_count"], &total)
		_ = json.Unmarshal(e["cached_content_token_count"], &cached)
		if in > total || out > total || in+out != total || cached > in {
			return bad()
		}
		response, err := stringField(e, "response_id")
		if err != nil || response == "" || s.responses[response] {
			return bad()
		}
		s.responses[response] = true
		s.responseID = response
		s.responseText = nil
		if raw, ok := e["response_text"]; ok {
			v, err := stringField(e, "response_text")
			if err != nil || v == "" || bytes.Equal(raw, []byte("null")) {
				return bad()
			}
			s.responseText = &v
		}
		s.api[s.activeRequest] = true
		s.activeRequest = ""
		s.apiReady = true
	case "qwen-code.tool_call":
		if s.file == nil || len(t.calls) != 1 || t.calls[0].telemetry || t.calls[0].returned || s.activeRequest != "" || s.apiReady || onlyKeys(e, "event.name", "event.timestamp", "call_id", "function_name", "function_args", "duration_ms", "started_at_ms", "status", "execution_status", "success", "decision", "prompt_id", "response_id", "tool_type", "content_length", "raw_content_length", "raw_estimated_tokens", "processed_estimated_tokens", "truncated", "mcp_server_name") != nil || !timestampField(e, "event.timestamp") || equalField(e, "call_id", t.calls[0].id) != nil || equalField(e, "function_name", reportName) != nil || !sameJSON(e["function_args"], t.calls[0].args) || equalField(e, "status", "success") != nil || equalField(e, "execution_status", "success") != nil || !boolField(e, "success", true) || !boolField(e, "truncated", false) || equalField(e, "decision", "auto_accept") != nil || equalField(e, "prompt_id", t.promptID) != nil || equalField(e, "response_id", s.responseID) != nil || equalField(e, "tool_type", "mcp") != nil || equalField(e, "mcp_server_name", "report") != nil || !nonnegative(e, "duration_ms", "started_at_ms", "content_length", "raw_content_length", "raw_estimated_tokens", "processed_estimated_tokens") {
			return bad()
		}
		t.calls[0].telemetry = true
	default:
		return bad()
	}
	return nil
}

func nativeUsage(o map[string]json.RawMessage) error {
	if raw, ok := o["contextWindowSize"]; ok {
		var n int64
		if json.Unmarshal(raw, &n) != nil || n <= 0 {
			return fmt.Errorf("invalid Qwen context-window metadata")
		}
	}
	if raw, ok := o["usageMetadata"]; ok {
		u, e := object(raw)
		if e != nil || onlyKeys(u, "promptTokenCount", "candidatesTokenCount", "thoughtsTokenCount", "totalTokenCount", "cachedContentTokenCount") != nil || !nonnegative(u, "promptTokenCount", "candidatesTokenCount", "thoughtsTokenCount", "totalTokenCount", "cachedContentTokenCount") {
			return fmt.Errorf("invalid Qwen durable usage metadata")
		}
		var in, out, total, cached int64
		json.Unmarshal(u["promptTokenCount"], &in)
		json.Unmarshal(u["candidatesTokenCount"], &out)
		json.Unmarshal(u["totalTokenCount"], &total)
		json.Unmarshal(u["cachedContentTokenCount"], &cached)
		if in > total || out > total || in+out != total || cached > in {
			return fmt.Errorf("contradictory Qwen durable usage")
		}
	}
	return nil
}
