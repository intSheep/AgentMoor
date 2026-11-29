package opencode

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/intSheep/AgentMoor/internal/task"
)

func nativeEnvironment(home, data string) []string {
	return append([]string{"HOME=" + home, "XDG_DATA_HOME=" + data,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"), "XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache")}, nativeSafetyEnvironment()...)
}

func nativeSafetyEnvironment() []string {
	return []string{"OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_EXTERNAL_SKILLS=1",
		"OPENCODE_DISABLE_DEFAULT_PLUGINS=1", "npm_config_offline=true"}
}

// The bundled compatible provider selects Chat Completions. The built-in
// openai provider remains the existing trusted text path and uses Responses.
func modelConfiguration(env task.Environment) (map[string]any, []string, string, error) {
	vars := nativeEnvironment(env.Home, filepath.Join(env.Home, "data"))
	cfg := map[string]any{"permission": "deny"}
	if env.Model == nil {
		if endpoint := os.Getenv("OPENAI_BASE_URL"); endpoint != "" {
			cfg["provider"] = map[string]any{"openai": map[string]any{"options": map[string]string{"baseURL": endpoint}}}
		}
		if key := os.Getenv("OPENAI_API_KEY"); key != "" {
			vars = append(vars, "OPENAI_API_KEY="+key)
		}
		model := os.Getenv("OPENCODE_MODEL")
		if model == "" {
			model = "openai/gpt-4.1"
		}
		return cfg, vars, model, nil
	}
	m := *env.Model
	u, err := url.Parse(m.BaseURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		m.Protocol != task.ModelChatCompletions || m.MaxOutputTokens < 1 || m.MaxOutputTokens > 16384 ||
		m.Model == "" || len(m.Model) > 256 || strings.ContainsFunc(m.Model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) ||
		m.APIKey == "" || len(m.APIKey) > 16384 || strings.ContainsAny(m.APIKey, "\x00\r\n") || (m.CAFile != "" && !filepath.IsAbs(m.CAFile)) {
		return nil, nil, "", fmt.Errorf("invalid fixed OpenCode guest model configuration")
	}
	cfg["enabled_providers"] = []string{"agentmoor"}
	cfg["model"], cfg["small_model"] = "agentmoor/allocated", "agentmoor/allocated"
	cfg["provider"] = map[string]any{"agentmoor": map[string]any{
		"npm": "@ai-sdk/openai-compatible", "name": "AgentMoor", "env": []string{"OPENAI_API_KEY"},
		"options": map[string]any{"baseURL": m.BaseURL, "includeUsage": true, "setCacheKey": false},
		"models": map[string]any{"allocated": map[string]any{"id": m.Model, "name": "Allocated model",
			"reasoning": false, "temperature": false, "attachment": false, "tool_call": true,
			"modalities": map[string]any{"input": []string{"text"}, "output": []string{"text"}},
			"limit":      map[string]int{"context": 128000, "output": m.MaxOutputTokens}, "options": map[string]bool{"store": false}}}}}
	vars = append(vars, "OPENAI_API_KEY="+m.APIKey)
	if m.CAFile != "" {
		vars = append(vars, "NODE_EXTRA_CA_CERTS="+m.CAFile)
	}
	return cfg, vars, "agentmoor/allocated", nil
}

func configurationEnvironment(vars []string, cfg map[string]any) ([]string, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	return append(vars, "OPENCODE_CONFIG_CONTENT="+string(raw)), nil
}
