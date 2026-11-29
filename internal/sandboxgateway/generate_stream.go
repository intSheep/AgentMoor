package sandboxgateway

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
)

type generateStream struct {
	tools, calls         map[string]bool
	secrets              []string
	textTail, responseID string
	textBytes, toolCalls int
	finished, usage      bool
	tokens               generateUsage
}

// GenerateContent uses unnamed data-only SSE, with STOP instead of [DONE].
// The successful terminal chunk is withheld until exact EOF, so a truncated or
// contradictory tail cannot become native completion.
func forwardGenerateSSE(w http.ResponseWriter, op *operation, body io.Reader, p Profile, request []byte, key, capability string) error {
	m, err := strictObject(request)
	if err != nil {
		return fmt.Errorf("missing validated GenerateContent request")
	}
	config, _ := object(m["generationConfig"])
	max, ok := integer(config["maxOutputTokens"])
	if !ok || max < 1 || max > int64(p.MaxOutputTokens) {
		return fmt.Errorf("missing bounded GenerateContent request")
	}
	p.MaxOutputTokens = int(max)
	s := generateStream{tools: map[string]bool{}, calls: map[string]bool{}, secrets: []string{key, capability}}
	if groups, ok := m["tools"].([]any); ok {
		for _, raw := range groups {
			group, _ := object(raw)
			if declarations, ok := group["functionDeclarations"].([]any); ok {
				for _, raw := range declarations {
					function, _ := object(raw)
					if name, ok := function["name"].(string); ok {
						s.tools[name] = true
					}
				}
			}
		}
	}
	if contents, ok := m["contents"].([]any); ok {
		for _, raw := range contents {
			content, _ := object(raw)
			if parts, ok := content["parts"].([]any); ok {
				for _, raw := range parts {
					part, _ := object(raw)
					if call, ok := object(part["functionCall"]); ok {
						if id, ok := call["id"].(string); ok {
							s.calls[id] = true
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
			return fmt.Errorf("upstream GenerateContent stream exceeded allowance")
		}
		frame.WriteString(line)
		if line == "\n" || line == "\r\n" {
			data, ok := chatSSEFrame(frame.Bytes())
			if !ok {
				return fmt.Errorf("invalid upstream GenerateContent frame")
			}
			if data != nil {
				value, parseErr := strictObject(data)
				if parseErr != nil || containsSecret(value, key, capability) || bytes.Contains(data, []byte(key)) || bytes.Contains(data, []byte(capability)) || !s.chunk(value, p) {
					return fmt.Errorf("unsupported upstream GenerateContent event")
				}
				vetted := []byte("data: " + string(data) + "\n\n")
				if s.finished {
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
			if err != io.EOF || frame.Len() != 0 || !s.finished {
				return fmt.Errorf("upstream GenerateContent stream incomplete")
			}
			if _, err := w.Write(terminal.Bytes()); err != nil {
				return err
			}
			return op.controller.Flush()
		}
	}
}

func (s *generateStream) chunk(m map[string]any, p Profile) bool {
	if s.finished || !keys(m, "candidates usageMetadata modelVersion responseId") || m["modelVersion"] != p.Model {
		return false
	}
	if id, exists := m["responseId"]; exists {
		if !messagesID(id) || s.responseID != "" && id != s.responseID {
			return false
		}
		s.responseID = id.(string)
	}
	candidates, ok := m["candidates"].([]any)
	if !ok || len(candidates) != 1 {
		return false
	}
	candidate, ok := object(candidates[0])
	if !ok || !keys(candidate, "index content finishReason safetyRatings") || !messagesIndex(candidate["index"], 0) {
		return false
	}
	if ratings, exists := candidate["safetyRatings"]; exists && !generateSafetyRatings(ratings) {
		return false
	}
	content, ok := object(candidate["content"])
	if !ok || !keys(content, "role parts") || content["role"] != "model" {
		return false
	}
	parts, ok := content["parts"].([]any)
	if !ok || len(parts) == 0 || len(parts) > 128 {
		return false
	}
	for _, raw := range parts {
		part, ok := object(raw)
		if !ok {
			return false
		}
		if value, exists := part["text"]; exists {
			if !keys(part, "text") || !text(value, true) || secretDelta(&s.textTail, value.(string), s.secrets...) {
				return false
			}
			s.textBytes += len(value.(string))
			continue
		}
		call, ok := object(part["functionCall"])
		if !ok || !keys(part, "functionCall") || !keys(call, "id name args") || !messagesID(call["id"]) || !validName(call["name"]) || !s.tools[call["name"].(string)] || s.calls[call["id"].(string)] || s.toolCalls >= 128 {
			return false
		}
		if _, ok := object(call["args"]); !ok {
			return false
		}
		s.calls[call["id"].(string)] = true
		s.toolCalls++
	}
	if value, exists := m["usageMetadata"]; exists {
		tokens, ok := generateTokens(value, p.MaxOutputTokens)
		if !ok || s.usage && (tokens.prompt != s.tokens.prompt || tokens.cached != s.tokens.cached || tokens.output < s.tokens.output || tokens.tool < s.tokens.tool) {
			return false
		}
		s.usage, s.tokens = true, tokens
	}
	if reason, exists := candidate["finishReason"]; exists {
		if reason != "STOP" || !s.usage || m["usageMetadata"] == nil || s.textBytes == 0 && s.toolCalls == 0 {
			return false
		}
		s.finished = true
	}
	return true
}
