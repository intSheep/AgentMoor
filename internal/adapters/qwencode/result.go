package qwencode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
)

type resultTrace struct {
	session, text string
	semantics     []semantic
}

func jsonNull(raw []byte) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }
func stringList(raw []byte) ([]string, error) {
	var values []string
	if json.Unmarshal(raw, &values) != nil || jsonNull(raw) {
		return nil, fmt.Errorf("expected Qwen string array")
	}
	return values, nil
}
func stdoutUsage(raw []byte) error {
	o, err := object(raw)
	if err != nil || onlyKeys(o, "input_tokens", "output_tokens", "cache_read_input_tokens", "total_tokens") != nil || !nonnegative(o, "input_tokens", "output_tokens") {
		return fmt.Errorf("invalid Qwen stdout usage")
	}
	if o["cache_read_input_tokens"] != nil && !nonnegative(o, "cache_read_input_tokens") {
		return fmt.Errorf("invalid Qwen cache usage")
	}
	if o["total_tokens"] != nil {
		if !nonnegative(o, "total_tokens") {
			return fmt.Errorf("invalid Qwen total usage")
		}
		var in, out, total int64
		_ = json.Unmarshal(o["input_tokens"], &in)
		_ = json.Unmarshal(o["output_tokens"], &out)
		_ = json.Unmarshal(o["total_tokens"], &total)
		if in > total || out > total || in+out != total {
			return fmt.Errorf("contradictory Qwen usage")
		}
	}
	return nil
}

func parseResult(raw []byte, id, cwd, model string, file *fileTurn) (resultTrace, error) {
	fail := func(reason string) (resultTrace, error) { return resultTrace{}, fmt.Errorf("%s", reason) }
	if len(raw) == 0 || len(raw) > 2<<20 || raw[len(raw)-1] != '\n' {
		return fail("incomplete or oversized Qwen stdout")
	}
	trace := resultTrace{session: id}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	seen := map[string]bool{}
	init, done := false, false
	pending := ""
	calls, assistants := 0, 0
	for scanner.Scan() {
		if done {
			return fail("Qwen printed events after its terminal result")
		}
		line := scanner.Bytes()
		if uniqueJSON(line) != nil {
			return fail("invalid or duplicate Qwen stdout JSON")
		}
		o, err := object(line)
		if err != nil {
			return trace, err
		}
		uuid, err := stringField(o, "uuid")
		if err != nil || !sessionfile.UUID(uuid) || seen[uuid] || equalField(o, "session_id", id) != nil {
			return fail("Qwen stdout identity missing, duplicated or foreign")
		}
		seen[uuid] = true
		kind, err := stringField(o, "type")
		if err != nil {
			return trace, err
		}
		if !init && kind != "system" {
			return fail("Qwen stdout did not initialize first")
		}
		switch kind {
		case "system":
			if init || uuid != id || onlyKeys(o, "type", "subtype", "uuid", "session_id", "cwd", "tools", "mcp_servers", "model", "permission_mode", "slash_commands", "qwen_code_version", "agents") != nil || equalField(o, "subtype", "init") != nil || equalField(o, "cwd", cwd) != nil || equalField(o, "model", model) != nil || equalField(o, "permission_mode", nativeMode(file)) != nil || equalField(o, "qwen_code_version", "0.29.0") != nil {
				return fail("Qwen initialized an unexpected runtime or model profile")
			}
			tools, e := stringList(o["tools"])
			if e != nil || file == nil && len(tools) != 0 || file != nil && (len(tools) != 1 || tools[0] != reportName) {
				return fail("Qwen advertised tools outside the exact approved catalogue")
			}
			servers, e := array(o["mcp_servers"])
			if e != nil || file == nil && len(servers) != 0 || file != nil && len(servers) != 1 {
				return fail("Qwen advertised another MCP server")
			}
			if file != nil {
				server, e := object(servers[0])
				if e != nil || onlyKeys(server, "name", "status") != nil || equalField(server, "name", "report") != nil || equalField(server, "status", "connected") != nil {
					return fail("Qwen report server did not connect")
				}
			}
			slash, e := stringList(o["slash_commands"])
			if e != nil {
				return trace, e
			}
			allowed := map[string]bool{}
			for _, name := range strings.Fields("advisor auth bug clear compress compress-fast config context curator diff docs doctor effort export extensions goal hooks import-config init insight language model output-style pr stats status summary tasks update workflows") {
				allowed[name] = true
			}
			pin := ""
			if file != nil && len(file.skills) == 1 {
				pin = pluginName + ":" + file.skills[0].Name
				allowed[pin] = true
			}
			commands := map[string]bool{}
			for _, name := range slash {
				if !allowed[name] || commands[name] {
					return fail("Qwen loaded an unassigned or duplicate slash command")
				}
				commands[name] = true
			}
			if pin != "" && !commands[pin] {
				return fail("Qwen did not load its original assigned native Skill")
			}
			if !sameJSON(o["agents"], []byte(`["general-purpose","Explore","statusline-setup","review-agent","claude-code","codex"]`)) {
				return fail("Qwen loaded another agent catalogue")
			}
			init = true
		case "stream_event":
			if onlyKeys(o, "type", "uuid", "session_id", "parent_tool_use_id", "event") != nil || !jsonNull(o["parent_tool_use_id"]) {
				return fail("Qwen started an unapproved child stream")
			}
			e, err := object(o["event"])
			if err != nil || onlyKeys(e, "type", "goal_state") != nil || equalField(e, "type", "goal_state") != nil || !sameJSON(e["goal_state"], []byte(`{"v":2,"goal":null,"activity":"idle"}`)) {
				return fail("Qwen emitted unsupported control state")
			}
		case "assistant":
			if pending != "" || trace.text != "" || onlyKeys(o, "type", "uuid", "session_id", "parent_tool_use_id", "message") != nil || !jsonNull(o["parent_tool_use_id"]) {
				return fail("Qwen assistant abandoned a tool or created a child turn")
			}
			m, e := object(o["message"])
			if e != nil || onlyKeys(m, "id", "type", "role", "model", "content", "stop_reason", "usage") != nil || equalField(m, "id", uuid) != nil || equalField(m, "type", "message") != nil || equalField(m, "role", "assistant") != nil || equalField(m, "model", model) != nil || stdoutUsage(m["usage"]) != nil {
				return fail("invalid Qwen assistant message or usage")
			}
			parts, e := array(m["content"])
			if e != nil || len(parts) != 1 {
				return fail("Qwen emitted mixed assistant content")
			}
			p, e := object(parts[0])
			if e != nil {
				return trace, e
			}
			typ, e := stringField(p, "type")
			if e != nil {
				return trace, e
			}
			assistants++
			if typ == "tool_use" {
				if file == nil || calls != 0 || onlyKeys(p, "type", "id", "name", "input") != nil || equalField(p, "name", reportName) != nil || equalField(m, "stop_reason", "tool_use") != nil {
					return fail("Qwen called an unapproved or duplicate report tool")
				}
				cid, e := stringField(p, "id")
				if e != nil || cid == "" {
					return fail("Qwen tool call lacks its identity")
				}
				if _, e = object(p["input"]); e != nil {
					return trace, e
				}
				pending = cid
				calls++
				trace.semantics = append(trace.semantics, semantic{kind: "call", id: cid, args: bytes.Clone(p["input"])})
			} else if typ == "text" {
				if onlyKeys(p, "type", "text") != nil || !jsonNull(m["stop_reason"]) || file != nil && calls != 1 {
					return fail("Qwen final text omitted the approved report call")
				}
				text, e := stringField(p, "text")
				if e != nil || strings.TrimSpace(text) == "" {
					return fail("Qwen final assistant is empty")
				}
				trace.text = text
				trace.semantics = append(trace.semantics, semantic{kind: "text", text: text})
			} else {
				return fail("unsupported Qwen assistant content")
			}
		case "user":
			if file == nil || pending == "" || trace.text != "" || onlyKeys(o, "type", "uuid", "session_id", "parent_tool_use_id", "message") != nil || !jsonNull(o["parent_tool_use_id"]) {
				return fail("Qwen emitted an unmatched tool result")
			}
			m, e := object(o["message"])
			if e != nil || onlyKeys(m, "role", "content") != nil || equalField(m, "role", "user") != nil {
				return fail("Qwen tool result has another role")
			}
			parts, e := array(m["content"])
			if e != nil || len(parts) != 1 {
				return fail("Qwen mixed tool results")
			}
			p, e := object(parts[0])
			if e != nil || onlyKeys(p, "type", "tool_use_id", "is_error", "content") != nil || equalField(p, "type", "tool_result") != nil || equalField(p, "tool_use_id", pending) != nil || !boolField(p, "is_error", false) {
				return fail("Qwen tool failed even if the terminal event succeeds")
			}
			text, e := stringField(p, "content")
			if e != nil || text == "" {
				return fail("Qwen tool result has no content")
			}
			trace.semantics = append(trace.semantics, semantic{kind: "result", id: pending, text: text})
			pending = ""
		case "result":
			if pending != "" || strings.TrimSpace(trace.text) == "" || onlyKeys(o, "type", "subtype", "uuid", "session_id", "is_error", "duration_ms", "duration_api_ms", "num_turns", "result", "usage", "permission_denials") != nil || equalField(o, "subtype", "success") != nil || !boolField(o, "is_error", false) || !nonnegative(o, "duration_ms", "duration_api_ms") || !intField(o, "num_turns", assistants) || equalField(o, "result", trace.text) != nil || stdoutUsage(o["usage"]) != nil || !sameJSON(o["permission_denials"], []byte("[]")) {
				return fail("Qwen did not complete one successful current turn")
			}
			done = true
		default:
			return fail("unsupported Qwen stdout event " + kind)
		}
	}
	if scanner.Err() != nil || !init || !done {
		return fail("Qwen stdout omitted a complete terminal result")
	}
	return trace, nil
}
