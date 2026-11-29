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

const chatPath = "/v1/chat/completions"

func chatBody() []byte {
	return []byte(`{"model":"gpt-5","messages":[{"role":"system","content":"Synthetic system text"},{"role":"user","content":[{"type":"text","text":"Synthetic prompt"}]}],"stream":true,"stream_options":{"include_usage":true},"store":false,"max_completion_tokens":1024}`)
}

func chatChunk(delta map[string]any, finish any) string {
	raw, _ := json.Marshal(map[string]any{"id": "chatcmpl-synthetic", "object": "chat.completion.chunk", "created": 1, "model": "gpt-5",
		"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
	return "data: " + string(raw) + "\n\n"
}

func chatTextStream(text string) string {
	return chatChunk(map[string]any{"role": "assistant", "content": text}, nil) +
		chatChunk(map[string]any{}, "stop") + "data: [DONE]\n\n"
}

func chatCompleted(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, chatTextStream("synthetic answer"))
}

func chatToolStream() string {
	return chatChunk(map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_report", "type": "function", "function": map[string]any{"name": "mcp__report__render", "arguments": ""}}}}, nil) +
		chatChunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": `{"operation":`}}}}, nil) +
		chatChunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": `"produce"}`}}}}, nil) +
		chatChunk(map[string]any{}, "tool_calls") + "data: [DONE]\n\n"
}

func chatToolBody(history bool) []byte {
	var body map[string]any
	_ = json.Unmarshal(chatBody(), &body)
	body["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{"name": "mcp__report__render", "description": "Synthetic local report tool",
		"parameters": map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string"}}, "required": []string{"operation"}, "additionalProperties": false}}}}
	if history {
		body["messages"] = append(body["messages"].([]any), map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
			map[string]any{"id": "call_report", "type": "function", "function": map[string]any{"name": "mcp__report__render", "arguments": `{"operation":"produce"}`}}}},
			map[string]any{"role": "tool", "tool_call_id": "call_report", "content": "written"})
	}
	raw, _ := json.Marshal(body)
	return raw
}

func TestChatProtocolTextAndFunctionRoundTripUseSharedAuthority(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolChatCompletions)
	for _, body := range [][]byte{chatBody(), chatToolBody(false), chatToolBody(true)} {
		response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, body)
		raw := closeResponse(t, response, err, http.StatusOK)
		if !bytes.Contains(raw, []byte("data: [DONE]\n\n")) || bytes.Contains(raw, []byte(syntheticProviderKey)) || bytes.Contains(raw, []byte(f.permit.Capabilities.Model)) {
			t.Fatal("chat stream lost completion or reflected credentials")
		}
	}
	f.seenMu.Lock()
	defer f.seenMu.Unlock()
	if len(f.seen) != 3 || f.seen[0]["store"] != false || f.seen[0]["stream"] != true || f.seen[0]["max_completion_tokens"] != float64(1024) {
		t.Fatal("native chat request changed fixed model constraints")
	}
	if _, ok := f.seen[2]["messages"]; !ok || f.seen[2]["input"] != nil {
		t.Fatal("chat protocol was translated into another provider wire format")
	}
}

func TestSchemaAcceptsFixedPiNativeReadAndMCPWire(t *testing.T) {
	raw, err := os.ReadFile("testdata/pi-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		Requests []json.RawMessage `json:"requests"`
	}
	if err = json.Unmarshal(raw, &capture); err != nil || len(capture.Requests) != 3 {
		t.Fatal("fixed native Pi capture is incomplete", err)
	}
	for i, request := range capture.Requests {
		if _, err = validateChatRequest(request, Profile{Model: "agentmoor-test", MaxOutputTokens: 8192}, "synthetic-per-run-cache"); err != nil {
			t.Fatalf("captured native Pi request %d rejected: %v", i, err)
		}
	}
}

func TestSchemaAcceptsFixedOpenCodeNativeSkillAndMCPWire(t *testing.T) {
	raw, err := os.ReadFile("testdata/opencode-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var capture struct {
		RuntimeVersion string            `json:"runtime_version"`
		Requests       []json.RawMessage `json:"requests"`
	}
	if err = json.Unmarshal(raw, &capture); err != nil || capture.RuntimeVersion != "1.19.6" || len(capture.Requests) != 15 {
		t.Fatal("fixed native OpenCode capture is incomplete", err)
	}
	for i, request := range capture.Requests {
		if _, err = validateChatRequest(request, Profile{Model: "agentmoor-test", MaxOutputTokens: 2048}, "synthetic-per-run-cache"); err != nil {
			t.Fatalf("captured native OpenCode request %d rejected: %v", i, err)
		}
	}
}

func TestChatGatewayForwardsFunctionCallsWithoutProtocolConversion(t *testing.T) {
	f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatToolStream())
	}, 0, ProtocolChatCompletions)
	response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatToolBody(false))
	raw := closeResponse(t, response, err, http.StatusOK)
	if !bytes.Contains(raw, []byte(`"name":"mcp__report__render"`)) || !bytes.Contains(raw, []byte(`"finish_reason":"tool_calls"`)) || bytes.Contains(raw, []byte("event:")) {
		t.Fatal("native function-call wire was changed or omitted")
	}
}

func TestChatRequestRejectsResourcesRoutingAndAmbiguousHistory(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolChatCompletions)
	changes := map[string]func(map[string]any){
		"foreign-model":    func(m map[string]any) { m["model"] = "foreign" },
		"provider-route":   func(m map[string]any) { m["provider"] = map[string]any{"order": []string{"foreign"}} },
		"stored":           func(m map[string]any) { m["store"] = true },
		"non-stream":       func(m map[string]any) { m["stream"] = false },
		"two-token-limits": func(m map[string]any) { m["max_tokens"] = 10 },
		"token-overflow":   func(m map[string]any) { m["max_completion_tokens"] = 1025 },
		"token-fraction":   func(m map[string]any) { m["max_completion_tokens"] = 1.5 },
		"multiple-choices": func(m map[string]any) { m["n"] = 2 },
		"image": func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://foreign.invalid/image"}}}}}
		},
		"remote-tool": func(m map[string]any) { m["tools"] = []any{map[string]any{"type": "web_search"}} },
		"remote-schema": func(m map[string]any) {
			m["tools"] = []any{map[string]any{"type": "function", "function": map[string]any{"name": "f", "parameters": map[string]any{"$ref": "https://foreign.invalid/schema"}}}}
		},
		"foreign-result": func(m map[string]any) {
			m["messages"] = []any{map[string]any{"role": "tool", "tool_call_id": "foreign", "content": "result"}}
		},
		"unanswered-call":     func(m map[string]any) { m["messages"] = m["messages"].([]any)[:3] },
		"duplicate-result":    func(m map[string]any) { m["messages"] = append(m["messages"].([]any), m["messages"].([]any)[3]) },
		"changed-result-name": func(m map[string]any) { m["messages"].([]any)[3].(map[string]any)["name"] = "foreign" },
		"unadvertised-call":   func(m map[string]any) { delete(m, "tools") },
		"function-argument-object": func(m map[string]any) {
			m["messages"].([]any)[2].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"] = map[string]any{"operation": "produce"}
		},
		"output-schema": func(m map[string]any) {
			m["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "foreign"}}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			var body map[string]any
			_ = json.Unmarshal(chatToolBody(true), &body)
			change(body)
			raw, _ := json.Marshal(body)
			response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, raw)
			closeResponse(t, response, err, http.StatusBadRequest)
		})
	}
	for _, raw := range []string{
		`{"model":"gpt-5","model":"gpt-5","messages":[]}`,
		`{"model":"gpt-5","messages":[{"role":"user","content":"one","content":"two"}]}`,
	} {
		response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, []byte(raw))
		closeResponse(t, response, err, http.StatusBadRequest)
	}
	if f.requests.Load() != 0 {
		t.Fatal("rejected chat request reached upstream")
	}
}

func TestChatTokenFieldAndCacheAreFixedWithoutExpandingBudget(t *testing.T) {
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		var body map[string]any
		_ = json.Unmarshal(chatBody(), &body)
		delete(body, "max_completion_tokens")
		body[field] = 17
		body["prompt_cache_key"] = "foreign-tenant-cache"
		raw, _ := json.Marshal(body)
		validated, err := validateChatRequest(raw, Profile{Model: "gpt-5", MaxOutputTokens: 1024}, "fixed-per-run-cache")
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		_ = json.Unmarshal(validated, &got)
		if got[field] != float64(17) || got["prompt_cache_key"] != "fixed-per-run-cache" {
			t.Fatal("native token field or cache scope changed", got)
		}
	}
}

func TestChatProfileCannotUseAnotherProtocolOrResetBudget(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolChatCompletions)
	f.profile.MaxRequests = 1
	f.restartGateway(nil)
	for _, path := range []string{"/v1/responses", chatPath + "?foreign=true"} {
		response, err := f.request(http.MethodPost, path, f.permit.Capabilities.Model, chatBody())
		want := http.StatusForbidden
		if strings.Contains(path, "?") {
			want = http.StatusNotFound
		}
		closeResponse(t, response, err, want)
	}
	response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
	closeResponse(t, response, err, http.StatusOK)
	f.restartGateway(nil)
	response, err = f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
	closeResponse(t, response, err, http.StatusTooManyRequests)
	if f.requests.Load() != 1 {
		t.Fatal("protocol mismatch consumed allowance or restart reopened it")
	}
	for _, protocol := range []string{"unknown.v1", ProtocolResponses} {
		profile := f.profile
		profile.Protocol = protocol
		if gateway, err := New(f.catalog, &Config{Profiles: []Profile{profile}}); err == nil {
			gateway.Close()
			t.Fatal("accepted unknown or mismatched upstream protocol")
		}
	}
	old, _ := json.Marshal(Profile{Model: "synthetic"})
	if bytes.Contains(old, []byte("protocol")) {
		t.Fatal("omitted Responses protocol changed historical profile bytes")
	}
}

func TestChatSSEAcceptsCompleteTextAndSplitToolArguments(t *testing.T) {
	usage := "data: {\"id\":\"chatcmpl-synthetic\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"gpt-5\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":3,\"total_tokens\":13}}\n\n"
	parallel := chatChunk(map[string]any{"role": "assistant", "tool_calls": []any{
		map[string]any{"index": 0, "id": "first", "type": "function", "function": map[string]any{"name": "mcp__report__render", "arguments": `{"operation":`}},
		map[string]any{"index": 1, "id": "second", "type": "function", "function": map[string]any{"name": "mcp__report__render", "arguments": `{"operation":`}},
	}}, nil) + chatChunk(map[string]any{"tool_calls": []any{
		map[string]any{"index": 1, "function": map[string]any{"arguments": `"audit"}`}},
		map[string]any{"index": 0, "function": map[string]any{"arguments": `"produce"}`}},
	}}, nil) + chatChunk(map[string]any{}, "tool_calls") + "data: [DONE]\n\n"
	for _, wire := range []string{chatTextStream("ordinary text"), chatToolStream(), parallel, strings.Replace(chatTextStream("text"), "data: [DONE]", usage+"data: [DONE]", 1)} {
		recorder := httptest.NewRecorder()
		op := &operation{controller: http.NewResponseController(recorder)}
		if err := forwardChatSSE(recorder, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, chatToolBody(false), syntheticProviderKey, "synthetic-capability"); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(recorder.Body.String(), "data: [DONE]\n\n") {
			t.Fatal("successful chat stream lost terminal marker")
		}
	}
}

func TestChatSSERejectsTruncationErrorsAndSecretsBeforeCompletion(t *testing.T) {
	text := chatTextStream("ordinary text")
	cases := map[string]string{
		"no-done":                  strings.TrimSuffix(text, "data: [DONE]\n\n"),
		"no-finish":                chatChunk(map[string]any{"content": "text"}, nil) + "data: [DONE]\n\n",
		"length":                   chatChunk(map[string]any{"content": "text"}, "length") + "data: [DONE]\n\n",
		"foreign-model":            strings.ReplaceAll(text, `"model":"gpt-5"`, `"model":"foreign"`),
		"two-choices":              strings.Replace(text, `"index":0`, `"index":1`, 1),
		"named-responses-event":    "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n",
		"malformed":                "data: not-json\n\n",
		"duplicate-field":          "data: {\"id\":\"one\",\"id\":\"two\"}\n\n",
		"provider-error":           "data: {\"error\":{\"message\":\"" + syntheticProviderKey + "\"}}\n\n",
		"secret-text":              chatTextStream(syntheticProviderKey),
		"secret-split":             chatChunk(map[string]any{"content": syntheticProviderKey[:12]}, nil) + chatChunk(map[string]any{"content": syntheticProviderKey[12:]}, nil) + chatChunk(map[string]any{}, "stop") + "data: [DONE]\n\n",
		"trailing-chunk":           text + chatChunk(map[string]any{"content": "after done"}, nil),
		"trailing-partial-frame":   text + "data: ",
		"tool-no-call":             chatChunk(map[string]any{}, "tool_calls") + "data: [DONE]\n\n",
		"tool-unadvertised":        strings.ReplaceAll(chatToolStream(), "mcp__report__render", "foreign_tool"),
		"tool-no-type":             strings.Replace(chatToolStream(), `,"type":"function"`, "", 1),
		"tool-truncated-arguments": strings.Replace(chatToolStream(), `\"produce\"}`, `\"produce\"`, 1),
	}
	for name, wire := range cases {
		t.Run(name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			op := &operation{controller: http.NewResponseController(recorder)}
			err := forwardChatSSE(recorder, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, chatToolBody(false), syntheticProviderKey, "synthetic-capability")
			if err == nil || strings.Contains(recorder.Body.String(), "data: [DONE]") || strings.Contains(recorder.Body.String(), syntheticProviderKey) {
				t.Fatal("invalid chat stream completed or exposed a secret", err)
			}
		})
	}
}

func TestChatStreamCancellationAndDeadlineInterruptActualUpstream(t *testing.T) {
	for _, cause := range []string{"cancel", "deadline"} {
		t.Run(cause, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			deadline := time.Duration(0)
			if cause == "deadline" {
				deadline = 400 * time.Millisecond
			}
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, chatChunk(map[string]any{"role": "assistant", "content": "unfinished"}, nil))
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(stopped)
			}, deadline, ProtocolChatCompletions)
			response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			<-started
			if cause == "cancel" {
				if _, err = f.catalog.CancelSandbox(t.Context(), f.permit.Run.Address()); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("chat authority stop did not interrupt the actual upstream socket")
			}
			body, err := io.ReadAll(response.Body)
			if err == nil || bytes.Contains(body, []byte("[DONE]")) {
				t.Fatal("interrupted chat stream was reported complete")
			}
		})
	}
}

func TestChatFailureConsumesAllowanceWithoutAutomaticRetry(t *testing.T) {
	for _, kind := range []string{"truncated", "oversized", "provider-error"} {
		t.Run(kind, func(t *testing.T) {
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch kind {
				case "truncated":
					_, _ = io.WriteString(w, chatChunk(map[string]any{"content": "unfinished"}, nil))
				case "oversized":
					_, _ = io.WriteString(w, chatTextStream(strings.Repeat("x", 4096)))
				case "provider-error":
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = fmt.Fprint(w, syntheticProviderKey)
				}
			}, 0, ProtocolChatCompletions)
			f.profile.MaxRequests = 1
			if kind == "oversized" {
				f.profile.PerRequestOutputBytes = 512
			}
			f.restartGateway(nil)
			response, _ := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
			if response != nil {
				raw, _ := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if bytes.Contains(raw, []byte(syntheticProviderKey)) || bytes.Contains(raw, []byte("[DONE]")) {
					t.Fatal("failed chat request completed or exposed a provider secret")
				}
			}
			response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
			closeResponse(t, response, err, http.StatusTooManyRequests)
			if f.requests.Load() != 1 {
				t.Fatal("failed chat request was replayed or refunded")
			}
		})
	}
}
