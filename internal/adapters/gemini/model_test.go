package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func fixedTestModel() *task.ModelConfig {
	return &task.ModelConfig{Protocol: task.ModelGenerateContent, BaseURL: "https://model.example", APIKey: "synthetic-delegated-capability", Model: "gemini-2.5-flash", MaxOutputTokens: 2048}
}

func TestMCPSettingsDoNotReintroduceCredentialVariableNames(t *testing.T) {
	for _, pin := range []bool{false, true} {
		home := t.TempDir()
		if err := os.Mkdir(filepath.Join(home, ".gemini"), 0700); err != nil {
			t.Fatal(err)
		}
		file := &fileTurn{tool: "/usr/bin/true", result: "result.txt", previous: "out/report.txt"}
		if pin {
			file.skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: filepath.Join(home, ".gemini", "skills", "pinned-report", "SKILL.md")}}
		}
		_, err := configureTurn(task.Environment{Home: home, Workspace: t.TempDir()}, "gemini-2.5-flash", 2048, file)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(home, ".gemini", "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		var settings object
		if err := json.Unmarshal(raw, &settings); err != nil {
			t.Fatal(err)
		}
		vars := mapValue(mapValue(mapValue(settings["mcpServers"])["report"])["env"])
		want := 2
		if pin {
			want = 3
		}
		if len(vars) != want || vars["REPORT_RESULT"] != "result.txt" || vars["REPORT_PREVIOUS"] != "out/report.txt" {
			t.Fatal("unexpected MCP environment", vars)
		}
		for _, key := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"} {
			if _, exists := vars[key]; exists {
				t.Fatal("MCP config reintroduced forbidden variable name, even if empty", key)
			}
		}
	}
}

func TestTypedConfigurationCannotBorrowHostSecrets(t *testing.T) {
	for _, key := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_GEMINI_BASE_URL", "NODE_EXTRA_CA_CERTS", "GEMINI_API_KEY_AUTH_MECHANISM", "GEMINI_MODEL"} {
		t.Setenv(key, "HOST_SECRET_"+key)
	}
	env := task.Environment{Home: t.TempDir(), Model: fixedTestModel()}
	vars, model, maxTokens, err := modelEnvironment(env)
	if err != nil || model != "gemini-2.5-flash" || maxTokens != 2048 || strings.Contains(strings.Join(vars, "\n"), "HOST_SECRET_") {
		t.Fatal("typed config borrowed host", err)
	}
	if !strings.Contains(strings.Join(vars, "\n"), "GEMINI_API_KEY=synthetic-delegated-capability") || strings.Contains(strings.Join(vars, "\n"), "AUTH_MECHANISM=") {
		t.Fatal("wrong native delegated header configuration")
	}
	for name, mutate := range map[string]func(*task.ModelConfig){
		"protocol": func(m *task.ModelConfig) { m.Protocol = task.ModelResponses }, "path": func(m *task.ModelConfig) { m.BaseURL += "/v1beta" }, "query": func(m *task.ModelConfig) { m.BaseURL += "?key=secret" }, "fragment": func(m *task.ModelConfig) { m.BaseURL += "#fragment" }, "userinfo": func(m *task.ModelConfig) { m.BaseURL = "https://guest:secret@model.example" }, "slash model": func(m *task.ModelConfig) { m.Model = "models/another" }, "colon model": func(m *task.ModelConfig) { m.Model = "model:other" }, "empty model": func(m *task.ModelConfig) { m.Model = "" }, "empty key": func(m *task.ModelConfig) { m.APIKey = "" }, "newline key": func(m *task.ModelConfig) { m.APIKey = "key\r\npoison" }, "budget zero": func(m *task.ModelConfig) { m.MaxOutputTokens = 0 }, "budget high": func(m *task.ModelConfig) { m.MaxOutputTokens = 16385 }, "relative CA": func(m *task.ModelConfig) { m.CAFile = "root.pem" },
	} {
		t.Run(name, func(t *testing.T) {
			m := *fixedTestModel()
			mutate(&m)
			env.Model = &m
			if _, _, _, err := modelEnvironment(env); err == nil {
				t.Fatal("accepted invalid typed config")
			}
		})
	}
}

func TestTextRejectsPinsAndRetainsTrustedNilModelPath(t *testing.T) {
	env := task.Environment{Home: t.TempDir(), Workspace: t.TempDir(), Skills: []task.LoadedSkill{{Name: "pin"}}, Model: fixedTestModel()}
	if _, err := New().ExecuteTask(t.Context(), env, task.Spec{Instruction: "hello", Output: "reply.txt"}); err == nil {
		t.Fatal("text loaded pins")
	}
	if _, err := New().ContinueTask(t.Context(), env, "invalid", "hello", nil); err == nil {
		t.Fatal("invalid text continuation")
	}
	t.Setenv("GEMINI_API_KEY", "trusted-development-key")
	t.Setenv("GEMINI_MODEL", "trusted-development-model")
	env.Model = nil
	vars, model, _, err := modelEnvironment(env)
	if err != nil || model != "trusted-development-model" || !strings.Contains(strings.Join(vars, "\n"), "GEMINI_API_KEY=trusted-development-key") {
		t.Fatal("lost explicit trusted environment compatibility")
	}
}

func TestSkillPinsRequireTheAssignedPrivateOriginalPackage(t *testing.T) {
	env := task.Environment{Home: t.TempDir(), Workspace: t.TempDir()}
	directory, err := New().SkillDirectory(env, "pinned-report")
	if err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(directory, "SKILL.md")
	nativeWrite(t, manifest, []byte("---\nname: pinned-report\n---\noriginal bytes\n"), 0600)
	env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: manifest}}
	if _, err := loadedSkills(env); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(manifest)
	outside := filepath.Join(t.TempDir(), "SKILL.md")
	nativeWrite(t, outside, []byte("unselected"), 0600)
	tests := []task.LoadedSkill{{Name: "../outside", Manifest: manifest}, {Name: "pinned-report", Manifest: outside}, {Name: "other", Manifest: manifest}}
	for _, skill := range tests {
		env.Skills = []task.LoadedSkill{skill}
		if _, err := loadedSkills(env); err == nil {
			t.Fatal("accepted outside or mismatched pin")
		}
	}
	env.Skills = []task.LoadedSkill{{Name: "pinned-report", Manifest: manifest}}
	nativeWrite(t, filepath.Join(directory, "nested", "SKILL.md"), []byte("ambiguous"), 0600)
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted nested manifest")
	}
	os.RemoveAll(filepath.Join(directory, "nested"))
	if err := os.Symlink(outside, filepath.Join(directory, "linked")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted symlink inside package")
	}
	os.Remove(filepath.Join(directory, "linked"))
	nativeWrite(t, filepath.Join(filepath.Dir(directory), "other", "SKILL.md"), []byte("unselected"), 0600)
	if _, err := loadedSkills(env); err == nil {
		t.Fatal("accepted unassigned visible skill")
	}
	after, _ := os.ReadFile(manifest)
	if !bytes.Equal(before, after) {
		t.Fatal("validation changed original manifest")
	}
}

func TestMalformedRestoreIsRejectedBeforeAnyNativeCommand(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "native")
	marker := filepath.Join(root, "executed")
	nativeWrite(t, exe, []byte("#!/bin/sh\nprintf executed > '"+marker+"'\nexit 1\n"), 0700)
	home, work := filepath.Join(root, "home"), filepath.Join(root, "work")
	os.Mkdir(home, 0700)
	os.Mkdir(work, 0700)
	id := "00000000-0000-4000-8000-000000000000"
	_, err := New().ContinueTask(context.Background(), task.Environment{Executable: exe, Home: home, Workspace: work, Model: fixedTestModel()}, id, "followup", fileRestore{raw: []byte("invalid original\n"), name: "session-original.jsonl"})
	if err == nil {
		t.Fatal("accepted malformed original")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("native ran before validating original bytes")
	}
}

func TestTypedToolCannotFallbackToHostOrWritableAllocation(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	outside := filepath.Join(t.TempDir(), "report")
	nativeWrite(t, outside, []byte("#!/bin/sh\nexit 1\n"), 0700)
	t.Setenv("GEMINI_FILE_TOOL", outside)
	env := task.Environment{Home: home, Workspace: work, Model: fixedTestModel()}
	spec := task.Spec{Mode: task.FileTurn, Instruction: "report", Output: "report.txt"}
	for _, tool := range []string{"", filepath.Join(home, "report"), filepath.Join(work, "report")} {
		env.Model.FileTool = tool
		if tool != "" {
			nativeWrite(t, tool, []byte("#!/bin/sh\nexit 1\n"), 0700)
		}
		if _, err := New().ExecuteFile(t.Context(), env, spec, "result.txt", "", nil); err == nil {
			t.Fatal("accepted host fallback or writable file tool")
		}
	}
}
