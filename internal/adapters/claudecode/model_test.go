package claudecode

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func TestTypedMessagesConfigurationDoesNotBorrowHostSecrets(t *testing.T) {
	for key, value := range map[string]string{"ANTHROPIC_API_KEY": "host-api-key", "ANTHROPIC_AUTH_TOKEN": "host-token", "ANTHROPIC_BASE_URL": "https://wrong.invalid", "ANTHROPIC_MODEL": "wrong-model", "NODE_EXTRA_CA_CERTS": "/wrong/ca", "SSL_CERT_FILE": "/wrong/system-ca"} {
		t.Setenv(key, value)
	}
	m := task.ModelConfig{Protocol: task.ModelMessages, BaseURL: "https://gateway.invalid/", APIKey: "delegated-token", Model: "claude-sonnet-4-6", CAFile: "/image/ca.pem", FileTool: "/image/report-tool", MaxOutputTokens: 1024}
	vars, model, err := modelEnvironment(task.Environment{Home: t.TempDir(), Model: &m})
	if err != nil || model != m.Model {
		t.Fatal(model, err)
	}
	joined := strings.Join(vars, "\n")
	for _, bad := range []string{"host-api-key", "host-token", "wrong.invalid", "wrong-model", "/wrong/", "ANTHROPIC_API_KEY=", "SSL_CERT_FILE="} {
		if strings.Contains(joined, bad) {
			t.Fatal("typed guest borrowed host configuration", bad)
		}
	}
	for _, expected := range []string{"ANTHROPIC_AUTH_TOKEN=delegated-token", "ANTHROPIC_BASE_URL=https://gateway.invalid", "CLAUDE_CODE_MAX_OUTPUT_TOKENS=1024", "NODE_EXTRA_CA_CERTS=/image/ca.pem", "DISABLE_PROMPT_CACHING=1", "MAX_THINKING_TOKENS=0", "ENABLE_TOOL_SEARCH=false"} {
		if !slices.Contains(vars, expected) {
			t.Fatal("omitted native model setting", expected)
		}
	}
	mutations := []func(*task.ModelConfig){
		func(m *task.ModelConfig) { m.Protocol = task.ModelResponses }, func(m *task.ModelConfig) { m.BaseURL = "" },
		func(m *task.ModelConfig) { m.BaseURL = "https://gateway.invalid/v1" }, func(m *task.ModelConfig) { m.BaseURL = "https://gateway.invalid?key=x" },
		func(m *task.ModelConfig) { m.BaseURL = "https://user@gateway.invalid" }, func(m *task.ModelConfig) { m.Model = "" },
		func(m *task.ModelConfig) { m.Model = "two models" }, func(m *task.ModelConfig) { m.APIKey = "" },
		func(m *task.ModelConfig) { m.APIKey = "line\nbreak" }, func(m *task.ModelConfig) { m.MaxOutputTokens = 0 },
		func(m *task.ModelConfig) { m.MaxOutputTokens = 16385 }, func(m *task.ModelConfig) { m.CAFile = "relative.pem" },
	}
	for i, change := range mutations {
		bad := m
		change(&bad)
		if _, _, err := modelEnvironment(task.Environment{Home: t.TempDir(), Model: &bad}); err == nil {
			t.Fatal("accepted incomplete typed profile", i)
		}
	}
}

func TestTrustedFileEnvironmentAndTextPinRejection(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "trusted-api-key")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:12345")
	t.Setenv("ANTHROPIC_MODEL", "trusted-model")
	vars, model, err := modelEnvironment(task.Environment{Home: t.TempDir()})
	if err != nil || model != "trusted-model" || !slices.Contains(vars, "ANTHROPIC_API_KEY=trusted-api-key") {
		t.Fatal(model, vars, err)
	}
	if _, err := New().ExecuteTask(t.Context(), task.Environment{Skills: []task.LoadedSkill{{Name: "pin"}}}, task.Spec{}); err == nil {
		t.Fatal("text turn silently ignored pins")
	}
}

func TestSkillPinsStayInOnePrivateOriginalPackage(t *testing.T) {
	home := t.TempDir()
	env := task.Environment{Home: home}
	dir, err := New().SkillDirectory(env, "pinned-report")
	if err != nil || dir != filepath.Join(home, "pinned-plugin", "skills", "pinned-report") {
		t.Fatal(dir, err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("---\nname: pinned-report\ndescription: Synthetic pin.\n---\noriginal bytes\n")
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: path}}
	if _, err := loadedSkills(env); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../escape", "two names", "", "upperCase"} {
		if _, err := New().SkillDirectory(env, name); err == nil {
			t.Fatal("accepted ambiguous name", name)
		}
	}
	double := env
	double.Skills = append(append([]task.LoadedSkill{}, env.Skills...), env.Skills[0])
	if _, err := loadedSkills(double); err == nil {
		t.Fatal("silently selected one of multiple pins")
	}
	if err := os.WriteFile(filepath.Join(dir, "nested-SKILL.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "nested", "SKILL.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted nested manifest")
	}
	os.RemoveAll(filepath.Join(dir, "nested"))
	if err := os.Mkdir(filepath.Join(filepath.Dir(dir), "unassigned"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted an extra private plugin skill")
	}
	got, _ := os.ReadFile(path)
	if string(got) != string(manifest) {
		t.Fatal("rewrote original Skill bytes")
	}
}

func TestFileToolMustBeOutsideWritableAllocationAndTypedToolCannotFallback(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	tool := filepath.Join(work, "tool")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_FILE_TOOL", tool)
	spec := task.Spec{Mode: task.FileTurn, Instruction: "produce", Output: "report.txt"}
	for _, config := range []*task.ModelConfig{nil, {Protocol: task.ModelMessages}} {
		if _, err := New().ExecuteFile(t.Context(), task.Environment{Home: home, Workspace: work, Executable: "/must-not-run", Model: config}, spec, "result.txt", "", nil); err == nil {
			t.Fatal("accepted writable or missing typed file tool")
		}
	}
}
