package sandboxgateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

var generateModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func generateModelPath(model string) (string, bool) {
	if !generateModel.MatchString(model) {
		return "", false
	}
	return "/v1beta/models/" + model + ":streamGenerateContent", true
}

func generatePath(path string) bool {
	model, ok := strings.CutPrefix(path, "/v1beta/models/")
	if !ok {
		return false
	}
	model, ok = strings.CutSuffix(model, ":streamGenerateContent")
	return ok && generateModel.MatchString(model)
}

// A protocol selects a single delegated credential source. Native SDK retry or
// alternate-auth settings cannot add another credential alongside it.
func headerCapability(r *http.Request, header string) (string, bool) {
	for _, other := range []string{"Authorization", "X-Api-Key", "Proxy-Authorization", "Cookie", "X-Goog-Iam-Authorization-Token"} {
		if len(r.Header.Values(other)) != 0 {
			return "", false
		}
	}
	values := r.Header.Values(header)
	if len(values) != 1 || len(values[0]) != 48 || !strings.HasPrefix(values[0], "sbx1.") || strings.Trim(values[0][5:], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_") != "" {
		return "", false
	}
	return values[0], true
}

func generateUpstreamHeaders(h http.Header, key string) { h.Set("X-Goog-Api-Key", key) }

func generateHeaders(h http.Header) bool {
	// Pinned native SDK transport metadata is consumed locally, never relayed.
	// Billing/tenant/routing overrides and unknown SDK modes fail closed.
	for name := range h {
		switch name {
		case "X-Goog-Api-Key", "Content-Type", "Content-Length", "Accept", "User-Agent", "X-Goog-Api-Client", "Connection", "Accept-Language", "Sec-Fetch-Mode", "Accept-Encoding":
		default:
			return false
		}
	}
	return true
}

func validateGenerateRequest(raw []byte, p Profile, _ string) ([]byte, error) {
	m, err := strictObject(raw)
	if err != nil {
		return nil, err
	}
	invalid := func() ([]byte, error) { return nil, fmt.Errorf("unsupported stateless GenerateContent request") }
	if !keys(m, "contents systemInstruction tools generationConfig") {
		return invalid()
	}
	config, ok := object(m["generationConfig"])
	if !ok || !keys(config, "temperature topP topK maxOutputTokens thinkingConfig") {
		return invalid()
	}
	if n, ok := integer(config["maxOutputTokens"]); !ok || n < 1 || n > int64(p.MaxOutputTokens) {
		return invalid()
	}
	thinking, ok := object(config["thinkingConfig"])
	budget, valid := integer(thinking["thinkingBudget"])
	if !ok || !keys(thinking, "thinkingBudget includeThoughts") || !valid || budget != 0 || thinking["includeThoughts"] != false {
		return invalid()
	}
	for field, max := range map[string]float64{"temperature": 2, "topP": 1} {
		if value, exists := config[field]; exists && !chatNumber(value, 0, max) {
			return invalid()
		}
	}
	if value, exists := config["topK"]; exists {
		if n, ok := integer(value); !ok || n < 1 || n > 64 {
			return invalid()
		}
	}
	if value, exists := m["systemInstruction"]; exists {
		system, ok := object(value)
		if !ok || !keys(system, "role parts") || system["role"] != "user" || !generateTextParts(system["parts"]) {
			return invalid()
		}
	}
	tools := map[string]bool{}
	if value, exists := m["tools"]; exists {
		groups, ok := value.([]any)
		if !ok || len(groups) > 128 {
			return invalid()
		}
		for _, raw := range groups {
			group, ok := object(raw)
			if !ok || !keys(group, "functionDeclarations") {
				return invalid()
			}
			functions, ok := group["functionDeclarations"].([]any)
			// Fixed Gemini emits an empty declaration array for text-only
			// turns. It adds no callable names to either history or output.
			if !ok || len(functions)+len(tools) > 128 {
				return invalid()
			}
			for _, raw := range functions {
				function, ok := object(raw)
				if !ok || !keys(function, "name description parametersJsonSchema") || !validName(function["name"]) || !optionalText(function, "description") {
					return invalid()
				}
				schema, ok := object(function["parametersJsonSchema"])
				name := function["name"].(string)
				if !ok || schema["type"] != "object" || !localSchema(schema) || tools[name] {
					return invalid()
				}
				tools[name] = true
			}
		}
	}
	contents, ok := m["contents"].([]any)
	if !ok || len(contents) == 0 || len(contents) > 2048 || !generateHistory(contents, tools) {
		return invalid()
	}
	return json.Marshal(m)
}

func generateTextParts(value any) bool {
	parts, ok := value.([]any)
	if !ok || len(parts) == 0 || len(parts) > 2048 {
		return false
	}
	for _, raw := range parts {
		part, ok := object(raw)
		if !ok || !keys(part, "text") || !text(part["text"], true) {
			return false
		}
	}
	return true
}

func generateHistory(contents []any, tools map[string]bool) bool {
	calls, pending := map[string]bool{}, map[string]string{}
	for _, raw := range contents {
		content, ok := object(raw)
		if !ok || !keys(content, "role parts") || !in(content["role"], "user model") || content["role"] == "model" && len(pending) != 0 {
			return false
		}
		parts, ok := content["parts"].([]any)
		if !ok || len(parts) == 0 || len(parts) > 2048 {
			return false
		}
		results := content["role"] == "user" && len(pending) > 0
		for _, raw := range parts {
			part, ok := object(raw)
			if !ok {
				return false
			}
			switch {
			case part["text"] != nil:
				if !keys(part, "text") || !text(part["text"], true) || results && len(pending) != 0 {
					return false
				}
			case part["functionCall"] != nil:
				call, ok := object(part["functionCall"])
				if content["role"] != "model" || !keys(part, "functionCall thoughtSignature") || !ok || !keys(call, "id name args") || !messagesID(call["id"]) || !validName(call["name"]) || !tools[call["name"].(string)] || calls[call["id"].(string)] {
					return false
				}
				if _, ok := object(call["args"]); !ok {
					return false
				}
				if signature, exists := part["thoughtSignature"]; exists && (!text(signature, false) || len(signature.(string)) > 8192) {
					return false
				}
				id := call["id"].(string)
				calls[id], pending[id] = true, call["name"].(string)
			case part["functionResponse"] != nil:
				response, ok := object(part["functionResponse"])
				if content["role"] != "user" || !keys(part, "functionResponse") || !ok || !keys(response, "id name response") || !messagesID(response["id"]) || !validName(response["name"]) {
					return false
				}
				id := response["id"].(string)
				value, ok := object(response["response"])
				if !ok || len(value) != 1 || !keys(value, "output error") || pending[id] != response["name"] || !text(value["output"], true) && !text(value["error"], false) {
					return false
				}
				// A real local tool failure is model input, not a provider stream
				// error. Preserve it so native code can observe and reject the turn.
				delete(pending, id)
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
