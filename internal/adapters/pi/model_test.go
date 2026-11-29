package pi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func TestFixedModelRejectsIncompleteOrMismatchedConfiguration(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "PI_MODEL", "NODE_EXTRA_CA_CERTS"} {
		t.Setenv(key, "ambient-setting-must-not-repair-fixed-model")
	}
	valid := task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: "https://gateway.example/v1", APIKey: "delegated-capability", Model: "fixed-model", MaxOutputTokens: 8192}
	for name, change := range map[string]func(*task.ModelConfig){
		"different-protocol":   func(m *task.ModelConfig) { m.Protocol = task.ModelResponses },
		"missing-endpoint":     func(m *task.ModelConfig) { m.BaseURL = "" },
		"endpoint-credentials": func(m *task.ModelConfig) { m.BaseURL = "https://user:password@gateway.example/v1" },
		"endpoint-query":       func(m *task.ModelConfig) { m.BaseURL = "https://gateway.example/v1?route=other" },
		"missing-key":          func(m *task.ModelConfig) { m.APIKey = "" },
		"newline-key":          func(m *task.ModelConfig) { m.APIKey = "capability\nother" },
		"missing-model":        func(m *task.ModelConfig) { m.Model = "" },
		"model-argument":       func(m *task.ModelConfig) { m.Model = "model --other" },
		"missing-budget":       func(m *task.ModelConfig) { m.MaxOutputTokens = 0 },
		"excess-budget":        func(m *task.ModelConfig) { m.MaxOutputTokens = 16385 },
		"relative-ca":          func(m *task.ModelConfig) { m.CAFile = "workspace-ca.pem" },
	} {
		t.Run(name, func(t *testing.T) {
			config := valid
			change(&config)
			if _, err := modelSettings(task.Environment{Model: &config}); err == nil {
				t.Fatal("fixed model used ambient settings or accepted invalid routing")
			}
		})
	}
	if model, err := modelSettings(task.Environment{Model: &valid}); err != nil || model != valid {
		t.Fatal("valid fixed model was changed", model, err)
	}
}

func TestPinnedSkillsAreExplicitAndCannotEscapeTheirPrivateNativeHome(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := task.Environment{Home: home}
	directory, err := New().SkillDirectory(env, "report")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, "SKILL.md")
	if err := os.WriteFile(manifest, []byte("original skill content"), 0600); err != nil {
		t.Fatal(err)
	}
	good := task.LoadedSkill{Name: "report", Manifest: manifest}
	env.Skills = []task.LoadedSkill{good}
	if got, err := loadedSkills(env); err != nil || len(got) != 1 || got[0] != good {
		t.Fatal("rejected canonical private skill", got, err)
	}
	outside := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(outside, []byte("other skill"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, pins := range map[string][]task.LoadedSkill{
		"duplicate":    {good, good},
		"other-name":   {{Name: "other", Manifest: manifest}},
		"outside":      {{Name: "report", Manifest: outside}},
		"relative":     {{Name: "report", Manifest: ".pi/agent/skills/report/SKILL.md"}},
		"invalid-name": {{Name: "../report", Manifest: manifest}},
	} {
		t.Run(name, func(t *testing.T) {
			env.Skills = pins
			if _, err := loadedSkills(env); err == nil {
				t.Fatal("accepted a different or escaped native skill")
			}
		})
	}
	env.Skills = []task.LoadedSkill{good}
	if _, err := New().ExecuteTask(t.Context(), env, task.Spec{Instruction: "text", Output: "reply.txt"}); err == nil {
		t.Fatal("text-only path silently ignored pinned skills")
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, manifest); err != nil {
		t.Fatal(err)
	}
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted a native skill symlink outside the private root")
	}
	for _, name := range []string{"../escape", "", "a/b", ".", "bad name"} {
		if _, err := New().SkillDirectory(env, name); err == nil {
			t.Fatal("accepted invalid native skill name", name)
		}
	}
}

func TestFileTurnRejectsWritableToolsBeforeNativeSetup(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work, home := filepath.Join(base, "work"), filepath.Join(base, "home")
	for _, directory := range []string{work, home} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	outside, inside, inHome := filepath.Join(base, "tool"), filepath.Join(work, "tool"), filepath.Join(home, "tool")
	for _, path := range []string{outside, inside, inHome} {
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "alias")
	if err := os.Symlink(inside, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "synthetic-key")
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1/v1")
	spec := task.Spec{Mode: task.FileTurn, Instruction: "render", Output: "report.json"}
	for _, tc := range []struct{ name, tool, result string }{
		{"relative-tool", "tool", ".result"}, {"workspace-tool", inside, ".result"}, {"home-tool", inHome, ".result"}, {"linked-workspace-tool", link, ".result"},
		{"missing-tool", filepath.Join(base, "missing"), ".result"}, {"directory-tool", base, ".result"},
		{"absolute-result", outside, filepath.Join(base, "result")}, {"traversing-result", outside, "../result"}, {"nested-result", outside, "out/result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PI_FILE_TOOL", tc.tool)
			_, err := New().ExecuteFile(t.Context(), task.Environment{Home: home, Workspace: work, Executable: filepath.Join(base, "must-not-run")}, spec, tc.result, "", nil)
			if err == nil {
				t.Fatal("accepted invalid deployment tool or result")
			}
			if _, err := os.Stat(filepath.Join(home, ".pi")); !os.IsNotExist(err) {
				t.Fatal("allocated native state before rejecting invalid paths", err)
			}
		})
	}
}
