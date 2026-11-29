package sandboxgateway

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type messagesBlock struct {
	kind, tail string
	arguments  strings.Builder
}

type messagesStream struct {
	started, delta, stopped bool
	blocks, calls, text     int
	tokens                  map[string]int64
	active                  *messagesBlock
	tools, ids              map[string]bool
	secrets                 []string
	textTail                string
}

// message_delta and message_stop are held until exact EOF. A malformed tail,
// interrupted stream or unsuccessful stop reason cannot become native success.
func forwardMessagesSSE(w http.ResponseWriter, op *operation, body io.Reader, p Profile, request []byte, key, capability string) error {
	m, err := strictObject(request)
	if err != nil {
		return fmt.Errorf("missing validated Messages request")
	}
	max, ok := integer(m["max_tokens"])
	if !ok || max < 1 || max > int64(p.MaxOutputTokens) {
		return fmt.Errorf("missing bounded Messages request")
	}
	p.MaxOutputTokens = int(max)
	s := messagesStream{tools: map[string]bool{}, ids: map[string]bool{}, secrets: []string{key, capability}}
	if tools, ok := m["tools"].([]any); ok {
		for _, raw := range tools {
			tool, _ := object(raw)
			if name, ok := tool["name"].(string); ok {
				s.tools[name] = true
			}
		}
	}
	if messages, ok := m["messages"].([]any); ok {
		for _, raw := range messages {
			message, _ := object(raw)
			if blocks, ok := message["content"].([]any); ok {
				for _, raw := range blocks {
					block, _ := object(raw)
					if block["type"] == "tool_use" {
						if id, ok := block["id"].(string); ok {
							s.ids[id] = true
						}
					}
				}
			}
		}
	}
	reader := bufio.NewReader(io.LimitReader(body, p.PerRequestOutputBytes+1))
	var frame, terminal bytes.Buffer
	var total int64
	for {
		line, err := reader.ReadString('\n')
		total += int64(len(line))
		if total > p.PerRequestOutputBytes {
			return fmt.Errorf("upstream Messages stream exceeded allowance")
		}
		frame.WriteString(line)
		if line == "\n" || line == "\r\n" {
			event, data, ok := sseFrame(frame.Bytes())
			if !ok {
				return fmt.Errorf("invalid upstream Messages event")
			}
			if len(data) != 0 {
				value, parseErr := strictObject(data)
				if parseErr != nil || value["type"] != event || containsSecret(value, key, capability) || bytes.Contains(data, []byte(key)) || bytes.Contains(data, []byte(capability)) || !s.event(event, value, p) {
					return fmt.Errorf("unsupported upstream Messages event")
				}
				vetted := []byte("event: " + event + "\ndata: " + string(data) + "\n\n")
				if s.delta {
					terminal.Write(vetted)
				} else {
					if _, err := w.Write(vetted); err != nil {
						return err
					}
					if err := op.controller.Flush(); err != nil {
						return err
					}
				}
			}
			frame.Reset()
		}
		if err != nil {
			if err != io.EOF || frame.Len() != 0 || !s.stopped {
				return fmt.Errorf("upstream Messages stream incomplete")
			}
			if _, err := w.Write(terminal.Bytes()); err != nil {
				return err
			}
			return op.controller.Flush()
		}
	}
}

func (s *messagesStream) event(event string, m map[string]any, p Profile) bool {
	if s.stopped {
		return false
	}
	if event == "ping" {
		return keys(m, "type") && m["type"] == "ping"
	}
	if event == "message_start" {
		message, ok := object(m["message"])
		if s.started || !keys(m, "type message") || !ok || !keys(message, "id type role model content stop_reason stop_sequence usage") ||
			!messagesID(message["id"]) || message["type"] != "message" || message["role"] != "assistant" || message["model"] != p.Model || message["stop_reason"] != nil || message["stop_sequence"] != nil {
			return false
		}
		content, ok := message["content"].([]any)
		if !ok || len(content) != 0 || !s.usage(message["usage"], p.MaxOutputTokens, true) {
			return false
		}
		s.started = true
		return true
	}
	if !s.started {
		return false
	}
	switch event {
	case "content_block_start":
		if s.delta || s.active != nil || s.blocks >= 128 || !keys(m, "type index content_block") || !messagesIndex(m["index"], s.blocks) {
			return false
		}
		block, ok := object(m["content_block"])
		if !ok {
			return false
		}
		switch block["type"] {
		case "text":
			if !keys(block, "type text") || block["text"] != "" {
				return false
			}
		case "tool_use":
			if !keys(block, "type id name input") || !messagesID(block["id"]) || !validName(block["name"]) || !s.tools[block["name"].(string)] || s.ids[block["id"].(string)] {
				return false
			}
			input, ok := object(block["input"])
			if !ok || len(input) != 0 {
				return false
			}
			s.ids[block["id"].(string)] = true
			s.calls++
		default:
			return false
		}
		s.active = &messagesBlock{kind: block["type"].(string)}
		return true
	case "content_block_delta":
		if s.delta || s.active == nil || !keys(m, "type index delta") || !messagesIndex(m["index"], s.blocks) {
			return false
		}
		delta, ok := object(m["delta"])
		if !ok {
			return false
		}
		var next string
		if s.active.kind == "text" {
			if !keys(delta, "type text") || delta["type"] != "text_delta" || !text(delta["text"], true) {
				return false
			}
			next = delta["text"].(string)
			s.text += len(next)
			return !secretDelta(&s.textTail, next, s.secrets...)
		} else {
			if !keys(delta, "type partial_json") || delta["type"] != "input_json_delta" || !text(delta["partial_json"], true) {
				return false
			}
			next = delta["partial_json"].(string)
			s.active.arguments.WriteString(next)
		}
		return !secretDelta(&s.active.tail, next, s.secrets...)
	case "content_block_stop":
		if s.delta || s.active == nil || !keys(m, "type index") || !messagesIndex(m["index"], s.blocks) {
			return false
		}
		if s.active.kind == "tool_use" {
			if input, err := strictObject([]byte(s.active.arguments.String())); err != nil || containsSecret(input, s.secrets...) {
				return false
			}
		}
		s.blocks++
		s.active = nil
		return true
	case "message_delta":
		if s.delta || s.active != nil || s.blocks == 0 || !keys(m, "type delta usage") {
			return false
		}
		delta, ok := object(m["delta"])
		if !ok || !keys(delta, "stop_reason stop_sequence") || delta["stop_sequence"] != nil || !s.usage(m["usage"], p.MaxOutputTokens, false) {
			return false
		}
		if delta["stop_reason"] != "tool_use" && delta["stop_reason"] != "end_turn" || delta["stop_reason"] == "tool_use" && s.calls == 0 || delta["stop_reason"] == "end_turn" && (s.calls != 0 || s.text == 0) {
			return false
		}
		s.delta = true
		return true
	case "message_stop":
		if !s.delta || !keys(m, "type") {
			return false
		}
		s.stopped = true
		return true
	default:
		return false
	}
}

// Input/cache counts describe the provider's accounting, not permission to use
// a cache or server-side tool. Anthropic reports cached tokens separately from
// input_tokens, so no cache<=input relationship is imposed here.
func (s *messagesStream) usage(value any, maxOutput int, start bool) bool {
	m, ok := object(value)
	if !ok || !keys(m, "input_tokens output_tokens cache_creation_input_tokens cache_read_input_tokens server_tool_use") ||
		!messagesToken(m["output_tokens"], int64(maxOutput)) || start && !messagesToken(m["input_tokens"], 1<<53) {
		return false
	}
	if value, exists := m["server_tool_use"]; exists {
		server, ok := object(value)
		if !ok || !keys(server, "web_search_requests") {
			return false
		}
		for _, count := range server {
			if !messagesToken(count, 0) {
				return false
			}
		}
	}
	next := map[string]int64{}
	for _, field := range []string{"input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens"} {
		if value, exists := m[field]; exists {
			if !messagesToken(value, 1<<53) {
				return false
			}
			count, _ := integer(value)
			if count < s.tokens[field] {
				return false
			}
			next[field] = count
		}
	}
	if s.tokens == nil {
		s.tokens = map[string]int64{}
	}
	for field, count := range next {
		s.tokens[field] = count
	}
	return true
}

func messagesIndex(value any, expected int) bool {
	n, ok := integer(value)
	return ok && n == int64(expected)
}

func messagesToken(value any, max int64) bool {
	n, ok := integer(value)
	return ok && n >= 0 && n <= max
}
