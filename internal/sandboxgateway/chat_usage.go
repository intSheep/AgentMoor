package sandboxgateway

// Usage is optional in a completed Chat stream. When supplied, its counters
// follow the documented prompt + completion total, including reasoning and
// rejected prediction tokens within completion_tokens:
// https://developers.openai.com/api/reference/resources/chat/subresources/completions/streaming-events
func chatUsage(m map[string]any, maxOutput int64) bool {
	if !keys(m, "prompt_tokens completion_tokens total_tokens prompt_tokens_details completion_tokens_details") {
		return false
	}
	prompt, promptOK := integer(m["prompt_tokens"])
	output, outputOK := integer(m["completion_tokens"])
	total, totalOK := integer(m["total_tokens"])
	if !promptOK || !outputOK || !totalOK || prompt < 0 || prompt > 1<<53 || output < 0 || output > maxOutput || total < 0 || total > 1<<53 || total != prompt+output {
		return false
	}
	for field, limit := range map[string]int64{"prompt_tokens_details": prompt, "completion_tokens_details": output} {
		value, exists := m[field]
		if !exists || value == nil {
			continue
		}
		details, ok := object(value)
		allowed := "reasoning_tokens audio_tokens accepted_prediction_tokens rejected_prediction_tokens text_tokens"
		if field == "prompt_tokens_details" {
			allowed = "cached_tokens cache_write_tokens audio_tokens image_tokens text_tokens"
		}
		if !ok || !keys(details, allowed) {
			return false
		}
		// These categories can overlap (for example text and cached tokens).
		// Bound each count to its parent without adding overlapping categories.
		for _, value := range details {
			if n, valid := integer(value); !valid || n < 0 || n > limit {
				return false
			}
		}
	}
	return true
}
