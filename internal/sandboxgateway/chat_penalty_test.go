package sandboxgateway

import (
	"bytes"
	"fmt"
	"net/http"
	"testing"
)

func chatPenaltyBody(field, literal string) []byte {
	return append([]byte(fmt.Sprintf("{%q:%s,", field, literal)), chatBody()[1:]...)
}

func TestChatNativePenaltiesOnlyAcceptExactNumericZero(t *testing.T) {
	profile := Profile{Model: "gpt-5", MaxOutputTokens: 1024}
	for _, field := range []string{"frequency_penalty", "presence_penalty"} {
		for _, literal := range []string{"0", "-0", "0.0", "-0.000", "0e12", "0E-12"} {
			t.Run(field+"/"+literal, func(t *testing.T) {
				if _, err := validateChatRequest(chatPenaltyBody(field, literal), profile, "owned-cache"); err != nil {
					t.Fatal("native numeric zero rejected", err)
				}
			})
		}
		for _, literal := range []string{"null", "true", "false", "\"0\"", "{}", "[]", "1", "-1", "0.01", "-0.01", "1e-99999", "-1e-99999", "1e99999", "NaN", "Infinity"} {
			t.Run(field+"/reject-"+literal, func(t *testing.T) {
				if _, err := validateChatRequest(chatPenaltyBody(field, literal), profile, "owned-cache"); err == nil {
					t.Fatal("nonzero or nonnumeric penalty accepted")
				}
			})
		}
	}
	if _, err := validateChatRequest(chatBody(), profile, "owned-cache"); err != nil {
		t.Fatal("previous request without penalties rejected", err)
	}
}

func TestChatZeroPenaltiesUseExistingAuthorityAndReachUpstreamUnchanged(t *testing.T) {
	f := setupProtocol(t, nil, 0, ProtocolChatCompletions)
	for _, raw := range [][]byte{
		chatPenaltyBody("frequency_penalty", "1e-99999"),
		append([]byte("{\"frequency_penalty\":0,\"frequency_penalty\":0,"), chatBody()[1:]...),
		chatPenaltyBody("unrecognized_penalty", "0"),
	} {
		response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, raw)
		closeResponse(t, response, err, http.StatusBadRequest)
	}
	if f.requests.Load() != 0 {
		t.Fatal("invalid penalty reached upstream")
	}
	raw := append([]byte("{\"frequency_penalty\":0,\"presence_penalty\":0,"), chatBody()[1:]...)
	response, err := f.request(http.MethodPost, chatPath, f.permit.Capabilities.Model, raw)
	stream := closeResponse(t, response, err, http.StatusOK)
	if !bytes.Contains(stream, []byte("data: [DONE]")) || bytes.Contains(stream, []byte(f.permit.Capabilities.Model)) || bytes.Contains(stream, []byte(syntheticProviderKey)) {
		t.Fatal("normal native completion or secret filtering changed")
	}
	f.seenMu.Lock()
	defer f.seenMu.Unlock()
	if len(f.seen) != 1 || f.seen[0]["frequency_penalty"] != float64(0) || f.seen[0]["presence_penalty"] != float64(0) || f.seen[0]["max_completion_tokens"] != float64(1024) || f.seen[0]["store"] != false {
		t.Fatal("zero fields or existing budget/storage constraints changed")
	}
}
