package sandboxgateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

// These are the headers observed from the pinned Claude Code 2.1.330 wire.
// Guests cannot opt into another API version or provider capability.
const messagesVersion = "2023-06-01"
const messagesBeta = "claude-code-20250219,interleaved-thinking-2025-05-14,context-management-2025-06-27,thinking-token-count-2026-05-13,effort-2025-11-24"

func messagesHeaders(h http.Header) bool {
	if len(h.Values("X-Api-Key")) != 0 || len(h.Values("Anthropic-Version")) != 1 || h.Get("Anthropic-Version") != messagesVersion {
		return false
	}
	values := h.Values("Anthropic-Beta")
	if len(values) == 0 {
		return true // The ordinary Messages route does not require beta opt-in.
	}
	if len(values) != 1 {
		return false
	}
	expected := map[string]bool{}
	for _, beta := range strings.Split(messagesBeta, ",") {
		expected[beta] = true
	}
	for _, beta := range strings.Split(values[0], ",") {
		if !expected[beta] {
			return false
		}
		delete(expected, beta)
	}
	return len(expected) == 0
}

func messagesUpstreamHeaders(h http.Header, key string) {
	// The delegated Bearer capability is consumed locally. Only the trusted
	// provider key is sent using the Messages API's API-key authentication.
	h.Set("X-Api-Key", key)
	h.Set("Anthropic-Version", messagesVersion)
	h.Set("Anthropic-Beta", messagesBeta)
}

// validateMessagesRequest admits only the captured stateless text and local
// client-tool subset. In particular cache markers, remote resources and server
// tools are not routing-neutral data and cannot enter this protocol.
func validateMessagesRequest(raw []byte, p Profile, _ string) ([]byte, error) {
	m, err := strictObject(raw)
	if err != nil {
		return nil, err
	}
	invalid := func() ([]byte, error) { return nil, fmt.Errorf("unsupported stateless Messages request") }
	if !keys(m, "model messages system tools metadata max_tokens thinking temperature output_config stream") || m["model"] != p.Model || m["stream"] != true {
		return invalid()
	}
	if n, ok := integer(m["max_tokens"]); !ok || n < 1 || n > int64(p.MaxOutputTokens) {
		return invalid()
	}
	if value, exists := m["thinking"]; exists {
		thinking, ok := object(value)
		if !ok || !keys(thinking, "type") || thinking["type"] != "disabled" {
			return invalid()
		}
	}
	if value, exists := m["temperature"]; exists && !chatNumber(value, 0, 1) {
		return invalid()
	}
	if value, exists := m["output_config"]; exists {
		config, ok := object(value)
		if !ok || !keys(config, "effort") || config["effort"] != "high" {
			return invalid()
		}
	}
	if value, exists := m["metadata"]; exists {
		metadata, ok := object(value)
		if !ok || !keys(metadata, "user_id") || !messagesUserID(metadata["user_id"]) {
			return invalid()
		}
		// Native device/account/session telemetry is not an upstream identity or
		// a cache namespace. Do not disclose it or substitute prompt context.
		delete(m, "metadata")
	}
	if system, exists := m["system"]; exists && !messagesText(system) {
		return invalid()
	}
	tools := map[string]bool{}
	if value, exists := m["tools"]; exists {
		definitions, ok := value.([]any)
		if !ok || len(definitions) > 128 {
			return invalid()
		}
		for _, raw := range definitions {
			tool, ok := object(raw)
			if !ok || !keys(tool, "name description input_schema") || !validName(tool["name"]) || !optionalText(tool, "description") {
				return invalid()
			}
			schema, ok := object(tool["input_schema"])
			name := tool["name"].(string)
			if !ok || schema["type"] != "object" || !localSchema(schema) || tools[name] {
				return invalid()
			}
			tools[name] = true
		}
	}
	messages, ok := m["messages"].([]any)
	if !ok || len(messages) == 0 || len(messages) > 2048 || !messagesHistory(messages, tools) {
		return invalid()
	}
	return json.Marshal(m)
}

var messagesDevice = regexp.MustCompile(`^[a-f0-9]{64}$`)

func messagesUserID(value any) bool {
	if !text(value, false) || len(value.(string)) > 512 {
		return false
	}
	id, err := strictObject([]byte(value.(string)))
	if err != nil || !keys(id, "device_id account_uuid session_id") || !text(id["device_id"], false) || !messagesDevice.MatchString(id["device_id"].(string)) || !text(id["account_uuid"], true) || !text(id["session_id"], false) {
		return false
	}
	for _, field := range []string{"account_uuid", "session_id"} {
		s := id[field].(string)
		if field == "account_uuid" && s == "" {
			continue
		}
		parsed, err := uuid.Parse(s)
		if err != nil || parsed.String() != s {
			return false
		}
	}
	return true
}

func messagesText(value any) bool {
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

func messagesHistory(messages []any, tools map[string]bool) bool {
	calls, pending := map[string]bool{}, map[string]bool{}
	for _, raw := range messages {
		message, ok := object(raw)
		if !ok || !keys(message, "role content") || !in(message["role"], "user assistant") {
			return false
		}
		if text(message["content"], true) {
			if len(pending) != 0 {
				return false
			}
			continue
		}
		blocks, ok := message["content"].([]any)
		if !ok || len(blocks) == 0 || len(blocks) > 2048 || message["role"] == "assistant" && len(pending) != 0 {
			return false
		}
		// A user reply may contain all outstanding results followed by text,
		// but cannot leave an unanswered call or mix in another tool call.
		results := message["role"] == "user" && len(pending) > 0
		for _, raw := range blocks {
			block, ok := object(raw)
			if !ok {
				return false
			}
			switch block["type"] {
			case "text":
				if !keys(block, "type text") || !text(block["text"], true) || results && len(pending) != 0 {
					return false
				}
			case "tool_use":
				if message["role"] != "assistant" || !keys(block, "type id name input") || !messagesID(block["id"]) || !validName(block["name"]) || !tools[block["name"].(string)] {
					return false
				}
				if _, ok := object(block["input"]); !ok || calls[block["id"].(string)] {
					return false
				}
				calls[block["id"].(string)], pending[block["id"].(string)] = true, true
			case "tool_result":
				if message["role"] != "user" || !keys(block, "type tool_use_id content is_error") || !messagesID(block["tool_use_id"]) || !optionalBool(block, "is_error") || !messagesText(block["content"]) || !pending[block["tool_use_id"].(string)] {
					return false
				}
				delete(pending, block["tool_use_id"].(string))
			default:
				return false
			}
		}
		if results && len(pending) != 0 {
			return false
		}
	}
	return len(pending) == 0
}

func messagesID(value any) bool {
	return text(value, false) && len(value.(string)) <= 256
}
