package sandboxgateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// This replay is derived from official response schemas, not a live provider or
// native capture. Native-derived wire remains separately identified in testdata.
func documentedMetadata(t *testing.T, protocol string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/standard-response-metadata.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind       string                     `json:"fixture_kind"`
		Provenance struct{ Sources []string } `json:"provenance"`
		Captures   []struct {
			Protocol string `json:"protocol"`
			SSE      string `json:"sse"`
		} `json:"captures"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Kind != "doc-derived-synthetic" || len(fixture.Provenance.Sources) != 2 || len(fixture.Captures) != 2 {
		t.Fatal("missing documented synthetic response provenance", err)
	}
	for _, row := range fixture.Captures {
		if row.Protocol == protocol {
			return row.SSE
		}
	}
	t.Fatal("missing documented response protocol")
	return ""
}

func rewriteMetadataFrame(t *testing.T, wire, event string, change func(map[string]any)) string {
	t.Helper()
	frames := strings.Split(strings.TrimSuffix(wire, "\n\n"), "\n\n")
	prefix := "data: "
	if event != "" {
		prefix = "event: " + event + "\ndata: "
	}
	for i, frame := range frames {
		if !strings.HasPrefix(frame, prefix) {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(frame, prefix)), &m); err != nil {
			t.Fatal(err)
		}
		change(m)
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		frames[i] = prefix + string(raw)
	}
	return strings.Join(frames, "\n\n") + "\n\n"
}

func TestDocumentedResponseMetadataThroughRealHTTPSGateway(t *testing.T) {
	for _, protocol := range []string{ProtocolGenerateContent, ProtocolMessages} {
		t.Run(string(protocol), func(t *testing.T) {
			wire := documentedMetadata(t, protocol)
			f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, wire)
			}, 0, protocol)
			path, body := messagesPath, messagesBody(false)
			if protocol == ProtocolGenerateContent {
				path, body = generatePathFixture, generateBody(false)
			}
			response, err := f.request(http.MethodPost, path, f.permit.Capabilities.Model, body)
			raw := closeResponse(t, response, err, http.StatusOK)
			if !bytes.Equal(raw, []byte(wire)) || f.requests.Load() != 1 {
				t.Fatal("documented metadata was lost or converted")
			}
		})
	}
}

func TestGenerateDocumentedMetadataRejectsMalformedBlockedSecretAndOverbudget(t *testing.T) {
	good := documentedMetadata(t, ProtocolGenerateContent)
	cases := map[string]func(map[string]any){
		"response-id-type":     func(m map[string]any) { m["responseId"] = 1 },
		"response-id-size":     func(m map[string]any) { m["responseId"] = strings.Repeat("a", 257) },
		"response-id-secret":   func(m map[string]any) { m["responseId"] = syntheticProviderKey },
		"unknown-top-field":    func(m map[string]any) { m["groundingMetadata"] = map[string]any{} },
		"blocked-prompt":       func(m map[string]any) { m["promptFeedback"] = map[string]any{"blockReason": "SAFETY"} },
		"unknown-usage":        func(m map[string]any) { m["usageMetadata"].(map[string]any)["foreign"] = 0 },
		"fractional-cache":     func(m map[string]any) { m["usageMetadata"].(map[string]any)["cachedContentTokenCount"] = 0.5 },
		"negative-tool":        func(m map[string]any) { m["usageMetadata"].(map[string]any)["toolUsePromptTokenCount"] = -1 },
		"oversized-prompt":     func(m map[string]any) { m["usageMetadata"].(map[string]any)["promptTokenCount"] = (1 << 53) + 1 },
		"cache-exceeds-prompt": func(m map[string]any) { m["usageMetadata"].(map[string]any)["cachedContentTokenCount"] = 101 },
		"thoughts-disabled": func(m map[string]any) {
			u := m["usageMetadata"].(map[string]any)
			u["thoughtsTokenCount"], u["totalTokenCount"] = 1, 111
		},
		"total-includes-tool": func(m map[string]any) { m["usageMetadata"].(map[string]any)["toolUsePromptTokenCount"] = 1 },
		"output-overbudget": func(m map[string]any) {
			u := m["usageMetadata"].(map[string]any)
			u["candidatesTokenCount"], u["totalTokenCount"] = 1025, 1125
		},
		"details-total": func(m map[string]any) {
			m["usageMetadata"].(map[string]any)["promptTokensDetails"].([]any)[0].(map[string]any)["tokenCount"] = 99
		},
		"details-duplicate": func(m map[string]any) {
			u := m["usageMetadata"].(map[string]any)
			u["promptTokensDetails"] = []any{map[string]any{"modality": "TEXT", "tokenCount": 50}, map[string]any{"modality": "TEXT", "tokenCount": 50}}
		},
		"details-unknown": func(m map[string]any) {
			m["usageMetadata"].(map[string]any)["promptTokensDetails"].([]any)[0].(map[string]any)["modality"] = "FOREIGN"
		},
		"details-secret": func(m map[string]any) {
			m["usageMetadata"].(map[string]any)["promptTokensDetails"].([]any)[0].(map[string]any)["modality"] = syntheticProviderKey
		},
		"blocked-candidate": func(m map[string]any) {
			m["candidates"].([]any)[0].(map[string]any)["safetyRatings"].([]any)[0].(map[string]any)["blocked"] = true
		},
		"blocked-type": func(m map[string]any) {
			m["candidates"].([]any)[0].(map[string]any)["safetyRatings"].([]any)[0].(map[string]any)["blocked"] = "false"
		},
		"probability-unknown": func(m map[string]any) {
			m["candidates"].([]any)[0].(map[string]any)["safetyRatings"].([]any)[0].(map[string]any)["probability"] = "FOREIGN"
		},
		"safety-duplicate": func(m map[string]any) {
			c := m["candidates"].([]any)[0].(map[string]any)
			ratings := c["safetyRatings"].([]any)
			c["safetyRatings"] = append(ratings, ratings[0])
		},
		"safety-unknown-field": func(m map[string]any) {
			m["candidates"].([]any)[0].(map[string]any)["safetyRatings"].([]any)[0].(map[string]any)["resource"] = "https://foreign.invalid"
		},
		"non-stop": func(m map[string]any) { m["candidates"].([]any)[0].(map[string]any)["finishReason"] = "SAFETY" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			wire := rewriteMetadataFrame(t, good, "", change)
			checkMetadataStream(t, ProtocolGenerateContent, wire, false)
		})
	}
	for name, wire := range map[string]string{"unfinished-frame": strings.TrimSuffix(good, "\n"), "after-stop": good + good} {
		t.Run(name, func(t *testing.T) { checkMetadataStream(t, ProtocolGenerateContent, wire, false) })
	}
}

func TestGenerateDocumentedUsageCountsAreConsistentAcrossChunks(t *testing.T) {
	good := documentedMetadata(t, ProtocolGenerateContent)
	good = rewriteMetadataFrame(t, good, "", func(m map[string]any) {
		u := m["usageMetadata"].(map[string]any)
		u["cachedContentTokenCount"], u["toolUsePromptTokenCount"], u["totalTokenCount"] = 30, 5, 115
		u["cacheTokensDetails"] = []any{map[string]any{"modality": "TEXT", "tokenCount": 30}}
		u["toolUsePromptTokensDetails"] = []any{map[string]any{"modality": "TEXT", "tokenCount": 5}}
	})
	partial := rewriteMetadataFrame(t, good, "", func(m map[string]any) { delete(m["candidates"].([]any)[0].(map[string]any), "finishReason") })
	checkMetadataStream(t, ProtocolGenerateContent, partial+good, true)
	for name, change := range map[string]func(map[string]any){
		"response-id-changed": func(m map[string]any) { m["responseId"] = "foreign-response" },
		"output-count-decreased": func(m map[string]any) {
			u := m["usageMetadata"].(map[string]any)
			u["candidatesTokenCount"], u["totalTokenCount"] = 9, 114
			u["candidatesTokensDetails"] = []any{map[string]any{"modality": "TEXT", "tokenCount": 9}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			checkMetadataStream(t, ProtocolGenerateContent, partial+rewriteMetadataFrame(t, good, "", change), false)
		})
	}
}

func TestMessagesDocumentedPingAndUsageRemainBoundedAndTerminal(t *testing.T) {
	good := documentedMetadata(t, ProtocolMessages)
	checkMetadataStream(t, ProtocolMessages, good, true)
	// Anthropic's input_tokens excludes cache counts; these are not a subset of it.
	cached := rewriteMetadataFrame(t, good, "message_start", func(m map[string]any) {
		u := m["message"].(map[string]any)["usage"].(map[string]any)
		u["cache_creation_input_tokens"], u["cache_read_input_tokens"] = 150, 200
	})
	cached = rewriteMetadataFrame(t, cached, "message_delta", func(m map[string]any) {
		u := m["usage"].(map[string]any)
		u["cache_creation_input_tokens"], u["cache_read_input_tokens"] = 150, 200
	})
	checkMetadataStream(t, ProtocolMessages, cached, true)
	cases := map[string]struct {
		event  string
		change func(map[string]any)
	}{
		"ping-payload": {"ping", func(m map[string]any) { m["text"] = "unexpected" }},
		"ping-secret":  {"ping", func(m map[string]any) { m["text"] = syntheticProviderKey }},
		"ping-type":    {"ping", func(m map[string]any) { m["type"] = "message_stop" }},
		"cache-negative": {"message_start", func(m map[string]any) {
			m["message"].(map[string]any)["usage"].(map[string]any)["cache_read_input_tokens"] = -1
		}},
		"cache-fractional": {"message_start", func(m map[string]any) {
			m["message"].(map[string]any)["usage"].(map[string]any)["cache_creation_input_tokens"] = 0.5
		}},
		"cache-too-large": {"message_start", func(m map[string]any) {
			m["message"].(map[string]any)["usage"].(map[string]any)["cache_creation_input_tokens"] = (1 << 53) + 1
		}},
		"cache-secret":      {"message_delta", func(m map[string]any) { m["usage"].(map[string]any)["cache_read_input_tokens"] = syntheticProviderKey }},
		"input-decreased":   {"message_delta", func(m map[string]any) { m["usage"].(map[string]any)["input_tokens"] = 99 }},
		"output-overbudget": {"message_delta", func(m map[string]any) { m["usage"].(map[string]any)["output_tokens"] = 1025 }},
		"server-tool-executed": {"message_delta", func(m map[string]any) {
			m["usage"].(map[string]any)["server_tool_use"] = map[string]any{"web_search_requests": 1}
		}},
		"unknown-server-tool": {"message_delta", func(m map[string]any) { m["usage"].(map[string]any)["server_tool_use"] = map[string]any{"foreign": 0} }},
		"unknown-usage":       {"message_delta", func(m map[string]any) { m["usage"].(map[string]any)["foreign"] = 0 }},
		"non-success":         {"message_delta", func(m map[string]any) { m["delta"].(map[string]any)["stop_reason"] = "max_tokens" }},
	}
	for name, test := range cases {
		t.Run(name, func(t *testing.T) {
			checkMetadataStream(t, ProtocolMessages, rewriteMetadataFrame(t, good, test.event, test.change), false)
		})
	}
	for name, wire := range map[string]string{
		"no-stop":         strings.TrimSuffix(good, messagesEvent("message_stop", map[string]any{})),
		"after-stop":      good + messagesEvent("ping", map[string]any{}),
		"only-ping":       messagesEvent("ping", map[string]any{}),
		"cache-decreased": rewriteMetadataFrame(t, cached, "message_delta", func(m map[string]any) { m["usage"].(map[string]any)["cache_read_input_tokens"] = 199 }),
	} {
		t.Run(name, func(t *testing.T) { checkMetadataStream(t, ProtocolMessages, wire, false) })
	}
}

func checkMetadataStream(t *testing.T, protocol string, wire string, success bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	op := &operation{controller: http.NewResponseController(recorder)}
	p := Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}
	var err error
	terminal := []byte("event: message_stop\n")
	if protocol == ProtocolGenerateContent {
		err = forwardGenerateSSE(recorder, op, strings.NewReader(wire), p, generateBody(false), syntheticProviderKey, "synthetic-capability")
		terminal = []byte(`"finishReason":"STOP"`)
	} else {
		err = forwardMessagesSSE(recorder, op, strings.NewReader(wire), p, messagesBody(false), syntheticProviderKey, "synthetic-capability")
	}
	if success {
		if err != nil || !bytes.Equal(recorder.Body.Bytes(), []byte(wire)) {
			t.Fatal("documented synthetic metadata replay failed", err)
		}
	} else if err == nil || bytes.Contains(recorder.Body.Bytes(), terminal) {
		t.Fatal("invalid metadata reached native success", err)
	}
}
