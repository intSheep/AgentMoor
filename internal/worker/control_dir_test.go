package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

func TestControlDirectoryRequiresSeparateExplicitTrustedAllocation(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	valid := Config{Scope: asset.Scope{Tenant: "fixture", Project: "controller", Runtime: "one", Adapter: "fixture"},
		Endpoint: "https://platform.synthetic", Workspace: filepath.Join(base, "work"), StateDir: filepath.Join(base, "state"),
		Sessions: filepath.Join(base, "sessions"), RuntimeCLI: filepath.Join(base, "cli"),
		ControlDir: filepath.Join(base, "controller"), ExecutionPolicy: ExecutionTrustedLocal}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*Config)
	}{
		{"implicit-policy", func(c *Config) { c.ExecutionPolicy = "" }},
		{"untrusted-policy", func(c *Config) { c.ExecutionPolicy = ExecutionUntrustedIsolated }},
		{"no-runtime", func(c *Config) { c.RuntimeCLI = "" }},
		{"relative", func(c *Config) { c.ControlDir = "controller" }},
		{"unclean", func(c *Config) { c.ControlDir += "/../controller" }},
		{"state-child", func(c *Config) { c.ControlDir = filepath.Join(c.StateDir, "controller") }},
		{"state-parent", func(c *Config) { c.ControlDir = base }},
		{"work-child", func(c *Config) { c.ControlDir = filepath.Join(c.Workspace, "controller") }},
		{"sessions-child", func(c *Config) { c.ControlDir = filepath.Join(c.Sessions, "controller") }},
		{"runtime-child", func(c *Config) { c.RuntimeCLI = filepath.Join(c.ControlDir, "cli") }},
		{"symlink-parent", func(c *Config) {
			alias := filepath.Join(base, "alias")
			if err := os.Symlink(base, alias); err != nil {
				t.Fatal(err)
			}
			c.ControlDir = filepath.Join(alias, "controller")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := valid
			tc.edit(&c)
			if err := c.Validate(); err == nil {
				t.Fatal("unsafe control directory accepted")
			}
		})
	}
	legacy := valid
	legacy.ControlDir, legacy.ExecutionPolicy = "", ""
	if err := legacy.Validate(); err != nil {
		t.Fatalf("zero-value legacy allocation changed: %v", err)
	}
}

type controllerRuntime struct {
	publicationRuntime
	t      *testing.T
	calls  *int
	fail   bool
	expect string
}

func (a controllerRuntime) ExecuteFile(ctx context.Context, env task.Environment, spec task.Spec, result, session string, history task.RestoreHistory) (task.Execution, error) {
	*a.calls++
	info, err := os.Stat(env.ControlDir)
	if err != nil || env.ControlDir != a.expect || !info.IsDir() || info.Mode().Perm() != 0700 {
		a.t.Fatalf("runtime did not receive its fresh private allocation: %v", err)
	}
	entries, err := os.ReadDir(env.ControlDir)
	if err != nil || len(entries) != 0 {
		a.t.Fatal("runtime received a populated control directory")
	}
	if err := os.WriteFile(filepath.Join(env.ControlDir, "native-owned"), []byte("ephemeral"), 0600); err != nil {
		a.t.Fatal(err)
	}
	if a.fail {
		return task.Execution{}, fmt.Errorf("synthetic native execution failure")
	}
	return a.publicationRuntime.ExecuteFile(ctx, env, spec, result, session, history)
}

func TestTaskControlDirectoryCleanupPreservesExistingAllocations(t *testing.T) {
	for _, condition := range []string{"success", "native-error", "existing-directory", "existing-symlink"} {
		t.Run(condition, func(t *testing.T) {
			h := newPublicationHarness(t)
			e := h.engine()
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			e.Config.ControlDir = filepath.Join(parent, "controller")
			e.Config.ExecutionPolicy = ExecutionTrustedLocal
			calls := 0
			e.Adapter = controllerRuntime{publicationRuntime: h.runtime, t: t, calls: &calls, fail: condition == "native-error", expect: e.Config.ControlDir}
			var row task.Record
			if err := h.saas.JSON(t.Context(), "PUT", "/v1/tasks/report", task.Spec{Mode: task.FileTurn, Instruction: "bounded synthetic report", Output: "report.txt"}, &row); err != nil {
				t.Fatal(err)
			}
			var sentinel string
			if condition == "existing-directory" || condition == "existing-symlink" {
				target := e.Config.ControlDir
				if condition == "existing-symlink" {
					target = filepath.Join(parent, "unassigned")
					if err := os.Symlink(target, e.Config.ControlDir); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				sentinel = filepath.Join(target, "keep")
				if err := os.WriteFile(sentinel, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = e.RunTask(t.Context(), 0)
			if condition == "success" && err != nil || condition != "success" && err == nil {
				t.Fatalf("unexpected task result: %v", err)
			}
			if sentinel != "" {
				data, readErr := os.ReadFile(sentinel)
				if readErr != nil || string(data) != "original" || calls != 0 {
					t.Fatal("existing allocation changed or native runtime started")
				}
				if _, err := os.Lstat(e.Config.ControlDir); err != nil {
					t.Fatal("rejected allocation was removed")
				}
			} else if _, err := os.Lstat(e.Config.ControlDir); !errors.Is(err, os.ErrNotExist) || calls != 1 {
				t.Fatalf("owned controller not cleaned after runtime: %v; calls=%d", err, calls)
			}
		})
	}
}
