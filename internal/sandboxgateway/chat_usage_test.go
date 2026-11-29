package sandboxgateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func chatUsageStream(usage map[string]any) string {
	chunk := map[string]any{"id": "chatcmpl-synthetic", "object": "chat.completion.chunk", "created": 1,
		"model": "gpt-5", "choices": []any{}, "usage": usage}
	raw, _ := json.Marshal(chunk)
	return strings.Replace(chatTextStream("synthetic text"), "data: [DONE]\n\n", "data: "+string(raw)+"\n\ndata: [DONE]\n\n", 1)
}

func boundedChatRequest(t *testing.T, field string, allowance int) []byte {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(chatBody(), &body); err != nil {
		t.Fatal(err)
	}
	delete(body, "max_completion_tokens")
	body[field] = allowance
	raw, _ := json.Marshal(body)
	return raw
}

func TestChatUsageRespectsActualRequestAllowance(t *testing.T) {
	for _, field := range []string{"max_tokens", "max_completion_tokens"} {
		t.Run(field, func(t *testing.T) {
			request := boundedChatRequest(t, field, 32)
			for _, name := range []string{"exact-limit", "zero", "no-usage", "over-request", "bad-total", "missing-total", "fraction", "huge-prompt", "output-details", "prompt-details"} {
				t.Run(name, func(t *testing.T) {
					usage := map[string]any{"prompt_tokens": 100, "completion_tokens": 32, "total_tokens": 132}
					valid := name == "exact-limit" || name == "zero" || name == "no-usage"
					switch name {
					case "zero":
						usage = map[string]any{"prompt_tokens": 0, "completion_tokens": 0, "total_tokens": 0}
					case "over-request":
						usage["completion_tokens"], usage["total_tokens"] = 33, 133
					case "bad-total":
						usage["total_tokens"] = 133
					case "missing-total":
						delete(usage, "total_tokens")
					case "fraction":
						usage["completion_tokens"] = 1.5
					case "huge-prompt":
						usage["prompt_tokens"] = json.Number("9007199254740993")
					case "output-details":
						usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": 33}
					case "prompt-details":
						usage["prompt_tokens_details"] = map[string]any{"cached_tokens": 101}
					}
					wire := chatUsageStream(usage)
					if name == "no-usage" {
						wire = strings.Replace(chatTextStream("synthetic text"), `"object":"chat.completion.chunk"`, `"object":"chat.completion.chunk","usage":null`, 1)
					}
					r := httptest.NewRecorder()
					op := &operation{controller: http.NewResponseController(r)}
					err := forwardChatSSE(r, op, strings.NewReader(wire), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, request, syntheticProviderKey, "synthetic-capability")
					completed := bytes.Contains(r.Body.Bytes(), []byte("data: [DONE]"))
					if valid && (err != nil || !completed) || !valid && (err == nil || completed) {
						t.Fatal("response usage ignored the narrower request allowance or counter consistency", err, completed)
					}
				})
			}
		})
	}
}

func TestChatDocumentedTokenBreakdownsAreBounded(t *testing.T) {
	// Document-derived metadata, not a live-provider capture:
	// https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events
	usage := map[string]any{"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110,
		"prompt_tokens_details":     map[string]any{"cached_tokens": 20, "cache_write_tokens": 10, "audio_tokens": 0, "image_tokens": 0, "text_tokens": 100},
		"completion_tokens_details": map[string]any{"reasoning_tokens": 2, "audio_tokens": 0, "accepted_prediction_tokens": 4, "rejected_prediction_tokens": 1, "text_tokens": 8}}
	r := httptest.NewRecorder()
	op := &operation{controller: http.NewResponseController(r)}
	if err := forwardChatSSE(r, op, strings.NewReader(chatUsageStream(usage)), Profile{Model: "gpt-5", MaxOutputTokens: 1024, PerRequestOutputBytes: 64 << 10}, chatBody(), syntheticProviderKey, "synthetic-capability"); err != nil || !strings.Contains(r.Body.String(), "[DONE]") {
		t.Fatal("documented overlapping token breakdowns were rejected", err)
	}
}

func TestChatHTTPUsageViolationConsumesAttemptWithoutCompletion(t *testing.T) {
	f := setupProtocol(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chatUsageStream(map[string]any{"prompt_tokens": 100, "completion_tokens": 1025, "total_tokens": 1125}))
	}, 0, ProtocolChatCompletions)
	f.profile.MaxRequests = 1
	f.restartGateway(nil)
	r, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
	if r != nil {
		raw, readErr := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if r.StatusCode == http.StatusOK && readErr == nil || bytes.Contains(raw, []byte("[DONE]")) || bytes.Contains(raw, []byte(`"finish_reason":"stop"`)) {
			t.Fatal("over-budget usage reached a successful terminal")
		}
	} else if err == nil {
		t.Fatal("invalid upstream completed without a response or error")
	}
	f.restartGateway(nil)
	r, err = f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, chatBody())
	closeResponse(t, r, err, http.StatusTooManyRequests)
	if f.requests.Load() != 1 {
		t.Fatal("failed usage caused a replay or reopened the persistent allowance")
	}
}
