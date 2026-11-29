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

	"github.com/intSheep/AgentMoor/internal/httptrace"
)

const generatePathFixture = "/v1beta/models/gpt-5:streamGenerateContent?alt=sse"

func generateBody(history bool) []byte {
	m := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Synthetic prompt"}}}},
		"systemInstruction": map[string]any{"role": "user", "parts": []any{map[string]any{"text": "Synthetic system"}}},
		"generationConfig":  map[string]any{"temperature": 1, "topP": 0.95, "topK": 64, "maxOutputTokens": 1024, "thinkingConfig": map[string]any{"thinkingBudget": 0, "includeThoughts": false}},
		"tools":             []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "local_render", "description": "Synthetic local function", "parametersJsonSchema": map[string]any{"type": "object", "properties": map[string]any{"operation": map[string]any{"type": "string"}}, "additionalProperties": false}}}}}}
	if history {
		m["contents"] = append(m["contents"].([]any), map[string]any{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"id": "call_previous", "name": "local_render", "args": map[string]any{"operation": "produce"}}, "thoughtSignature": "skip_thought_signature_validator"}}},
			map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"id": "call_previous", "name": "local_render", "response": map[string]any{"output": "written"}}}}})
	}
	raw, _ := json.Marshal(m)
	return raw
}

func generateChunk(parts []any, finish string) string {
	candidate := map[string]any{"index": 0, "content": map[string]any{"role": "model", "parts": parts}}
	m := map[string]any{"candidates": []any{candidate}, "modelVersion": "gpt-5"}
	if finish != "" {
		candidate["finishReason"] = finish
		m["usageMetadata"] = map[string]any{"promptTokenCount": 100, "candidatesTokenCount": 10, "totalTokenCount": 110}
	}
	raw, _ := json.Marshal(m)
	return "data: " + string(raw) + "\n\n"
}

func generateTextStream(text string) string {
	return generateChunk([]any{map[string]any{"text": text}}, "STOP")
}

func generateToolStream() string {
	return generateChunk([]any{map[string]any{"functionCall": map[string]any{"id": "call_new", "name": "local_render", "args": map[string]any{"operation": "produce"}}}}, "STOP")
}

func TestGenerateDerivedFixedGeminiBoundedFileSkillRestoreAndErrorWire(t *testing.T) {
	raw, err := os.ReadFile("testdata/gemini-wire.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version  string `json:"runtime_version"`
		Kind     string `json:"fixture_kind"`
		Captures []struct {
			Body json.RawMessage `json:"body"`
			SSE  string          `json:"derived_sse"`
		} `json:"captures"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Version != "0.70.0" || fixture.Kind != "derived" || len(fixture.Captures) != 17 {
		t.Fatal("incomplete derived native Gemini fixture", err)
	}
	for i, row := range fixture.Captures {
		p := Profile{Model: "gemini-2.5-flash", MaxOutputTokens: 2048, PerRequestOutputBytes: 64 << 10}
		body, err := validateGenerateRequest(row.Body, p, "unused-cache-key")
		if err != nil {
			t.Fatalf("native-derived request %d rejected: %v", i, err)
		}
		recorder := httptest.NewRecorder()
		op := &operation{controller: http.NewResponseController(recorder)}
		if err := forwardGenerateSSE(recorder, op, strings.NewReader(row.SSE), p, body, syntheticProviderKey, "synthetic-capability"); err != nil {
			t.Fatalf("derived native-consumed response %d rejected: %v", i, err)
		}
		if !bytes.Contains(recorder.Body.Bytes(), []byte(`"finishReason": "STOP"`)) {
			t.Fatal("native GenerateContent termination lost")
		}
		if i == 16 && !bytes.Contains(body, []byte(`"error":`)) {
			t.Fatal("real native tool error input was discarded")
		}
	}
}

func TestGenerateHTTPUsesFixedModelPathAndTrustedHeaderOnly(t *testing.T) {
	f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != generatePathFixture || r.Header.Get("X-Goog-Api-Client") != "" || len(r.Header.Values("X-Goog-Api-Key")) != 1 {
			t.Error("native query or transport header leaked")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, generateToolStream())
	}, 0, ProtocolGenerateContent)
	for _, body := range [][]byte{generateBody(false), generateBody(true)} {
		response, err := f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, body)
		raw := closeResponse(t, response, err, http.StatusOK)
		if !bytes.Contains(raw, []byte(`"functionCall"`)) || bytes.Contains(raw, []byte("event:")) || bytes.Contains(raw, []byte("[DONE]")) {
			t.Fatal("GenerateContent was converted to another protocol")
		}
	}
	response, err := f.request(http.MethodGet, "/input", f.permit.Capabilities.Input, nil)
	closeResponse(t, response, err, http.StatusOK)
	f.seenMu.Lock()
	defer f.seenMu.Unlock()
	if len(f.seen) != 2 || f.seen[0]["model"] != nil || f.seen[0]["contents"] == nil {
		t.Fatal("profile model became guest body routing")
	}
}

func TestGenerateRejectsOtherModelPathQueryAndCredentialsBeforeUpstream(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolGenerateContent)
	for _, path := range []string{"/v1beta/models/gpt-5:streamGenerateContent", "/v1beta/models/gpt-5:streamGenerateContent?", "/v1beta/models/gpt-5:countTokens?alt=sse", "/v1beta/models/gpt-5:generateContent?alt=sse", "/v1beta/models/gpt-5:streamGenerateContent?alt=sse&key=foreign", "/v1beta/models/gpt-5:streamGenerateContent?alt=sse&alt=sse", "/v1beta/models/gpt-5:streamGenerateContent?%61lt=sse", "/v1beta/models/gpt-5:streamGenerateContent?alt=%73se", "/v1beta/models/gpt/5:streamGenerateContent?alt=sse", "/v1beta/models/gpt%2D5:streamGenerateContent?alt=sse"} {
		response, err := f.request(http.MethodPost, path, f.permit.Capabilities.Model, generateBody(false))
		closeResponse(t, response, err, http.StatusNotFound)
	}
	response, err := f.request(http.MethodPost, "/v1beta/models/foreign:streamGenerateContent?alt=sse", f.permit.Capabilities.Model, generateBody(false))
	closeResponse(t, response, err, http.StatusForbidden)
	for _, kind := range []string{"missing", "duplicate", "comma", "bearer-only", "dual", "empty-bearer", "api-key", "proxy-auth", "cookie", "iam-auth", "input-purpose", "unknown-header"} {
		t.Run(kind, func(t *testing.T) {
			r, _ := http.NewRequest(http.MethodPost, f.server.URL+generatePathFixture, bytes.NewReader(generateBody(false)))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Goog-Api-Key", f.permit.Capabilities.Model)
			want := http.StatusUnauthorized
			switch kind {
			case "missing":
				r.Header.Del("X-Goog-Api-Key")
			case "duplicate":
				r.Header.Add("X-Goog-Api-Key", f.permit.Capabilities.Model)
			case "comma":
				r.Header.Set("X-Goog-Api-Key", f.permit.Capabilities.Model+","+f.permit.Capabilities.Model)
			case "bearer-only":
				r.Header.Del("X-Goog-Api-Key")
				r.Header.Set("Authorization", "Bearer "+f.permit.Capabilities.Model)
			case "dual":
				r.Header.Set("Authorization", "Bearer "+f.permit.Capabilities.Model)
			case "empty-bearer":
				r.Header.Set("Authorization", "")
			case "api-key":
				r.Header.Set("X-Api-Key", "foreign")
			case "proxy-auth":
				r.Header.Set("Proxy-Authorization", "foreign")
			case "cookie":
				r.Header.Set("Cookie", "foreign=1")
			case "iam-auth":
				r.Header.Set("X-Goog-Iam-Authorization-Token", "foreign")
			case "input-purpose":
				r.Header.Set("X-Goog-Api-Key", f.permit.Capabilities.Input)
			case "unknown-header":
				r.Header.Set("X-Goog-User-Project", "foreign-project")
				want = http.StatusBadRequest
			}
			response, err := f.server.Client().Do(r)
			closeResponse(t, response, err, want)
		})
	}
	if f.requests.Load() != 0 {
		t.Fatal("invalid native routing/authentication reached upstream")
	}
	// A capability from a different fixed protocol is not authority over this route.
	old := setup(t, nil, 0)
	r, _ := http.NewRequest(http.MethodPost, old.server.URL+generatePathFixture, bytes.NewReader(generateBody(false)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Goog-Api-Key", old.permit.Capabilities.Model)
	response, err = old.server.Client().Do(r)
	closeResponse(t, response, err, http.StatusForbidden)
	if old.requests.Load() != 0 {
		t.Fatal("Responses capability invoked GenerateContent")
	}
}

func TestGenerateRequestRejectsRemoteResourcesUnsafeConfigAndHistory(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolGenerateContent)
	changes := map[string]func(map[string]any){
		"body-model":     func(m map[string]any) { m["model"] = "foreign" },
		"cached-content": func(m map[string]any) { m["cachedContent"] = "cachedContents/foreign" },
		"remote-file": func(m map[string]any) {
			m["contents"] = []any{map[string]any{"role": "user", "parts": []any{map[string]any{"fileData": map[string]any{"fileUri": "https://foreign.invalid/file"}}}}}
		},
		"inline-media": func(m map[string]any) {
			m["contents"] = []any{map[string]any{"role": "user", "parts": []any{map[string]any{"inlineData": map[string]any{"data": "AAAA", "mimeType": "image/png"}}}}}
		},
		"server-tools": func(m map[string]any) { m["tools"] = []any{map[string]any{"googleSearch": map[string]any{}}} },
		"remote-schema": func(m map[string]any) {
			m["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)[0].(map[string]any)["parametersJsonSchema"] = map[string]any{"type": "object", "$ref": "https://foreign.invalid/schema"}
		},
		"unknown-generation": func(m map[string]any) {
			m["generationConfig"].(map[string]any)["responseMimeType"] = "application/json"
		},
		"candidate-count": func(m map[string]any) { m["generationConfig"].(map[string]any)["candidateCount"] = 2 },
		"tokens-omitted":  func(m map[string]any) { delete(m["generationConfig"].(map[string]any), "maxOutputTokens") },
		"tokens-overflow": func(m map[string]any) { m["generationConfig"].(map[string]any)["maxOutputTokens"] = 1025 },
		"tokens-fraction": func(m map[string]any) { m["generationConfig"].(map[string]any)["maxOutputTokens"] = 1.5 },
		"thinking-budget": func(m map[string]any) {
			m["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)["thinkingBudget"] = 8192
		},
		"thinking-included": func(m map[string]any) {
			m["generationConfig"].(map[string]any)["thinkingConfig"].(map[string]any)["includeThoughts"] = true
		},
		"thinking-omitted": func(m map[string]any) { delete(m["generationConfig"].(map[string]any), "thinkingConfig") },
		"foreign-result":   func(m map[string]any) { m["contents"] = m["contents"].([]any)[2:] },
		"unanswered-call":  func(m map[string]any) { m["contents"] = m["contents"].([]any)[:2] },
		"duplicate-call": func(m map[string]any) {
			m["contents"] = append(m["contents"].([]any), m["contents"].([]any)[1], m["contents"].([]any)[2])
		},
		"changed-result-name": func(m map[string]any) {
			m["contents"].([]any)[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)["name"] = "foreign"
		},
		"unadvertised-call": func(m map[string]any) { delete(m, "tools") },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			var m map[string]any
			_ = json.Unmarshal(generateBody(true), &m)
			change(m)
			raw, _ := json.Marshal(m)
			response, err := f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, raw)
			closeResponse(t, response, err, http.StatusBadRequest)
		})
	}
	response, err := f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, []byte(`{"contents":[],"contents":[]}`))
	closeResponse(t, response, err, http.StatusBadRequest)
	if f.requests.Load() != 0 {
		t.Fatal("unsupported GenerateContent resources reached provider")
	}
}

func TestGenerateNativeEmptyToolGroupRemainsTextOnly(t *testing.T) {
	// Fixed Gemini 0.70.0 emits this group when the deployment disables all
	// tools. It declares no functions; it must not authorize calls either way.
	var body map[string]any
	_ = json.Unmarshal(generateBody(false), &body)
	body["tools"] = []any{map[string]any{"functionDeclarations": []any{}}}
	raw, _ := json.Marshal(body)
	f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, generateTextStream("synthetic text answer"))
	}, 0, ProtocolGenerateContent)
	result, err := f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, raw)
	out := closeResponse(t, result, err, http.StatusOK)
	if !bytes.Contains(out, []byte("synthetic text answer")) || f.requests.Load() != 1 {
		t.Fatal("native empty declaration request never completed")
	}
	f.seenMu.Lock()
	upstream, _ := json.Marshal(f.seen[0])
	f.seenMu.Unlock()
	if !bytes.Equal(upstream, raw) {
		t.Fatal("empty native declaration group was rewritten")
	}
	profile := Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}
	recorder := httptest.NewRecorder()
	op := &operation{controller: http.NewResponseController(recorder)}
	if err := forwardGenerateSSE(recorder, op, strings.NewReader(generateToolStream()), profile, raw, syntheticProviderKey, "synthetic-capability"); err == nil || bytes.Contains(recorder.Body.Bytes(), []byte(`"finishReason":"STOP"`)) {
		t.Fatal("empty declarations authorized an upstream function call")
	}
	for name, invalid := range map[string]any{
		"missing-declarations": []any{map[string]any{}},
		"null-declarations":    []any{map[string]any{"functionDeclarations": nil}},
		"wrong-type":           []any{map[string]any{"functionDeclarations": ""}},
		"remote-tool":          []any{map[string]any{"functionDeclarations": []any{}, "googleSearch": map[string]any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			body["tools"] = invalid
			raw, _ := json.Marshal(body)
			if _, err := validateGenerateRequest(raw, profile, "unused"); err == nil {
				t.Fatal("malformed or remote empty tool group accepted")
			}
		})
	}
	_ = json.Unmarshal(generateBody(true), &body)
	body["tools"] = []any{map[string]any{"functionDeclarations": []any{}}}
	raw, _ = json.Marshal(body)
	if _, err := validateGenerateRequest(raw, profile, "unused"); err == nil {
		t.Fatal("empty declarations authorized historical function calls")
	}
}

func TestGenerateProfileAndBudgetRemainBoundAcrossRestart(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolGenerateContent)
	for name, change := range map[string]func(*Profile){"foreign-path": func(p *Profile) { p.UpstreamURL = strings.Replace(p.UpstreamURL, "gpt-5:", "foreign:", 1) }, "foreign-model": func(p *Profile) { p.Model = "foreign" }, "slash-model": func(p *Profile) { p.Model = "models/gpt-5" }, "colon-model": func(p *Profile) { p.Model = "gpt:5" }, "missing-query": func(p *Profile) { p.UpstreamURL = strings.Split(p.UpstreamURL, "?")[0] }, "unknown-query": func(p *Profile) { p.UpstreamURL += "&key=foreign" }, "old-protocol": func(p *Profile) { p.Protocol = "" }} {
		t.Run(name, func(t *testing.T) {
			p := f.profile
			change(&p)
			g, err := New(f.catalog, &Config{Profiles: []Profile{p}})
			if g != nil {
				g.Close()
			}
			if err == nil {
				t.Fatal("accepted incompatible fixed model route")
			}
		})
	}
	f.profile.MaxRequests = 1
	f.restartGateway(nil)
	response, err := f.request(http.MethodPost, "/v1beta/models/foreign:streamGenerateContent?alt=sse", f.permit.Capabilities.Model, generateBody(false))
	closeResponse(t, response, err, http.StatusForbidden)
	response, err = f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, generateBody(false))
	closeResponse(t, response, err, http.StatusOK)
	f.restartGateway(nil)
	response, err = f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, generateBody(false))
	closeResponse(t, response, err, http.StatusTooManyRequests)
	if f.requests.Load() != 1 {
		t.Fatal("restart or rejected model reset/spent allowance")
	}
}

func TestGenerateDynamicRouteDoesNotLogGuestModelOrCapability(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolGenerateContent)
	events := make(chan httptrace.Event, 2)
	f.gateway.requestLog = func(event httptrace.Event) { events <- event }
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/v1beta/models/" + f.permit.Capabilities.Model + ":streamGenerateContent?alt=sse", http.StatusForbidden},
		{generatePathFixture, http.StatusOK},
	} {
		response, err := f.request(http.MethodPost, tc.path, f.permit.Capabilities.Model, generateBody(false))
		closeResponse(t, response, err, tc.status)
	}
	logged := []httptrace.Event{<-events, <-events}
	for _, event := range logged {
		if event.Route != "POST /v1beta/models/{model}:streamGenerateContent" || event.CredentialSHA256 != "" {
			t.Fatal("unbounded route or credential fingerprint in telemetry")
		}
	}
	raw, _ := json.Marshal(logged)
	if bytes.Contains(raw, []byte(f.permit.Capabilities.Model)) || bytes.Contains(raw, []byte(syntheticProviderKey)) {
		t.Fatal("dynamic route retained credentials")
	}
	page := gatewayAuditPage(t, f)
	for _, event := range gatewayAuditAction(t, page, "model.reserved", 1) {
		gatewayAuditActor(t, event, "guest-capability", "model", "model-gateway")
	}
	gatewayAuditNoSensitiveFields(t, f, page)
}

func TestGenerateStrictSSERejectsUnfinishedUnsafeAndForeignStreams(t *testing.T) {
	good := generateTextStream("synthetic answer")
	tool := generateToolStream()
	unfinished := generateChunk([]any{map[string]any{"text": "partial"}}, "")
	for _, wire := range []string{good, tool, unfinished + good} {
		r := httptest.NewRecorder()
		op := &operation{controller: http.NewResponseController(r)}
		if err := forwardGenerateSSE(r, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, generateBody(true), syntheticProviderKey, "synthetic-capability"); err != nil {
			t.Fatal("valid GenerateContent stream rejected", err)
		}
	}
	cases := map[string]string{
		"no-stop": unfinished, "missing-frame-end": strings.TrimSuffix(good, "\n\n"), "trailing-data": good + good, "wrong-model": strings.ReplaceAll(good, "gpt-5", "foreign"), "blocked": strings.ReplaceAll(good, "STOP", "SAFETY"), "max-tokens": strings.ReplaceAll(good, "STOP", "MAX_TOKENS"), "wrong-index": strings.ReplaceAll(good, `"index":0`, `"index":1`), "unknown-provider-resource": strings.ReplaceAll(good, `"modelVersion":"gpt-5"`, `"modelVersion":"gpt-5","cachedContent":"foreign"`), "invalid-tool": strings.ReplaceAll(tool, "local_render", "foreign"), "history-id-reuse": strings.ReplaceAll(tool, "call_new", "call_previous"), "token-overflow": strings.ReplaceAll(good, `"candidatesTokenCount":10`, `"candidatesTokenCount":1025`), "bad-total": strings.ReplaceAll(good, `"totalTokenCount":110`, `"totalTokenCount":111`), "error": "data: {\"error\":{\"message\":\"" + syntheticProviderKey + "\"}}\n\n", "named-event": "event: message\n" + good, "done-sentinel": "data: [DONE]\n\n", "secret": generateTextStream(syntheticProviderKey), "split-secret": generateChunk([]any{map[string]any{"text": syntheticProviderKey[:20]}}, "") + generateTextStream(syntheticProviderKey[20:]), "duplicate-json": strings.ReplaceAll(good, `"modelVersion":"gpt-5"`, `"modelVersion":"gpt-5","modelVersion":"gpt-5"`),
	}
	for name, wire := range cases {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRecorder()
			op := &operation{controller: http.NewResponseController(r)}
			err := forwardGenerateSSE(r, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, generateBody(true), syntheticProviderKey, "synthetic-capability")
			if err == nil || bytes.Contains(r.Body.Bytes(), []byte(`"finishReason":"STOP"`)) {
				t.Fatal("invalid upstream reached successful native terminal", err)
			}
		})
	}
}

func TestGenerateFailureConsumesBudgetWithoutAutomaticReplay(t *testing.T) {
	for _, failure := range []string{"truncated", "oversized", "provider-error", "redirect"} {
		t.Run(failure, func(t *testing.T) {
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				switch failure {
				case "truncated":
					_, _ = io.WriteString(w, generateChunk([]any{map[string]any{"text": "unfinished"}}, ""))
				case "oversized":
					_, _ = io.WriteString(w, generateTextStream(strings.Repeat("x", 4096)))
				case "provider-error":
					w.WriteHeader(503)
					_, _ = fmt.Fprint(w, syntheticProviderKey)
				case "redirect":
					w.Header().Set("Location", "/foreign")
					w.WriteHeader(307)
				}
			}, 0, ProtocolGenerateContent)
			f.profile.MaxRequests = 1
			if failure == "oversized" {
				f.profile.PerRequestOutputBytes = 1024
			}
			f.restartGateway(nil)
			r, err := f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, generateBody(false))
			if r != nil {
				body, readErr := io.ReadAll(r.Body)
				_ = r.Body.Close()
				if bytes.Contains(body, []byte(syntheticProviderKey)) || bytes.Contains(body, []byte(`"finishReason":"STOP"`)) || r.StatusCode == 200 && readErr == nil {
					t.Fatal("failed stream reported success")
				}
			} else if err == nil {
				t.Fatal("failure returned no response/error")
			}
			f.restartGateway(nil)
			r, err = f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, generateBody(false))
			closeResponse(t, r, err, http.StatusTooManyRequests)
			if f.requests.Load() != 1 {
				t.Fatal("failed request replayed or budget reset")
			}
		})
	}
}

func TestGenerateRevocationAndOriginalDeadlineCloseActualUpstream(t *testing.T) {
	for _, cause := range []string{"cancel", "deadline"} {
		t.Run(cause, func(t *testing.T) {
			started, stopped := make(chan struct{}), make(chan struct{})
			deadline := time.Duration(0)
			if cause == "deadline" {
				deadline = 400 * time.Millisecond
			}
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, generateChunk([]any{map[string]any{"text": "unfinished"}}, ""))
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				close(stopped)
			}, deadline, ProtocolGenerateContent)
			r, err := f.request(http.MethodPost, generatePathFixture, f.permit.Capabilities.Model, generateBody(false))
			if err != nil {
				t.Fatal(err)
			}
			defer r.Body.Close()
			<-started
			if cause == "cancel" {
				if _, err := f.catalog.CancelSandbox(t.Context(), f.permit.Run.Address()); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-stopped:
			case <-time.After(2 * time.Second):
				t.Fatal("authority stop did not close actual upstream socket")
			}
			raw, err := io.ReadAll(r.Body)
			if err == nil || bytes.Contains(raw, []byte(`"finishReason":"STOP"`)) {
				t.Fatal("interrupted GenerateContent stream completed")
			}
		})
	}
}
