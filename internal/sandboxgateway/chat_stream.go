package sandboxgateway

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

type chatStreamCall struct {
	id, name, tail string
	arguments      strings.Builder
	functionType   bool
}

type chatStream struct {
	id       string
	textTail string
	secrets  []string
	tools    map[string]bool
	finished bool
	usage    bool
	calls    []*chatStreamCall
}

// The terminal chunk and [DONE] are held through exact EOF. A truncated stream
// or trailing data cannot be reported to the native client as completed.
func forwardChatSSE(w http.ResponseWriter, op *operation, body io.Reader, p Profile, request []byte, key, capability string) error {
	modelRequest, err := strictObject(request)
	if err != nil {
		return fmt.Errorf("missing validated chat request")
	}
	tools := map[string]bool{}
	if definitions, ok := modelRequest["tools"].([]any); ok {
		for _, raw := range definitions {
			tool, _ := object(raw)
			function, _ := object(tool["function"])
			if name, ok := function["name"].(string); ok {
				tools[name] = true
			}
		}
	}
	reader := bufio.NewReader(io.LimitReader(body, p.PerRequestOutputBytes+1))
	var frame, terminal bytes.Buffer
	var total int64
	stream := chatStream{secrets: []string{key, capability}, tools: tools}
	done := false
	for {
		line, err := reader.ReadString('\n')
		total += int64(len(line))
		if total > p.PerRequestOutputBytes {
			return fmt.Errorf("upstream stream exceeded allowance")
		}
		frame.WriteString(line)
		if line == "\n" || line == "\r\n" {
			data, valid := chatSSEFrame(frame.Bytes())
			if !valid {
				return fmt.Errorf("invalid upstream chat event")
			}
			if data != nil {
				if done {
					return fmt.Errorf("data after completed chat response")
				}
				if bytes.Equal(data, []byte("[DONE]")) {
					if !stream.finished {
						return fmt.Errorf("chat stream ended without a successful finish")
					}
					done = true
				} else {
					value, parseErr := strictObject(data)
					if parseErr != nil || containsSecret(value, key, capability) || bytes.Contains(data, []byte(key)) || bytes.Contains(data, []byte(capability)) || containsError(value) || !stream.chunk(value, p.Model) {
						return fmt.Errorf("unsupported upstream chat event")
					}
					vetted := []byte("data: " + string(data) + "\n\n")
					if stream.finished {
						terminal.Write(vetted)
					} else {
						if _, writeErr := w.Write(vetted); writeErr != nil {
							return writeErr
						}
						if flushErr := op.controller.Flush(); flushErr != nil {
							return flushErr
						}
					}
				}
			}
			frame.Reset()
		}
		if err != nil {
			if err != io.EOF {
				return fmt.Errorf("upstream chat stream interrupted")
			}
			if frame.Len() != 0 || !stream.finished || !done {
				return fmt.Errorf("upstream chat stream incomplete")
			}
			terminal.WriteString("data: [DONE]\n\n")
			if _, err = w.Write(terminal.Bytes()); err != nil {
				return err
			}
			return op.controller.Flush()
		}
	}
}

func chatSSEFrame(raw []byte) ([]byte, bool) {
	if !utf8.Valid(raw) {
		return nil, false
	}
	var data []byte
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data: ") || data != nil {
			return nil, false
		}
		data = []byte(strings.TrimPrefix(line, "data: "))
	}
	return data, true
}

func (s *chatStream) chunk(m map[string]any, model string) bool {
	if !keys(m, "id object created model choices usage system_fingerprint service_tier") || m["object"] != "chat.completion.chunk" || m["model"] != model ||
		!text(m["id"], false) {
		return false
	}
	id := m["id"].(string)
	if len(id) > 256 || s.id != "" && s.id != id {
		return false
	}
	s.id = id
	if fingerprint, ok := m["system_fingerprint"]; ok && fingerprint != nil && !text(fingerprint, true) {
		return false
	}
	if created, ok := integer(m["created"]); !ok || created < 0 {
		return false
	}
	if value, ok := m["service_tier"]; ok && value != "default" {
		return false
	}
	if value, ok := m["usage"]; ok && value != nil {
		usage, valid := object(value)
		if !valid || s.usage || !chatUsage(usage) {
			return false
		}
		s.usage = true
	}
	choices, ok := m["choices"].([]any)
	if !ok || len(choices) > 1 {
		return false
	}
	if len(choices) == 0 {
		return s.finished && m["usage"] != nil
	}
	if s.finished {
		return false
	}
	choice, ok := object(choices[0])
	if !ok || !keys(choice, "index delta finish_reason logprobs") || choice["logprobs"] != nil {
		return false
	}
	if index, valid := integer(choice["index"]); !valid || index != 0 {
		return false
	}
	delta, ok := object(choice["delta"])
	if !ok || !keys(delta, "role content tool_calls") {
		return false
	}
	if role, ok := delta["role"]; ok && role != "assistant" {
		return false
	}
	if content, ok := delta["content"]; ok && content != nil && !text(content, true) {
		return false
	} else if content != nil {
		if secretDelta(&s.textTail, content.(string), s.secrets...) {
			return false
		}
	}
	if raw, ok := delta["tool_calls"]; ok {
		calls, valid := raw.([]any)
		if !valid || len(calls) == 0 || len(calls) > 128 {
			return false
		}
		for _, raw := range calls {
			call, valid := object(raw)
			if !valid || !s.call(call) {
				return false
			}
		}
	}
	if reason := choice["finish_reason"]; reason != nil {
		switch reason {
		case "stop":
			if len(s.calls) != 0 {
				return false
			}
		case "tool_calls":
			if len(s.calls) == 0 {
				return false
			}
			ids := map[string]bool{}
			for _, call := range s.calls {
				if call.id == "" || ids[call.id] || !call.functionType || !validName(call.name) || !s.tools[call.name] {
					return false
				}
				if _, err := strictObject([]byte(call.arguments.String())); err != nil {
					return false
				}
				ids[call.id] = true
			}
		default:
			return false
		}
		s.finished = true
	}
	return true
}

func (s *chatStream) call(m map[string]any) bool {
	if !keys(m, "index id type function") {
		return false
	}
	index, ok := integer(m["index"])
	if !ok || index < 0 || index > int64(len(s.calls)) || index >= 128 {
		return false
	}
	if index == int64(len(s.calls)) {
		s.calls = append(s.calls, &chatStreamCall{})
	}
	call := s.calls[index]
	if value, ok := m["id"]; ok {
		if !text(value, false) || len(value.(string)) > 256 || call.id != "" && call.id != value {
			return false
		}
		call.id = value.(string)
	}
	if value, ok := m["type"]; ok {
		if value != "function" {
			return false
		}
		call.functionType = true
	}
	function, ok := object(m["function"])
	if !ok || !keys(function, "name arguments") || len(function) == 0 {
		return false
	}
	if value, ok := function["name"]; ok {
		if !text(value, true) || len(call.name)+len(value.(string)) > 128 {
			return false
		}
		call.name += value.(string)
		if containsSecret(call.name, s.secrets...) {
			return false
		}
	}
	if value, ok := function["arguments"]; ok {
		if !text(value, true) {
			return false
		}
		if secretDelta(&call.tail, value.(string), s.secrets...) {
			return false
		}
		call.arguments.WriteString(value.(string))
	}
	return true
}

// Retain only the suffix needed to recognize a secret split across successive
// text/argument deltas; scanning a growing transcript per byte would be unbounded
// work relative to the already bounded response size.
func secretDelta(tail *string, next string, secrets ...string) bool {
	joined := *tail + next
	if containsSecret(joined, secrets...) {
		return true
	}
	keep := 0
	for _, secret := range secrets {
		keep = max(keep, len(secret)-1)
	}
	if len(joined) > keep {
		joined = joined[len(joined)-keep:]
	}
	*tail = joined
	return false
}

func chatUsage(m map[string]any) bool {
	if !keys(m, "prompt_tokens completion_tokens total_tokens prompt_tokens_details completion_tokens_details") {
		return false
	}
	for name, value := range m {
		if name == "prompt_tokens_details" || name == "completion_tokens_details" {
			if value == nil {
				continue
			}
			details, ok := object(value)
			if !ok || !keys(details, "cached_tokens audio_tokens reasoning_tokens accepted_prediction_tokens rejected_prediction_tokens") {
				return false
			}
			for _, value := range details {
				if n, valid := integer(value); !valid || n < 0 {
					return false
				}
			}
		} else if n, valid := integer(value); !valid || n < 0 {
			return false
		}
	}
	return true
}
