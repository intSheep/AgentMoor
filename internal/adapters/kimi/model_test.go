package kimi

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
	return task.Environment{Home: home, Workspace: work, ControlDir: control, Executable: "/no/cli/should/start", Model: &task.ModelConfig{Protocol: task.ModelChatCompletions, BaseURL: "https://gateway.synthetic/v1", APIKey: "sbx1." + strings.Repeat("a", 43), Model: "gpt-4.1", MaxOutputTokens: 2048}}
}

func TestTypedModelNeverBorrowsHostCredentialOrCA(t *testing.T) {
	for _, key := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "KIMI_MODEL", "NODE_EXTRA_CA_CERTS", "KIMI_API_KEY", "MOONSHOT_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "ANTHROPIC_AUTH_TOKEN", "DATABASE_URL"} {
		t.Setenv(key, "synthetic-host-secret")
	}
	env := typedTestEnvironment(t)
	m, err := modelSettings(env)
	if err != nil {
		t.Fatal(err)
	}
	vars := modelEnvironment(env, m)
	seen := map[string]string{}
	for _, kv := range vars {
		parts := strings.SplitN(kv, "=", 2)
		seen[parts[0]] = parts[1]
		if strings.Contains(kv, "synthetic-host-secret") {
			t.Fatal("host model settings escaped", parts[0])
		}
	}
	if seen["OPENAI_API_KEY"] != env.Model.APIKey {
		t.Fatal("typed capability missing")
	}
	for _, key := range []string{"NODE_EXTRA_CA_CERTS", "KIMI_API_KEY", "MOONSHOT_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "ANTHROPIC_AUTH_TOKEN", "DATABASE_URL"} {
		if _, ok := seen[key]; ok {
			t.Fatal("forbidden credential variable name introduced", key)
		}
	}
	env.Model.CAFile = "/approved/public-ca.pem"
	m, err = modelSettings(env)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(modelEnvironment(env, m), "\n"), "NODE_EXTRA_CA_CERTS=/approved/public-ca.pem") {
		t.Fatal("typed public CA omitted")
	}
}

func TestTypedModelRejectsUnboundConfiguration(t *testing.T) {
	for name, change := range map[string]func(*task.ModelConfig){"protocol": func(m *task.ModelConfig) { m.Protocol = task.ModelResponses }, "empty-model": func(m *task.ModelConfig) { m.Model = "" }, "control-model": func(m *task.ModelConfig) { m.Model = "gpt\nforged" }, "user-info": func(m *task.ModelConfig) { m.BaseURL = "https://user:pass@gateway/v1" }, "query": func(m *task.ModelConfig) { m.BaseURL = "https://gateway/v1?route=x" }, "force-query": func(m *task.ModelConfig) { m.BaseURL = "https://gateway/v1?" }, "fragment": func(m *task.ModelConfig) { m.BaseURL = "https://gateway/v1#x" }, "header": func(m *task.ModelConfig) { m.APIKey = "key\nforged" }, "empty-key": func(m *task.ModelConfig) { m.APIKey = "" }, "relative-ca": func(m *task.ModelConfig) { m.CAFile = "ca.pem" }, "zero-budget": func(m *task.ModelConfig) { m.MaxOutputTokens = 0 }, "large-budget": func(m *task.ModelConfig) { m.MaxOutputTokens = 16385 }} {
		t.Run(name, func(t *testing.T) {
			env := typedTestEnvironment(t)
			change(env.Model)
			if _, err := modelSettings(env); err == nil {
				t.Fatal("unbound typed model admitted")
			}
		})
	}
}

func TestControllerRequiresExactFreshPrivateAllocation(t *testing.T) {
	for _, change := range []string{"good", "missing", "relative", "symlink", "alias", "nonempty", "public-mode", "inside-home", "inside-work", "encloses-home"} {
		t.Run(change, func(t *testing.T) {
			env := typedTestEnvironment(t)
			switch change {
			case "missing":
				env.ControlDir = ""
			case "relative":
				env.ControlDir = "controller"
			case "symlink":
				p := env.ControlDir + "-alias"
				if err := os.Symlink(env.ControlDir, p); err != nil {
					t.Fatal(err)
				}
				env.ControlDir = p
			case "alias":
				env.ControlDir += "/../controller"
			case "nonempty":
				nativeWrite(t, filepath.Join(env.ControlDir, "old-state"), []byte("old"), 0600)
			case "public-mode":
				os.Chmod(env.ControlDir, 0755)
			case "inside-home":
				env.ControlDir = filepath.Join(env.Home, "controller")
				os.Mkdir(env.ControlDir, 0700)
			case "inside-work":
				env.ControlDir = filepath.Join(env.Workspace, "controller")
				os.Mkdir(env.ControlDir, 0700)
			case "encloses-home":
				env.ControlDir = filepath.Dir(env.Home)
			}
			_, err := privateAllocation(env)
			if change == "good" && err != nil {
				t.Fatal(err)
			}
			if change != "good" && err == nil {
				t.Fatal("invalid controller admitted")
			}
		})
	}
}

func TestTypedTextRejectsPinsAndNativeGoalBeforeRestore(t *testing.T) {
	for _, change := range []string{"pin", "goal", "missing-controller"} {
		t.Run(change, func(t *testing.T) {
			env := typedTestEnvironment(t)
			restore := &unusedRestore{}
			message := "next"
			switch change {
			case "pin":
				env.Skills = []task.LoadedSkill{{Name: "unselected", Manifest: "/unselected/SKILL.md"}}
			case "goal":
				message = "/goal create work"
			case "missing-controller":
				env.ControlDir = ""
			}
			_, err := New().ContinueTask(t.Context(), env, taskSessionID, message, restore)
			if err == nil || restore.called {
				t.Fatal("invalid typed text reached restore", err)
			}
			if _, err := os.Lstat(filepath.Join(env.Home, ".kimi-code")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("rejected typed allocation created config", err)
			}
		})
	}
}

func TestTypedMCPConfigHasOnlyApprovedEnvironmentAndCommand(t *testing.T) {
	env := typedTestEnvironment(t)
	m, err := modelSettings(env)
	if err != nil {
		t.Fatal(err)
	}
	file := &fileTurn{tool: "/approved/report-tool", result: "fresh.json", previous: "out/report.json"}
	if _, err := configureTurn(env, m, file); err != nil {
		t.Fatal(err)
	}
	raw := mustTaskRead(t, filepath.Join(env.Home, ".kimi-code/mcp.json"))
	o, err := object(raw)
	if err != nil {
		t.Fatal(err)
	}
	servers, err := object(o["mcpServers"])
	if err != nil || len(servers) != 1 {
		t.Fatal("unexpected servers", err)
	}
	server, err := object(servers["report"])
	if err != nil || equalField(server, "command", file.tool) != nil || equalField(server, "cwd", env.Workspace) != nil || stringsEqual(server["enabledTools"], "render") != nil {
		t.Fatal("unbound MCP", err)
	}
	vars, err := object(server["env"])
	if err != nil || len(vars) != 2 || equalField(vars, "REPORT_RESULT", file.result) != nil || equalField(vars, "REPORT_PREVIOUS", file.previous) != nil {
		t.Fatal("unexpected MCP environment", err)
	}
	for _, key := range []string{"OPENAI_API_KEY", "KIMI_API_KEY", "MOONSHOT_API_KEY", "GOOGLE_APPLICATION_CREDENTIALS"} {
		if _, ok := vars[key]; ok {
			t.Fatal("empty credential name injected into native MCP", key)
		}
	}
}

func TestTypedExecutionHonorsPreCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	env := typedTestEnvironment(t)
	_, err := New().ExecuteTask(ctx, env, task.Spec{Mode: task.TextTurn, Instruction: "text"})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("pre-cancellation lost", err)
	}
}
