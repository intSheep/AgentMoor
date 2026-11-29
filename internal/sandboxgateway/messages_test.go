package sandboxgateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const messagesPath = "/v1/messages"

func messagesBody(history bool) []byte {
	m := map[string]any{
		"model": "gpt-5", "max_tokens": 1024, "stream": true, "thinking": map[string]any{"type": "disabled"}, "temperature": 1,
		"output_config": map[string]any{"effort": "high"}, "system": []any{map[string]any{"type": "text", "text": "Synthetic system"}},
		"metadata": map[string]any{"user_id": `{"device_id":"` + strings.Repeat("a", 64) + `","account_uuid":"","session_id":"6fe4cd97-3842-4076-9108-2461de3d7144"}`},
		"tools":    []any{map[string]any{"name": "mcp__report__render", "description": "Synthetic local tool", "input_schema": map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string"}}, "additionalProperties": false}}},
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Synthetic prompt"}}}},
	}
	if history {
		m["messages"] = append(m["messages"].([]any),
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_previous", "name": "mcp__report__render", "input": map[string]any{"operation": "produce"}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_previous", "content": []any{map[string]any{"type": "text", "text": "written"}}}}})
	}
	raw, _ := json.Marshal(m)
	return raw
}

func messagesEvent(event string, fields map[string]any) string {
	fields["type"] = event
	raw, _ := json.Marshal(fields)
	return "event: " + event + "\ndata: " + string(raw) + "\n\n"
}

func messagesStart() string {
	return messagesEvent("message_start", map[string]any{"message": map[string]any{
		"id": "msg_synthetic", "type": "message", "role": "assistant", "model": "gpt-5", "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 0},
	}})
}

func messagesEnd(reason string) string {
	return messagesEvent("content_block_stop", map[string]any{"index": 0}) +
		messagesEvent("message_delta", map[string]any{"delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 10}}) +
		messagesEvent("message_stop", map[string]any{})
}

func messagesTextStream(text string) string {
	return messagesStart() + messagesEvent("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "text", "text": ""}}) +
		messagesEvent("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "text_delta", "text": text}}) + messagesEnd("end_turn")
}

func messagesToolStream(arguments ...string) string {
	wire := messagesStart() + messagesEvent("content_block_start", map[string]any{"index": 0, "content_block": map[string]any{"type": "tool_use", "id": "toolu_new", "name": "mcp__report__render", "input": map[string]any{}}})
	for _, part := range arguments {
		wire += messagesEvent("content_block_delta", map[string]any{"index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": part}})
	}
	return wire + messagesEnd("tool_use")
}

// The fixture preserves captured protocol structure and synthetic Skill content,
// but replaces native built-in system prose. It is not a raw request replay.
func TestMessagesAcceptsDerivedClaudeFileSkillRestoreAndErrorWire(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Version  string `json:"runtime_version"`
		Captures []struct {
			Path    string          `json:"path"`
			Headers map[string]any  `json:"headers"`
			Body    json.RawMessage `json:"body"`
			SSE     string          `json:"sse"`
		} `json:"captures"`
	}
	if err = json.Unmarshal(raw, &capture); err != nil || capture.Version != "2.1.330" || len(capture.Captures) != 14 {
		t.Fatal("incomplete derived fixed-version Claude fixture", err)
	}
	for i, row := range capture.Captures {
		p := Profile{Model: "claude-sonnet-4-6", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}
		validated, err := validateMessagesRequest(row.Body, p, "unused-cache-key")
		if err != nil {
			t.Fatalf("derived capture %d request rejected: %v", i, err)
		}
		var m map[string]any
		_ = json.Unmarshal(validated, &m)
		if _, exists := m["metadata"]; exists {
			t.Fatal("native telemetry was disclosed upstream")
		}
		h := make(http.Header)
		h.Set("Anthropic-Version", row.Headers["anthropic-version"].(string))
		h.Set("Anthropic-Beta", row.Headers["anthropic-beta"].(string))
		if row.Path != messagesPath+"?beta=true" || !messagesHeaders(h) || row.Headers["authorization_count"] != float64(1) || row.Headers["authorization_bearer_matches"] != true || row.Headers["api_key_present"] != false {
			t.Fatal("native protocol headers/path changed")
		}
		recorder := httptest.NewRecorder()
		op := &operation{controller: http.NewResponseController(recorder)}
		if err = forwardMessagesSSE(recorder, op, strings.NewReader(row.SSE), p, validated, syntheticProviderKey, "synthetic-capability"); err != nil {
			t.Fatalf("derived capture %d preserved model SSE rejected: %v", i, err)
		}
		if !bytes.Contains(recorder.Body.Bytes(), []byte("event: message_stop\n")) {
			t.Fatal("native SSE completion omitted")
		}
	}
}

func TestMessagesHTTPKeepsNativeProtocolAndTrustedCredentials(t *testing.T) {
	f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.Header.Get("X-App") != "" || r.Header.Get("X-Stainless-Lang") != "" {
			t.Error("guest query/headers were forwarded")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, messagesToolStream(`{"operation":`, `"produce"}`))
	}, 0, ProtocolMessages)
	for _, path := range []string{messagesPath, messagesPath + "?beta=true"} {
		response, err := f.request(http.MethodPost, path, f.permit.Capabilities.Model, messagesBody(true))
		raw := closeResponse(t, response, err, http.StatusOK)
		if !bytes.Contains(raw, []byte(`"name":"mcp__report__render"`)) || !bytes.Contains(raw, []byte("event: message_stop\n")) || bytes.Contains(raw, []byte("[DONE]")) {
			t.Fatal("Messages tool wire was converted or incomplete")
		}
	}
	f.seenMu.Lock()
	defer f.seenMu.Unlock()
	if len(f.seen) != 2 || f.seen[0]["metadata"] != nil || f.seen[0]["max_tokens"] != float64(1024) || f.seen[0]["model"] != "gpt-5" || f.seen[0]["input"] != nil {
		t.Fatal("trusted normalization changed native model semantics")
	}
}

func TestMessagesRejectsRoutingResourcesCacheAndAmbiguousHistory(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolMessages)
	changes := map[string]func(map[string]any){
		"foreign-model":      func(m map[string]any) { m["model"] = "foreign" },
		"non-stream":         func(m map[string]any) { m["stream"] = false },
		"missing-budget":     func(m map[string]any) { delete(m, "max_tokens") },
		"token-overflow":     func(m map[string]any) { m["max_tokens"] = 1025 },
		"token-fraction":     func(m map[string]any) { m["max_tokens"] = 1.5 },
		"token-zero":         func(m map[string]any) { m["max_tokens"] = 0 },
		"remote-mcp":         func(m map[string]any) { m["mcp_servers"] = []any{} },
		"container":          func(m map[string]any) { m["container"] = "foreign" },
		"context-management": func(m map[string]any) { m["context_management"] = map[string]any{} },
		"enabled-thinking":   func(m map[string]any) { m["thinking"] = map[string]any{"type": "enabled", "budget_tokens": 1024} },
		"output-schema": func(m map[string]any) {
			m["output_config"] = map[string]any{"format": map[string]any{"type": "json_schema"}}
		},
		"unknown-effort": func(m map[string]any) { m["output_config"] = map[string]any{"effort": "max"} },
		"provider-tool": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}
		},
		"remote-schema": func(m map[string]any) {
			m["tools"].([]any)[0].(map[string]any)["input_schema"] = map[string]any{"type": "object", "$ref": "https://foreign.invalid/schema"}
		},
		"tool-cache": func(m map[string]any) {
			m["tools"].([]any)[0].(map[string]any)["cache_control"] = map[string]any{"type": "ephemeral"}
		},
		"system-cache": func(m map[string]any) {
			m["system"].([]any)[0].(map[string]any)["cache_control"] = map[string]any{"type": "ephemeral"}
		},
		"message-cache": func(m map[string]any) {
			m["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["cache_control"] = map[string]any{"type": "ephemeral"}
		},
		"image-url": func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": "https://foreign.invalid/image"}}}}}
		},
		"metadata-route":     func(m map[string]any) { m["metadata"] = map[string]any{"user_id": "foreign-account"} },
		"metadata-duplicate": func(m map[string]any) { m["metadata"] = map[string]any{"user_id": `{"device_id":"a","device_id":"b"}`} },
		"orphan-result":      func(m map[string]any) { m["messages"] = m["messages"].([]any)[2:] },
		"missing-result":     func(m map[string]any) { m["messages"] = m["messages"].([]any)[:2] },
		"duplicate-result":   func(m map[string]any) { m["messages"] = append(m["messages"].([]any), m["messages"].([]any)[2]) },
		"duplicate-call": func(m map[string]any) {
			m["messages"] = append(m["messages"].([]any), m["messages"].([]any)[1], m["messages"].([]any)[2])
		},
		"unadvertised-tool": func(m map[string]any) { delete(m, "tools") },
		"tool-arguments-array": func(m map[string]any) {
			m["messages"].([]any)[1].(map[string]any)["content"].([]any)[0].(map[string]any)["input"] = []any{}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			var m map[string]any
			_ = json.Unmarshal(messagesBody(true), &m)
			change(m)
			raw, _ := json.Marshal(m)
			response, err := f.request(http.MethodPost, messagesPath+"?beta=true", f.permit.Capabilities.Model, raw)
			closeResponse(t, response, err, http.StatusBadRequest)
		})
	}
	response, err := f.request(http.MethodPost, messagesPath, f.permit.Capabilities.Model, []byte(`{"model":"gpt-5","model":"gpt-5"}`))
	closeResponse(t, response, err, http.StatusBadRequest)
	if f.requests.Load() != 0 {
		t.Fatal("rejected Messages request reached upstream")
	}
}

func TestMessagesHeadersQueryAndProfileAreFixed(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolMessages)
	for _, query := range []string{"?", "?beta=false", "?beta=true&beta=true", "?beta=true&key=foreign", "?%62eta=true", "?beta=%74rue"} {
		response, err := f.request(http.MethodPost, messagesPath+query, f.permit.Capabilities.Model, messagesBody(false))
		closeResponse(t, response, err, http.StatusNotFound)
	}
	for _, path := range []string{"/v1/messages/count_tokens", "/v1/files", "/v1/messages/"} {
		response, err := f.request(http.MethodPost, path, f.permit.Capabilities.Model, messagesBody(false))
		closeResponse(t, response, err, http.StatusNotFound)
	}
	for _, path := range []string{"/v1/responses", chatPath} {
		response, err := f.request(http.MethodPost, path, f.permit.Capabilities.Model, messagesBody(false))
		closeResponse(t, response, err, http.StatusForbidden)
	}
	for _, kind := range []string{"version-missing", "version-wrong", "version-duplicate", "beta-unknown", "beta-duplicate", "beta-repeated", "api-key", "double-auth"} {
		t.Run(kind, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, f.server.URL+messagesPath, bytes.NewReader(messagesBody(false)))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+f.permit.Capabilities.Model)
			r.Header.Set("Anthropic-Version", messagesVersion)
			r.Header.Set("Anthropic-Beta", messagesBeta)
			want := http.StatusBadRequest
			switch kind {
			case "version-missing":
				r.Header.Del("Anthropic-Version")
			case "version-wrong":
				r.Header.Set("Anthropic-Version", "2026-10-21")
			case "version-duplicate":
				r.Header.Add("Anthropic-Version", messagesVersion)
			case "beta-unknown":
				r.Header.Set("Anthropic-Beta", messagesBeta+",foreign")
			case "beta-duplicate":
				r.Header.Add("Anthropic-Beta", messagesBeta)
			case "beta-repeated":
				r.Header.Set("Anthropic-Beta", messagesBeta+",claude-code-20250219")
			case "api-key":
				r.Header.Set("X-Api-Key", "foreign")
			case "double-auth":
				r.Header.Add("Authorization", "Bearer "+f.permit.Capabilities.Model)
				want = http.StatusUnauthorized
			}
			response, err := f.server.Client().Do(r)
			closeResponse(t, response, err, want)
		})
	}
	if f.requests.Load() != 0 {
		t.Fatal("invalid routing/header reached upstream")
	}
	f.profile.UpstreamURL += "?beta=true"
	f.restartGateway(nil)
	response, err := f.request(http.MethodPost, messagesPath, f.permit.Capabilities.Model, messagesBody(false))
	closeResponse(t, response, err, http.StatusOK)
	for _, protocol := range []string{ProtocolResponses, ProtocolChatCompletions, "unknown.v1"} {
		p := f.profile
		p.Protocol = protocol
		g, err := New(f.catalog, &Config{Profiles: []Profile{p}})
		if g != nil {
			g.Close()
		}
		if err == nil {
			t.Fatal("Messages upstream accepted another protocol", protocol)
		}
	}
	for _, query := range []string{"?", "?beta=false", "?beta=true&beta=true", "?beta=true&key=foreign"} {
		p := f.profile
		p.UpstreamURL = f.upstream.URL + messagesPath + query
		g, err := New(f.catalog, &Config{Profiles: []Profile{p}})
		if g != nil {
			g.Close()
		}
		if err == nil {
			t.Fatal("invalid trusted Messages upstream query accepted", query)
		}
	}
}

func TestMessagesStreamRejectsInvalidTerminalToolsAndSecrets(t *testing.T) {
	good := messagesTextStream("synthetic answer")
	tool := messagesToolStream(`{"operation":"produce"}`)
	for _, wire := range []string{good, tool} {
		recorder := httptest.NewRecorder()
		op := &operation{controller: http.NewResponseController(recorder)}
		if err := forwardMessagesSSE(recorder, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, messagesBody(true), syntheticProviderKey, "synthetic-capability"); err != nil {
			t.Fatal("valid stream rejected", err)
		}
	}
	cases := map[string]string{
		"truncated":           strings.TrimSuffix(good, messagesEvent("message_stop", map[string]any{})),
		"trailing-data":       good + messagesStart(),
		"error":               messagesStart() + messagesEvent("error", map[string]any{"error": map[string]any{"type": "overloaded_error", "message": syntheticProviderKey}}),
		"max-tokens":          strings.ReplaceAll(good, `"end_turn"`, `"max_tokens"`),
		"refusal":             strings.ReplaceAll(good, `"end_turn"`, `"refusal"`),
		"wrong-model":         strings.ReplaceAll(good, `"gpt-5"`, `"foreign"`),
		"wrong-index":         strings.Replace(good, `"index":0`, `"index":1`, 1),
		"unclosed-block":      strings.ReplaceAll(good, messagesEvent("content_block_stop", map[string]any{"index": 0}), ""),
		"duplicate-start":     messagesStart() + good,
		"unknown-field":       strings.Replace(good, `"type":"message_start"`, `"type":"message_start","container":"foreign"`, 1),
		"token-overflow":      strings.ReplaceAll(good, `"output_tokens":10`, `"output_tokens":1025`),
		"invalid-arguments":   messagesToolStream(`{"operation":`),
		"duplicate-arguments": messagesToolStream(`{"a":1,"a":2}`),
		"unadvertised-tool":   strings.ReplaceAll(tool, `mcp__report__render`, `foreign`),
		"reused-history-id":   strings.ReplaceAll(tool, `toolu_new`, `toolu_previous`),
		"tool-ended-as-text":  strings.ReplaceAll(tool, `"tool_use","stop_sequence"`, `"end_turn","stop_sequence"`),
		"text-ended-as-tool":  strings.ReplaceAll(good, `"end_turn"`, `"tool_use"`),
		"secret":              messagesTextStream(syntheticProviderKey),
		"split-secret":        messagesToolStream(`{"x":"`+syntheticProviderKey[:20], syntheticProviderKey[20:]+`"}`),
		"escaped-secret":      messagesToolStream(`{"x":"` + strings.ReplaceAll(syntheticProviderKey, "e", `\u0065`) + `"}`),
		"duplicate-json":      strings.Replace(good, `"type":"message_start"`, `"type":"message_start","type":"message_start"`, 1),
	}
	for name, wire := range cases {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			op := &operation{controller: http.NewResponseController(recorder)}
			err := forwardMessagesSSE(recorder, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, messagesBody(true), syntheticProviderKey, "synthetic-capability")
			if err == nil || bytes.Contains(recorder.Body.Bytes(), []byte("event: message_stop\n")) {
				t.Fatal("invalid stream reached native completion", err)
			}
		})
	}
}

func TestMessagesSharedBudgetRestartAndFailureAreDurable(t *testing.T) {
	for _, failure := range []string{"none", "truncated", "oversized", "provider-error"} {
		t.Run(failure, func(t *testing.T) {
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch failure {
				case "none":
					_, _ = io.WriteString(w, messagesTextStream("synthetic answer"))
				case "truncated":
					_, _ = io.WriteString(w, messagesStart())
				case "oversized":
					_, _ = io.WriteString(w, messagesTextStream(strings.Repeat("x", 4096)))
				case "provider-error":
					w.WriteHeader(503)
					_, _ = fmt.Fprint(w, syntheticProviderKey)
				}
			}, 0, ProtocolMessages)
			f.profile.MaxRequests = 1
			if failure == "oversized" {
				f.profile.PerRequestOutputBytes = 1024
			}
			f.restartGateway(nil)
			response, err := f.request(http.MethodPost, messagesPath+"?beta=true", f.permit.Capabilities.Model, messagesBody(false))
			if failure == "none" {
				closeResponse(t, response, err, http.StatusOK)
			} else if response != nil {
				raw, readErr := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if bytes.Contains(raw, []byte(syntheticProviderKey)) || bytes.Contains(raw, []byte("event: message_stop\n")) || response.StatusCode == 200 && readErr == nil {
					t.Fatal("failed stream was reported successful")
				}
			} else if err == nil {
				t.Fatal("failure returned neither response nor error")
			}
			f.restartGateway(nil)
			response, err = f.request(http.MethodPost, messagesPath, f.permit.Capabilities.Model, messagesBody(false))
			closeResponse(t, response, err, http.StatusTooManyRequests)
			if f.requests.Load() != 1 {
				t.Fatal("failure/restart reset budget or retried POST")
			}
		})
	}
}

func TestMessagesCancellationAndOriginalDeadlineStopActualUpstream(t *testing.T) {
	for _, cause := range []string{"cancel", "deadline"} {
		t.Run(cause, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			deadline := time.Duration(0)
			if cause == "deadline" {
				deadline = 400 * time.Millisecond
			}
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, messagesStart())
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(stopped)
			}, deadline, ProtocolMessages)
			response, err := f.request(http.MethodPost, messagesPath+"?beta=true", f.permit.Capabilities.Model, messagesBody(false))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			<-started
			if cause == "cancel" {
				if _, err := f.catalog.CancelSandbox(t.Context(), f.permit.Run.Address()); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("authority stop did not close actual Messages upstream")
			}
			raw, err := io.ReadAll(response.Body)
			if err == nil || bytes.Contains(raw, []byte("event: message_stop\n")) {
				t.Fatal("interrupted stream reached native completion")
			}
		})
	}
}
