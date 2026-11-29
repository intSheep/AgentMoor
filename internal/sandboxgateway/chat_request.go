package sandboxgateway

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
)

// A zero mantissa is exact even when a nonzero float would underflow to zero.
// Restrict these optional native fields without admitting provider tuning.
var chatZeroLiteral = regexp.MustCompile(`^-?0(?:\.0+)?(?:[eE][+-]?[0-9]+)?$`)

// validateChatRequest admits self-contained text and caller-owned functions,
// not provider resources, remote tools, images or guest-selected routing.
func validateChatRequest(raw []byte, p Profile, cacheKey string) ([]byte, error) {
	m, err := strictObject(raw)
	if err != nil {
		return nil, err
	}
	invalid := func() ([]byte, error) { return nil, fmt.Errorf("unsupported stateless chat model request") }
	if !keys(m, "model messages stream stream_options store max_tokens max_completion_tokens tools tool_choice parallel_tool_calls temperature top_p frequency_penalty presence_penalty n prompt_cache_key response_format") ||
		m["model"] != p.Model || !optionalBool(m, "parallel_tool_calls") {
		return invalid()
	}
	if value, ok := m["store"]; ok && value != false {
		return invalid()
	}
	m["store"] = false
	if value, ok := m["stream"]; ok && value != true {
		return invalid()
	}
	m["stream"] = true
	if value, ok := m["stream_options"]; ok {
		options, valid := object(value)
		if !valid || !keys(options, "include_usage") || !optionalBool(options, "include_usage") {
			return invalid()
		}
	}
	m["stream_options"] = map[string]any{"include_usage": true}
	_, legacyTokens := m["max_tokens"]
	_, completionTokens := m["max_completion_tokens"]
	if legacyTokens && completionTokens {
		return invalid()
	}
	tokenField := "max_completion_tokens"
	if legacyTokens {
		tokenField = "max_tokens"
	}
	max := int64(p.MaxOutputTokens)
	if value, ok := m[tokenField]; ok {
		n, valid := integer(value)
		if !valid || n < 1 || n > max {
			return invalid()
		}
		max = n
	}
	m[tokenField] = max
	if value, ok := m["n"]; ok {
		if n, valid := integer(value); !valid || n != 1 {
			return invalid()
		}
	}
	for field, max := range map[string]float64{"temperature": 2, "top_p": 1} {
		if value, ok := m[field]; ok && !chatNumber(value, 0, max) {
			return invalid()
		}
	}
	for _, field := range []string{"frequency_penalty", "presence_penalty"} {
		if value, exists := m[field]; exists {
			n, number := value.(json.Number)
			if !number || !chatZeroLiteral.MatchString(n.String()) {
				return invalid()
			}
		}
	}
	if value, ok := m["response_format"]; ok {
		format, valid := object(value)
		if !valid || !keys(format, "type") || format["type"] != "text" {
			return invalid()
		}
	}
	tools := map[string]bool{}
	if value, ok := m["tools"]; ok {
		definitions, valid := value.([]any)
		if !valid || len(definitions) > 128 {
			return invalid()
		}
		for _, raw := range definitions {
			tool, valid := object(raw)
			if !valid || !keys(tool, "type function") || tool["type"] != "function" {
				return invalid()
			}
			function, valid := object(tool["function"])
			if !valid || !keys(function, "name description parameters strict") || !validName(function["name"]) ||
				!optionalText(function, "description") || !optionalBool(function, "strict") {
				return invalid()
			}
			parameters, valid := object(function["parameters"])
			name := function["name"].(string)
			if !valid || !localSchema(parameters) || tools[name] {
				return invalid()
			}
			tools[name] = true
		}
	}
	if value, ok := m["tool_choice"]; ok {
		if !in(value, "auto none required") {
			choice, valid := object(value)
			if !valid || !keys(choice, "type function") || choice["type"] != "function" {
				return invalid()
			}
			function, valid := object(choice["function"])
			if !valid || !keys(function, "name") || !validName(function["name"]) || !tools[function["name"].(string)] {
				return invalid()
			}
		} else if value == "required" && len(tools) == 0 {
			return invalid()
		}
	}
	messages, valid := m["messages"].([]any)
	if !valid || len(messages) == 0 || len(messages) > 2048 || !chatMessages(messages, tools) {
		return invalid()
	}
	if value, ok := m["prompt_cache_key"]; ok {
		if !text(value, true) {
			return invalid()
		}
		m["prompt_cache_key"] = cacheKey
	}
	return json.Marshal(m)
}

func chatNumber(value any, min, max float64) bool {
	n, ok := value.(json.Number)
	if !ok {
		return false
	}
	f, err := n.Float64()
	return err == nil && !math.IsInf(f, 0) && !math.IsNaN(f) && f >= min && f <= max
}

func chatContent(value any) bool {
	if text(value, true) {
		return true
	}
	blocks, ok := value.([]any)
	if !ok || len(blocks) == 0 || len(blocks) > 2048 {
		return false
	}
	for _, raw := range blocks {
		block, ok := object(raw)
		if !ok || !keys(block, "type text") || block["type"] != "text" || !text(block["text"], true) {
			return false
		}
	}
	return true
}

func chatMessages(messages []any, tools map[string]bool) bool {
	calls, pending := map[string]bool{}, map[string]string{}
	for _, raw := range messages {
		message, ok := object(raw)
		if !ok {
			return false
		}
		if message["role"] != "tool" && len(pending) != 0 {
			return false
		}
		switch message["role"] {
		case "system", "developer", "user":
			if !keys(message, "role content") || !chatContent(message["content"]) {
				return false
			}
		case "assistant":
			if !keys(message, "role content tool_calls") {
				return false
			}
			content, hasContent := message["content"]
			if hasContent && content != nil && !chatContent(content) {
				return false
			}
			rawCalls, hasCalls := message["tool_calls"]
			if !hasCalls {
				if !hasContent || content == nil {
					return false
				}
				continue
			}
			functionCalls, ok := rawCalls.([]any)
			if !ok || len(functionCalls) == 0 || len(functionCalls) > 128 {
				return false
			}
			for _, raw := range functionCalls {
				call, ok := object(raw)
				if !ok || !keys(call, "id type function") || call["type"] != "function" || !text(call["id"], false) {
					return false
				}
				id := call["id"].(string)
				function, ok := object(call["function"])
				if len(id) > 256 || calls[id] || !ok || !keys(function, "name arguments") || !validName(function["name"]) || !text(function["arguments"], true) {
					return false
				}
				name := function["name"].(string)
				if !tools[name] {
					return false
				}
				if _, err := strictObject([]byte(function["arguments"].(string))); err != nil {
					return false
				}
				calls[id], pending[id] = true, name
			}
		case "tool":
			if !keys(message, "role content tool_call_id name") || !chatContent(message["content"]) || !text(message["tool_call_id"], false) {
				return false
			}
			id := message["tool_call_id"].(string)
			name, exists := pending[id]
			if !exists {
				return false
			}
			if supplied, ok := message["name"]; ok && supplied != name {
				return false
			}
			delete(pending, id)
		default:
			return false
		}
	}
	return len(pending) == 0
}
