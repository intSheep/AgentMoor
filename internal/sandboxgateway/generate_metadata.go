package sandboxgateway

// These routing-neutral response fields follow the documented GenerateContent
// schema. They do not authorize media, caching requests or server-side tools.
type generateUsage struct {
	prompt, output, cached, tool int64
}

func generateTokens(value any, maxOutput int) (generateUsage, bool) {
	var counts generateUsage
	m, ok := object(value)
	if !ok || !keys(m, "promptTokenCount candidatesTokenCount totalTokenCount cachedContentTokenCount toolUsePromptTokenCount thoughtsTokenCount promptTokensDetails cacheTokensDetails candidatesTokensDetails toolUsePromptTokensDetails") ||
		!messagesToken(m["promptTokenCount"], 1<<53) || !messagesToken(m["candidatesTokenCount"], int64(maxOutput)) || !messagesToken(m["totalTokenCount"], 1<<53) {
		return counts, false
	}
	counts.prompt, _ = integer(m["promptTokenCount"])
	counts.output, _ = integer(m["candidatesTokenCount"])
	for field, target := range map[string]*int64{"cachedContentTokenCount": &counts.cached, "toolUsePromptTokenCount": &counts.tool} {
		if value, exists := m[field]; exists {
			if !messagesToken(value, 1<<53) {
				return counts, false
			}
			*target, _ = integer(value)
		}
	}
	if value, exists := m["thoughtsTokenCount"]; exists && !messagesToken(value, 0) {
		return counts, false
	}
	total, _ := integer(m["totalTokenCount"])
	// Cached tokens are already included in the prompt count. Thinking remains
	// disabled, so no thoughts may be hidden outside the output allowance.
	if counts.cached > counts.prompt || total != counts.prompt+counts.tool+counts.output {
		return counts, false
	}
	for field, count := range map[string]int64{"promptTokensDetails": counts.prompt, "cacheTokensDetails": counts.cached, "candidatesTokensDetails": counts.output, "toolUsePromptTokensDetails": counts.tool} {
		if value, exists := m[field]; exists && !generateModalityCounts(value, count) {
			return counts, false
		}
	}
	return counts, true
}

func generateModalityCounts(value any, expected int64) bool {
	rows, ok := value.([]any)
	if !ok || len(rows) > 6 {
		return false
	}
	seen := map[string]bool{}
	var total int64
	for _, raw := range rows {
		row, ok := object(raw)
		if !ok || !keys(row, "modality tokenCount") || !messagesToken(row["tokenCount"], expected) {
			return false
		}
		modality, ok := row["modality"].(string)
		if !ok || seen[modality] {
			return false
		}
		switch modality {
		case "MODALITY_UNSPECIFIED", "TEXT", "IMAGE", "VIDEO", "AUDIO", "DOCUMENT":
		default:
			return false
		}
		seen[modality] = true
		count, _ := integer(row["tokenCount"])
		total += count
	}
	return total == expected
}

func generateSafetyRatings(value any) bool {
	rows, ok := value.([]any)
	if !ok || len(rows) > 6 {
		return false
	}
	seen := map[string]bool{}
	for _, raw := range rows {
		row, ok := object(raw)
		if !ok || !keys(row, "category probability blocked") {
			return false
		}
		category, ok := row["category"].(string)
		if !ok || seen[category] {
			return false
		}
		switch category {
		case "HARM_CATEGORY_UNSPECIFIED", "HARM_CATEGORY_HARASSMENT", "HARM_CATEGORY_HATE_SPEECH", "HARM_CATEGORY_SEXUALLY_EXPLICIT", "HARM_CATEGORY_DANGEROUS_CONTENT", "HARM_CATEGORY_JAILBREAK":
		default:
			return false
		}
		switch row["probability"] {
		case "HARM_PROBABILITY_UNSPECIFIED", "NEGLIGIBLE", "LOW", "MEDIUM", "HIGH":
		default:
			return false
		}
		if blocked, exists := row["blocked"]; exists && blocked != false {
			return false
		}
		seen[category] = true
	}
	return true
}
