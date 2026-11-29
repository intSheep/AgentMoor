package sandboxgateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"testing"
)

func nativeDerivedReasoningNull(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/codex-code-reasoning-null.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Kind       string         `json:"fixture_kind"`
		Version    string         `json:"runtime_version"`
		Request    map[string]any `json:"request"`
		Provenance struct {
			Original string `json:"original_request_sha256"`
		} `json:"provenance"`
	}
	if err = json.Unmarshal(raw, &fixture); err != nil || fixture.Kind != "native-derived-synthetic" || fixture.Version != "0.171.0-alpha.13" || !digestPattern.MatchString(fixture.Provenance.Original) {
		t.Fatal("missing captured reasoning provenance", err)
	}
	return fixture.Request
}

func TestResponsesReasoningContentNullPreservesNativeHistory(t *testing.T) {
	for _, shape := range []string{"captured-null", "omitted", "empty-array", "text-array"} {
		t.Run(shape, func(t *testing.T) {
			body := nativeDerivedReasoningNull(t)
			reason := body["input"].([]any)[1].(map[string]any)
			switch shape {
			case "omitted":
				delete(reason, "content")
			case "empty-array":
				reason["content"] = []any{}
			case "text-array":
				reason["content"] = []any{map[string]any{"type": "reasoning_text", "text": "Synthetic retained reasoning"}}
			}
			raw, _ := json.Marshal(body)
			f := setup(t, nil, 0)
			response, err := f.request(http.MethodPost, "/v1/responses", f.permit.Capabilities.Model, raw)
			closeResponse(t, response, err, http.StatusOK)
			f.seenMu.Lock()
			defer f.seenMu.Unlock()
			if len(f.seen) != 1 {
				t.Fatal("native reasoning history did not reach upstream")
			}
			want, _ := json.Marshal(body["input"])
			got, _ := json.Marshal(f.seen[0]["input"])
			if !bytes.Equal(want, got) || f.seen[0]["store"] != false || f.seen[0]["max_output_tokens"] != float64(1024) {
				t.Fatal("reasoning history or trusted model constraints changed")
			}
		})
	}
}

func TestResponsesReasoningNullRejectsUnsupportedHistory(t *testing.T) {
	f := setup(t, nil, 0)
	changes := map[string]func(map[string]any, map[string]any){
		"summary-null":     func(_ map[string]any, r map[string]any) { r["summary"] = nil },
		"content-string":   func(_ map[string]any, r map[string]any) { r["content"] = "unsupported" },
		"content-object":   func(_ map[string]any, r map[string]any) { r["content"] = map[string]any{} },
		"content-number":   func(_ map[string]any, r map[string]any) { r["content"] = 0 },
		"content-bool":     func(_ map[string]any, r map[string]any) { r["content"] = false },
		"unknown-field":    func(_ map[string]any, r map[string]any) { r["foreign"] = true },
		"empty-encrypted":  func(_ map[string]any, r map[string]any) { r["encrypted_content"] = "" },
		"null-encrypted":   func(_ map[string]any, r map[string]any) { r["encrypted_content"] = nil },
		"number-encrypted": func(_ map[string]any, r map[string]any) { r["encrypted_content"] = 1 },
		"bare-reference": func(_ map[string]any, r map[string]any) {
			delete(r, "encrypted_content")
			delete(r, "summary")
			delete(r, "content")
		},
		"wrong-summary-part": func(_ map[string]any, r map[string]any) {
			r["summary"] = []any{map[string]any{"type": "reasoning_text", "text": "Synthetic summary"}}
		},
		"wrong-content-part": func(_ map[string]any, r map[string]any) {
			r["content"] = []any{map[string]any{"type": "summary_text", "text": "Synthetic raw content"}}
		},
		"foreign-model": func(b map[string]any, _ map[string]any) { b["model"] = "foreign" },
		"over-budget":   func(b map[string]any, _ map[string]any) { b["max_output_tokens"] = 1025 },
		"storage":       func(b map[string]any, _ map[string]any) { b["store"] = true },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			body := nativeDerivedReasoningNull(t)
			change(body, body["input"].([]any)[1].(map[string]any))
			raw, _ := json.Marshal(body)
			response, err := f.request(http.MethodPost, "/v1/responses", f.permit.Capabilities.Model, raw)
			closeResponse(t, response, err, http.StatusBadRequest)
		})
	}
	if f.requests.Load() != 0 {
		t.Fatal("unsupported native history reached upstream")
	}
}
