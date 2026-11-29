package task

// ModelProtocol identifies the native wire format verified for an isolated
// runtime. It does not grant permission to execute outside a sandbox.
type ModelProtocol string

const (
	ModelResponses       ModelProtocol = "responses.v1"
	ModelChatCompletions ModelProtocol = "chat-completions.v1"
	ModelMessages        ModelProtocol = "messages.v1"
	ModelGenerateContent ModelProtocol = "generate-content.v1"
)

func (p ModelProtocol) Valid() bool {
	return p == ModelResponses || p == ModelChatCompletions || p == ModelMessages || p == ModelGenerateContent
}

// IsolatedRuntime is implemented only after the adapter's native file, Skill
// and model paths have been validated with the assigned isolation provider.
type IsolatedRuntime interface {
	IsolatedModelProtocol() ModelProtocol
}

// ModelConfig contains per-run delegated model access and image configuration.
// APIKey is a limited gateway capability, never a shared upstream provider key.
// This structure is local to the guest and is not part of the SaaS task wire.
type ModelConfig struct {
	Protocol                                 ModelProtocol
	BaseURL, APIKey, Model, CAFile, FileTool string
	MaxOutputTokens                          int
}
