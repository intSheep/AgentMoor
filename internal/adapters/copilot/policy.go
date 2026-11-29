package copilot

import (
	"encoding/json"
	"fmt"
	"regexp"
)

var shortHash = regexp.MustCompile(`^[a-f0-9]{12}$`)
var fullHash = regexp.MustCompile(`^[a-f0-9]{64}$`)

// These are the fixed native reducer's restore inputs, not operator paths or
// executable configuration. Reject custom agent/instruction/remote overrides.
func systemMetadata(raw []byte) error {
	metadata, err := object(raw)
	if err != nil || onlyKeys(metadata, "variables") != nil {
		return fmt.Errorf("unsupported Copilot system metadata")
	}
	v, err := object(metadata["variables"])
	if err != nil || onlyKeys(v, "stablePromptPrefixArm", "gitCommitTrailer", "systemPromptRestoreV1") != nil || !boolField(v, "stablePromptPrefixArm", false) {
		return fmt.Errorf("unsupported Copilot prompt restore variables")
	}
	trailer, err := object(v["gitCommitTrailer"])
	if err != nil || onlyKeys(trailer, "sessionId", "clientName", "coauthorEnabled") != nil || string(trailer["sessionId"]) != "null" || equalField(trailer, "clientName", "github/cli") != nil || !boolField(trailer, "coauthorEnabled", true) {
		return fmt.Errorf("Copilot commit context changed")
	}
	restore, err := object(v["systemPromptRestoreV1"])
	if err != nil || onlyKeys(restore, "segments", "inputs", "compat") != nil {
		return fmt.Errorf("unsupported Copilot system restore shape")
	}
	compat, err := stringField(restore, "compat")
	if err != nil || !fullHash.MatchString(compat) {
		return fmt.Errorf("invalid Copilot system restore digest")
	}
	inputs, err := object(restore["inputs"])
	if err != nil || onlyKeys(inputs, "additionalInstructions", "coauthorEnabled", "customInstructions", "gitCommitTrailerInstructions", "githubMcpUserOverride", "hasCanvasRenderer", "hasContentExclusion", "hasInteractiveMode", "hasSystemNotifications", "hfmaxQuestionGuidance", "organizationCustomInstructions", "selectedAgentInstructions", "stablePromptPrefixArm", "subagentModelPreferences", "systemMessageContent", "systemMessageContentBlocks", "toolInstructions", "version") != nil {
		return fmt.Errorf("unsupported Copilot system restore inputs")
	}
	for _, key := range []string{"customInstructions", "hfmaxQuestionGuidance", "organizationCustomInstructions", "selectedAgentInstructions", "subagentModelPreferences", "systemMessageContent", "systemMessageContentBlocks", "toolInstructions"} {
		if equalField(inputs, key, "74234e98afe7") != nil {
			return fmt.Errorf("Copilot restored a custom instruction or agent override")
		}
	}
	for _, key := range []string{"githubMcpUserOverride", "hasCanvasRenderer", "hasContentExclusion", "hasInteractiveMode"} {
		if equalField(inputs, key, "fcbcf165908d") != nil {
			return fmt.Errorf("Copilot restored an unsupported context feature")
		}
	}
	if equalField(inputs, "stablePromptPrefixArm", "false") != nil {
		return fmt.Errorf("Copilot prompt prefix feature changed")
	}
	for _, key := range []string{"additionalInstructions", "coauthorEnabled", "gitCommitTrailerInstructions", "hasSystemNotifications", "version"} {
		s, err := stringField(inputs, key)
		if err != nil || !shortHash.MatchString(s) {
			return fmt.Errorf("invalid Copilot fixed prompt input digest")
		}
	}
	segments, err := array(restore["segments"])
	if err != nil {
		return err
	}
	names := []string{"customized_identity_preamble", "interaction_mode", "tone_and_style", "search_and_delegation", "tool_efficiency", "identity_task_instructions", "code_change_instructions", "dynamic_guidelines", "environment_limitations", "version_information", "model_information", "environment_context", "tool_intro", "tool_instructions", "system_notifications", "host_additional_instructions", "workspace_context", "git_commit_trailer", "final_instructions"}
	if len(segments) != len(names) {
		return fmt.Errorf("Copilot native prompt segments changed")
	}
	for i, raw := range segments {
		s, err := object(raw)
		if err != nil || onlyKeys(s, "segment", "separator", "content") != nil || equalField(s, "segment", names[i]) != nil {
			return fmt.Errorf("Copilot native prompt segment changed")
		}
		var separator, size int
		if json.Unmarshal(s["separator"], &separator) != nil || separator < 0 || separator > 3 || json.Unmarshal(s["content"], &size) != nil || size < 0 || size > 1<<20 {
			return fmt.Errorf("invalid Copilot prompt segment bounds")
		}
	}
	return nil
}
