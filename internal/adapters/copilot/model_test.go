package copilot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/task"
)

func typedTestEnvironment(t *testing.T) task.Environment {
	t.Helper()
	root := canonicalTemp(t)
	home, work, control := filepath.Join(root, "home"), filepath.Join(root, "workspace"), filepath.Join(root, "controller")
	for _, p := range []string{home, work, control} {
		if err := os.Mkdir(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return task.Environment{Home: home, Workspace: work, ControlDir: control, Executable: "/no/cli/should/start", Model: &task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: "https://gateway.synthetic/v1", APIKey: "sbx1." + strings.Repeat("a", 43), Model: "gpt-4.1", MaxOutputTokens: 768}}
}

func TestExactNativeVersionShape(t *testing.T) {
	a := New()
	if v, ok := a.NormalizeRuntimeVersion(nativeVersionOutput); !ok || v != "1.0.117" {
		t.Fatal("lost fixed native version shape")
	}
	for _, raw := range []string{"1.0.117", "GitHub Copilot CLI 1.0.117.", nativeVersionOutput + "\nextra", strings.Replace(nativeVersionOutput, "1.0.117", "1.0.118", 1), ""} {
		if v, ok := a.NormalizeRuntimeVersion(raw); ok || v != raw {
			t.Fatal("unknown output was normalized", raw)
		}
	}
}

func TestTypedModelAndEnvironmentDoNotBorrowHostAuthority(t *testing.T) {
	for _, key := range []string{"COPILOT_PROVIDER_API_KEY", "COPILOT_PROVIDER_BASE_URL", "COPILOT_PROVIDER_MODEL_ID", "COPILOT_PROVIDER_WIRE_MODEL", "COPILOT_PROVIDER_BEARER_TOKEN", "COPILOT_PROVIDER_API_KEY_COMMAND", "COPILOT_PROVIDER_HEADERS", "COPILOT_PROVIDERS_CONFIG", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN", "NODE_EXTRA_CA_CERTS", "GOOGLE_APPLICATION_CREDENTIALS", "AGENTMOOR_TOKEN", "DATABASE_URL", "AWS_SECRET_ACCESS_KEY"} {
		t.Setenv(key, "synthetic-host-secret")
	}
	env := typedTestEnvironment(t)
	model, err := modelSettings(env)
	if err != nil {
		t.Fatal(err)
	}
	vars := modelEnvironment(env, model)
	values := map[string]string{}
	for _, kv := range vars {
		pair := strings.SplitN(kv, "=", 2)
		values[pair[0]] = pair[1]
		if strings.Contains(kv, "synthetic-host-secret") {
			t.Fatal("host config escaped into native environment", pair[0])
		}
	}
	if values["COPILOT_PROVIDER_API_KEY"] != env.Model.APIKey || values["COPILOT_PROVIDER_MAX_OUTPUT_TOKENS"] != "768" || values["COPILOT_PROVIDER_MODEL_ID"] != values["COPILOT_PROVIDER_WIRE_MODEL"] {
		t.Fatal("typed model/capability/budget missing")
	}
	for _, key := range []string{"NODE_EXTRA_CA_CERTS", "COPILOT_PROVIDER_BEARER_TOKEN", "COPILOT_PROVIDER_API_KEY_COMMAND", "COPILOT_PROVIDER_HEADERS", "COPILOT_PROVIDERS_CONFIG", "GH_TOKEN", "GITHUB_TOKEN", "COPILOT_GITHUB_TOKEN", "GOOGLE_APPLICATION_CREDENTIALS", "AGENTMOOR_TOKEN", "DATABASE_URL", "AWS_SECRET_ACCESS_KEY"} {
		if _, ok := values[key]; ok {
			t.Fatal("forbidden name introduced into native env", key)
		}
	}
	env.Model.CAFile = "/approved/public-ca.pem"
	m, err := modelSettings(env)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(modelEnvironment(env, m), "\n"), "NODE_EXTRA_CA_CERTS=/approved/public-ca.pem") {
		t.Fatal("typed CA omitted")
	}
}

func TestInvalidTypedModelsFailBeforeNative(t *testing.T) {
	for name, change := range map[string]func(*task.ModelConfig){"protocol": func(m *task.ModelConfig) { m.Protocol = task.ModelResponses }, "userinfo": func(m *task.ModelConfig) { m.BaseURL = "https://user:pass@gateway/v1" }, "query": func(m *task.ModelConfig) { m.BaseURL = "https://gateway/v1?route=x" }, "fragment": func(m *task.ModelConfig) { m.BaseURL = "https://gateway/v1#x" }, "empty-key": func(m *task.ModelConfig) { m.APIKey = "" }, "header": func(m *task.ModelConfig) { m.APIKey = "key\nforged" }, "model": func(m *task.ModelConfig) { m.Model = "other model" }, "zero-budget": func(m *task.ModelConfig) { m.MaxOutputTokens = 0 }, "large-budget": func(m *task.ModelConfig) { m.MaxOutputTokens = 16385 }, "relative-ca": func(m *task.ModelConfig) { m.CAFile = "ca.pem" }} {
		t.Run(name, func(t *testing.T) {
			env := typedTestEnvironment(t)
			change(env.Model)
			if _, err := modelSettings(env); err == nil {
				t.Fatal("invalid typed model accepted")
			}
		})
	}
}

func TestTrustedNilModelUsesOnlyExplicitDevelopmentBYOK(t *testing.T) {
	t.Setenv("COPILOT_PROVIDER_BASE_URL", "http://127.0.0.1:1/v1")
	t.Setenv("COPILOT_PROVIDER_API_KEY", "synthetic-development-key")
	t.Setenv("COPILOT_PROVIDER_MODEL_ID", "gpt-4.1")
	env := typedTestEnvironment(t)
	env.Model = nil
	model, err := modelSettings(env)
	if err != nil || model.APIKey != "synthetic-development-key" || model.MaxOutputTokens != 1024 {
		t.Fatal("lost explicit trusted development config", err)
	}
	t.Setenv("COPILOT_PROVIDER_API_KEY", "")
	if _, err := modelSettings(env); err == nil {
		t.Fatal("missing development key fell back to host account")
	}
}

func TestPrivateControllerAuthority(t *testing.T) {
	for _, name := range []string{"good", "missing", "relative", "symlink", "alias", "nonempty", "public-mode", "inside-home", "inside-work", "parent"} {
		t.Run(name, func(t *testing.T) {
			env := typedTestEnvironment(t)
			switch name {
			case "missing":
				env.ControlDir = ""
			case "relative":
				env.ControlDir = "controller"
			case "symlink":
				alias := env.ControlDir + "-link"
				if err := os.Symlink(env.ControlDir, alias); err != nil {
					t.Fatal(err)
				}
				env.ControlDir = alias
			case "alias":
				env.ControlDir += "/../controller"
			case "nonempty":
				nativeWrite(t, filepath.Join(env.ControlDir, "old"), []byte("old"), 0600)
			case "public-mode":
				os.Chmod(env.ControlDir, 0755)
			case "inside-home":
				env.ControlDir = filepath.Join(env.Home, "controller")
				os.Mkdir(env.ControlDir, 0700)
			case "inside-work":
				env.ControlDir = filepath.Join(env.Workspace, "controller")
				os.Mkdir(env.ControlDir, 0700)
			case "parent":
				env.ControlDir = filepath.Dir(env.Home)
			}
			_, err := privateAllocation(env, false)
			if name == "good" && err != nil {
				t.Fatal(err)
			}
			if name != "good" && err == nil {
				t.Fatal("invalid controller accepted")
			}
		})
	}
}

func TestDevelopmentControllerExceptionCannotAdmitTypedOrFileAllocation(t *testing.T) {
	env := typedTestEnvironment(t)
	env.ControlDir = filepath.Join(env.Home, "controller")
	os.Mkdir(env.ControlDir, 0700)
	if _, err := privateAllocation(env, true); err == nil {
		t.Fatal("typed model used development exception")
	}
	env.Model = nil
	if _, err := privateAllocation(env, false); err == nil {
		t.Fatal("explicit file allocation used development exception")
	}
	if _, err := privateAllocation(env, true); err != nil {
		t.Fatal("fresh exact Home child rejected in trusted text branch", err)
	}
}

type unusedRestore struct{ called bool }

func (r *unusedRestore) Files(string) error        { r.called = true; return errors.New("unexpected restore") }
func (*unusedRestore) NativeDatabase(string) error { return errors.New("unexpected database restore") }
func TestTextPinsControlCommandsAndCancellationFailBeforeRestore(t *testing.T) {
	for _, name := range []string{"pin", "control", "missing-controller", "cancel"} {
		t.Run(name, func(t *testing.T) {
			env := typedTestEnvironment(t)
			restore := &unusedRestore{}
			prompt := "next question"
			ctx := t.Context()
			switch name {
			case "pin":
				env.Skills = []task.LoadedSkill{{Name: "unselected", Manifest: "/unselected/SKILL.md"}}
			case "control":
				prompt = "/agent remote"
			case "missing-controller":
				env.ControlDir = ""
			case "cancel":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			_, err := New().ContinueTask(ctx, env, "22222222-2222-4222-8222-222222222222", prompt, restore)
			if err == nil || restore.called {
				t.Fatal("unsupported text reached restore", err)
			}
			if _, err := os.Lstat(filepath.Join(env.Home, ".copilot")); !os.IsNotExist(err) {
				t.Fatal("rejected turn allocated native config", err)
			}
		})
	}
}
