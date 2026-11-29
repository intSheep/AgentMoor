package sandboxgateway

import (
	"io"
	"net/http"
)

const (
	ProtocolResponses       = "responses.v1"
	ProtocolChatCompletions = "chat-completions.v1"
	ProtocolMessages        = "messages.v1"
	ProtocolGenerateContent = "generate-content.v1"
)

// A protocol controls only the fixed model wire format. Authority, transport,
// budgets, cancellation and deadlines remain shared by every protocol.
type modelProtocol struct {
	path             string
	validate         func([]byte, Profile, string) ([]byte, error)
	forward          func(http.ResponseWriter, *operation, io.Reader, Profile, []byte, string, string) error
	headers          func(http.Header) bool
	upstreamHeaders  func(http.Header, string)
	allowBetaQuery   bool
	modelPath        func(string) (string, bool)
	matchPath        func(string) bool
	requiredQuery    string
	credentialHeader string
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
	ProtocolGenerateContent: {
		path: "/v1beta/models/{model}:streamGenerateContent", modelPath: generateModelPath, matchPath: generatePath,
		requiredQuery: "alt=sse", credentialHeader: "X-Goog-Api-Key",
		validate: validateGenerateRequest, forward: forwardGenerateSSE, upstreamHeaders: generateUpstreamHeaders,
		headers: generateHeaders,
	},
}

func (p modelProtocol) pathFor(model string) (string, bool) {
	if p.modelPath != nil {
		return p.modelPath(model)
	}
	return p.path, true
}

func (p modelProtocol) matchesPath(path string) bool {
	if p.matchPath != nil {
		return p.matchPath(path)
	}
	return p.path == path
}

func (p modelProtocol) validQuery(raw string, force bool) bool {
	if p.requiredQuery != "" {
		return !force && raw == p.requiredQuery
	}
	return !force && (raw == "" || p.allowBetaQuery && raw == "beta=true")
}

func modelRequestRoute(path, query string, force bool) bool {
	for _, p := range modelProtocols {
		if p.matchesPath(path) && p.validQuery(query, force) {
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
	_, ok := modelProtocolAtPath(path)
	return ok
}

func modelProtocolAtPath(path string) (modelProtocol, bool) {
	for _, p := range modelProtocols {
		if p.matchesPath(path) {
			return p, true
		}
	}
	return modelProtocol{}, false
}
