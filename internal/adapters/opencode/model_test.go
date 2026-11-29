package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func TestTypedModelUsesBundledChatAndOverridesHostEnvironment(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "http://host.invalid")
	t.Setenv("OPENAI_API_KEY", "host-key")
	t.Setenv("OPENCODE_MODEL", "host/model")
	m := task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: "https://gateway.example/v1", APIKey: "delegated-synthetic", Model: "fixed-model", CAFile: "/image/ca.pem", MaxOutputTokens: 1234}
	cfg, vars, model, err := modelConfiguration(task.Environment{Home: t.TempDir(), Model: &m})
	if err != nil {
		t.Fatal(err)
	}
	if model != "agentmoor/allocated" {
		t.Fatal(model)
	}
	raw, _ := json.Marshal(cfg)
	if strings.Contains(string(raw), m.APIKey) || strings.Contains(string(raw), "host") {
		t.Fatal("key/host config leaked into native model configuration")
	}
	provider := cfg["provider"].(map[string]any)["agentmoor"].(map[string]any)
	if provider["npm"] != "@ai-sdk/openai-compatible" || cfg["small_model"] != model {
		t.Fatal("wrong native provider")
	}
	allocated := provider["models"].(map[string]any)["allocated"].(map[string]any)
	if allocated["id"] != m.Model || allocated["limit"].(map[string]int)["output"] != 1234 {
		t.Fatal("allocation changed")
	}
	joined := strings.Join(vars, "\n")
	for _, required := range []string{"OPENAI_API_KEY=" + m.APIKey, "NODE_EXTRA_CA_CERTS=" + m.CAFile, "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_EXTERNAL_SKILLS=1", "npm_config_offline=true"} {
		if !strings.Contains(joined, required) {
			t.Fatalf("missing %s", required)
		}
	}
	for _, change := range []func(*task.ModelConfig){func(m *task.ModelConfig) { m.Protocol = task.ModelResponses }, func(m *task.ModelConfig) { m.APIKey = "" }, func(m *task.ModelConfig) { m.APIKey = "x\ny" }, func(m *task.ModelConfig) { m.MaxOutputTokens = 0 }, func(m *task.ModelConfig) { m.MaxOutputTokens = 16385 }, func(m *task.ModelConfig) { m.BaseURL = "https://x/v1?q=x" }, func(m *task.ModelConfig) { m.BaseURL = "https://u:p@x/v1" }, func(m *task.ModelConfig) { m.Model = "invalid model" }, func(m *task.ModelConfig) { m.CAFile = "relative.pem" }} {
		bad := m
		change(&bad)
		if _, _, _, err := modelConfiguration(task.Environment{Home: t.TempDir(), Model: &bad}); err == nil {
			t.Fatal("accepted incomplete fixed model")
		}
	}
}

func TestTrustedTextRetainsOpenAIProviderAndRejectsPins(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:8080/v1")
	t.Setenv("OPENAI_API_KEY", "synthetic")
	t.Setenv("OPENCODE_MODEL", "openai/gpt-4.1")
	cfg, _, model, err := modelConfiguration(task.Environment{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if model != "openai/gpt-4.1" || cfg["permission"] != "deny" || cfg["provider"].(map[string]any)["openai"] == nil {
		t.Fatal("trusted text provider changed")
	}
	if _, err := New().ExecuteTask(t.Context(), task.Environment{Skills: []task.LoadedSkill{{Name: "pin"}}}, task.Spec{}); err == nil {
		t.Fatal("text silently ignored pins")
	}
}

func TestImportUsesDisposablePrivateHomeAndDoesNotInheritCredentials(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "native")
	state := filepath.Join(dir, "fresh")
	script := `#!/bin/sh
[ "$3" = --pure ] || exit 2
[ "$XDG_CONFIG_HOME" = "$HOME/config" ] || exit 4
[ "$XDG_STATE_HOME" = "$HOME/state" ] || exit 5
[ "$XDG_CACHE_HOME" = "$HOME/cache" ] || exit 6
[ -z "${OPENAI_API_KEY:-}" ] && [ -z "${AGENTMOOR_TOKEN:-}" ] || exit 7
[ "$OPENCODE_DISABLE_PROJECT_CONFIG" = 1 ] && [ "$npm_config_offline" = true ] || exit 8
case "$1" in
  import) mkdir -p "$XDG_DATA_HOME"
          printf '%s' "$HOME" > "$XDG_DATA_HOME/import-home"
          cp "$2" "$XDG_DATA_HOME/source.json" ;;
  export) [ "$(cat "$XDG_DATA_HOME/import-home")" = "$HOME" ] || exit 9
          cat "$XDG_DATA_HOME/source.json" ;;
  *) exit 10 ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OPENAI_API_KEY", "host-synthetic-key")
	t.Setenv("AGENTMOOR_TOKEN", "host-synthetic-platform-token")
	source := filepath.Join(dir, "session.json")
	canonicalWork, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.ReplaceAll(string(fixture(t, "file-0-export.json")), "/synthetic/opencode/file-0/work", canonicalWork)
	if err := os.WriteFile(source, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := New().ImportNative(t.Context(), exe, dir, source, state); err != nil {
		t.Fatal(err)
	}
	home, err := os.ReadFile(filepath.Join(state, "import-home"))
	if err != nil {
		t.Fatal(err)
	}
	if string(home) == os.Getenv("HOME") || filepath.Dir(string(home)) != dir {
		t.Fatal("import borrowed host HOME")
	}
	if _, err := os.Stat(string(home)); !os.IsNotExist(err) {
		t.Fatal("temporary import HOME remains")
	}
	if original, err := os.ReadFile(source); err != nil || string(original) != raw {
		t.Fatal("import rewrote original source bytes")
	}
}
