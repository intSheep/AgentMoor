package sandboxgateway

import (
	"io"
	"net/http"
)

const (
	ProtocolResponses       = "responses.v1"
	ProtocolChatCompletions = "chat-completions.v1"
	ProtocolMessages        = "messages.v1"
)

// A protocol controls only the fixed model wire format. Authority, transport,
// budgets, cancellation and deadlines remain shared by every protocol.
type modelProtocol struct {
	path            string
	validate        func([]byte, Profile, string) ([]byte, error)
	forward         func(http.ResponseWriter, *operation, io.Reader, Profile, []byte, string, string) error
	headers         func(http.Header) bool
	upstreamHeaders func(http.Header, string)
	allowBetaQuery  bool
}

var modelProtocols = map[string]modelProtocol{
	ProtocolResponses: {
		path: "/v1/responses", validate: validateRequest,
		forward: func(w http.ResponseWriter, op *operation, body io.Reader, p Profile, _ []byte, key, capability string) error {
			return forwardSSE(w, op, body, p.PerRequestOutputBytes, key, capability)
		},
	},
	ProtocolChatCompletions: {
		path: "/v1/chat/completions", validate: validateChatRequest,
		forward: forwardChatSSE,
	},
	ProtocolMessages: {
		path: "/v1/messages", validate: validateMessagesRequest, forward: forwardMessagesSSE,
		headers: messagesHeaders, upstreamHeaders: messagesUpstreamHeaders, allowBetaQuery: true,
	},
}

func (p modelProtocol) validQuery(raw string, force bool) bool {
	return !force && (raw == "" || p.allowBetaQuery && raw == "beta=true")
}

func modelRequestRoute(path, query string, force bool) bool {
	for _, p := range modelProtocols {
		if path == p.path && p.validQuery(query, force) {
			return true
		}
	}
	return false
}

func modelProtocolFor(name string) (modelProtocol, bool) {
	// Keep omitted protocol fields byte-compatible with historical Responses
	// profiles: normalization must not change a persisted budget fingerprint.
	if name == "" {
		name = ProtocolResponses
	}
	p, ok := modelProtocols[name]
	return p, ok
}

func modelRoute(path string) bool {
	for _, p := range modelProtocols {
		if path == p.path {
			return true
		}
	}
	return false
}
