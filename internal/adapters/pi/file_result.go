package pi

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"unicode/utf8"
)

type fileCall struct {
	name                     string
	arguments                []byte
	started, ended, recorded bool
}

// File success requires the native renderer lifecycle and its authoritative
// tool result, then a successful final answer and the session-level idle event.
func fileResult(raw []byte, id, workspace string) (string, error) {
	invalid := func() (string, error) { return "", fmt.Errorf("Pi returned an incomplete or unsupported file turn") }
	if len(raw) == 0 || len(raw) > 2<<20 || raw[len(raw)-1] != '\n' || !utf8.Valid(raw) {
		return invalid()
	}
	var header, started, active, ended, settled, rendered, successful bool
	var answer string
	calls := map[string]*fileCall{}
	complete := func() bool {
		for _, call := range calls {
			if !call.started || !call.ended || !call.recorded {
				return false
			}
		}
		return true
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 2<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		event, err := eventObject(scanner.Bytes())
		kind, ok := eventString(event, "type")
		if err != nil || !ok || settled || (!header && kind != "session") {
			return invalid()
		}
		switch kind {
		case "session":
			var version int
			gotID, idOK := eventString(event, "id")
			cwd, cwdOK := eventString(event, "cwd")
			if header || json.Unmarshal(event["version"], &version) != nil || version != 3 || !idOK || gotID != id || !cwdOK || cwd != workspace {
				return invalid()
			}
			header = true
		case "agent_start":
			if started {
				return invalid()
			}
			started, active = true, true
		case "tool_execution_start", "tool_execution_update", "tool_execution_end":
			callID, idOK := eventString(event, "toolCallId")
			name, nameOK := eventString(event, "toolName")
			call := calls[callID]
			if !active || !idOK || !nameOK || call == nil || call.name != name || call.ended {
				return invalid()
			}
			if kind == "tool_execution_start" {
				arguments, err := canonicalArguments(event["args"])
				if call.started || err != nil || !bytes.Equal(arguments, call.arguments) {
					return invalid()
				}
				call.started = true
			} else if !call.started {
				return invalid()
			} else if kind == "tool_execution_update" {
				arguments, err := canonicalArguments(event["args"])
				if err != nil || !bytes.Equal(arguments, call.arguments) {
					return invalid()
				}
			} else if kind == "tool_execution_end" {
				var failed bool
				var duration float64
				result, err := eventObject(event["result"])
				if !exactFalse(event["isError"], &failed) || bytes.Equal(bytes.TrimSpace(event["durationMs"]), []byte("null")) || json.Unmarshal(event["durationMs"], &duration) != nil || duration < 0 || err != nil {
					return invalid()
				}
				if value, exists := result["isError"]; exists && !exactFalse(value, &failed) {
					return invalid()
				}
				if name == "mcp__report__render" && !renderDetails(result["details"]) {
					return invalid()
				}
				call.ended = true
				rendered = rendered || name == "mcp__report__render"
			}
		case "message_end":
			message, err := eventObject(event["message"])
			role, roleOK := eventString(message, "role")
			if err != nil || !roleOK {
				return invalid()
			}
			if role == "system" || role == "user" {
				continue
			}
			if !active {
				return invalid()
			}
			if role == "toolResult" {
				callID, idOK := eventString(message, "toolCallId")
				name, nameOK := eventString(message, "toolName")
				call := calls[callID]
				var failed bool
				if !idOK || !nameOK || call == nil || call.name != name || !call.ended || call.recorded || !exactFalse(message["isError"], &failed) {
					return invalid()
				}
				if name == "mcp__report__render" && !renderDetails(message["details"]) {
					return invalid()
				}
				call.recorded = true
				continue
			}
			if role != "assistant" || !complete() {
				return invalid()
			}
			stop, ok := eventString(message, "stopReason")
			if !ok || (stop != "stop" && stop != "toolUse") {
				return invalid()
			}
			var content []json.RawMessage
			if json.Unmarshal(message["content"], &content) != nil || content == nil {
				return invalid()
			}
			var text bytes.Buffer
			newCalls := 0
			for _, rawBlock := range content {
				block, err := eventObject(rawBlock)
				kind, ok := eventString(block, "type")
				if err != nil || !ok {
					return invalid()
				}
				switch kind {
				case "text":
					part, ok := eventString(block, "text")
					if !ok {
						return invalid()
					}
					text.WriteString(part)
				case "toolCall":
					callID, idOK := eventString(block, "id")
					name, nameOK := eventString(block, "name")
					arguments, argsErr := canonicalArguments(block["arguments"])
					if stop != "toolUse" || !idOK || callID == "" || len(callID) > 256 || !nameOK || (name != "read" && name != "mcp__report__render") || calls[callID] != nil || argsErr != nil {
						return invalid()
					}
					calls[callID] = &fileCall{name: name, arguments: arguments}
					newCalls++
				default:
					return invalid()
				}
			}
			if stop == "toolUse" && newCalls == 0 {
				return invalid()
			}
			answer = text.String()
			successful = stop == "stop" && len(bytes.TrimSpace(text.Bytes())) > 0
		case "agent_end":
			var retry bool
			if !active || !successful || !rendered || !complete() || !exactFalse(event["willRetry"], &retry) {
				return invalid()
			}
			active, ended = false, true
		case "agent_settled":
			var aborted bool
			if active || !ended || !exactFalse(event["aborted"], &aborted) {
				return invalid()
			}
			settled = true
		case "turn_start", "turn_end", "message_start", "message_update":
			if !active {
				return invalid()
			}
		default:
			return invalid()
		}
	}
	if scanner.Err() != nil || !settled {
		return invalid()
	}
	return answer, nil
}

func exactFalse(raw json.RawMessage, dst *bool) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("false")) && json.Unmarshal(raw, dst) == nil
}

func canonicalArguments(raw json.RawMessage) ([]byte, error) {
	if _, err := eventObject(raw); err != nil {
		return nil, err
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func renderDetails(raw json.RawMessage) bool {
	details, err := eventObject(raw)
	server, serverOK := eventString(details, "server")
	tool, toolOK := eventString(details, "tool")
	return err == nil && serverOK && toolOK && server == "report" && tool == "render"
}

func eventString(event map[string]json.RawMessage, key string) (string, bool) {
	var value string
	err := json.Unmarshal(event[key], &value)
	return value, err == nil && !bytes.Equal(bytes.TrimSpace(event[key]), []byte("null"))
}

// Routing fields in native JSON must have their original case and no duplicate
// spellings. Check every nested object before decoding its individual fields.
func eventObject(raw []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	var walk func(int) error
	walk = func(depth int) error {
		if depth > 32 {
			return fmt.Errorf("Pi event exceeds JSON depth bound")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, compound := token.(json.Delim)
		if !compound {
			return nil
		}
		seen := map[string]bool{}
		for decoder.More() {
			if delim == '{' {
				token, err := decoder.Token()
				key, ok := token.(string)
				if err != nil || !ok || seen[key] {
					return fmt.Errorf("duplicate Pi event key")
				}
				seen[key] = true
			}
			if err := walk(depth + 1); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	}
	if err := walk(0); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing Pi event data")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, fmt.Errorf("Pi event must be an object")
	}
	return object, nil
}
