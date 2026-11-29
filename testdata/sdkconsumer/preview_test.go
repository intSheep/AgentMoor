//go:build agentmoor_sdk_preview3

package sdkconsumer

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/intSheep/AgentMoor/sdk"
	"github.com/intSheep/AgentMoor/sdk/contracttest"
)

// These methods prove public type closure only. No Code or isolated runtime
// execution is advertised by the existing asset-conformance fixture.
type previewAdapter struct{ consumerAdapter }

var (
	_ sdk.CodeExecutor             = previewAdapter{}
	_ sdk.RuntimeVersionNormalizer = previewAdapter{}
	_ sdk.IsolatedRuntime          = previewAdapter{}
)

func (previewAdapter) Descriptor() sdk.Descriptor {
	return sdk.Descriptor{ID: "external-preview-contract", Version: "synthetic.1", TestedRuntime: testedVersion, TaskModes: []string{sdk.CodeTurn}}
}
func (previewAdapter) ExecuteCode(context.Context, sdk.Environment, sdk.Spec, string, string, sdk.RestoreHistory) (sdk.Execution, error) {
	return sdk.Execution{}, errCompileOnly
}
func (previewAdapter) NormalizeRuntimeVersion(raw string) (string, bool) {
	if raw == "synthetic version header\n"+testedVersion {
		return testedVersion, true
	}
	return raw, false
}
func (previewAdapter) IsolatedModelProtocol() sdk.ModelProtocol { return sdk.ModelResponses }

type codeDeclarationOnly struct{ consumerAdapter }

func (codeDeclarationOnly) Descriptor() sdk.Descriptor { return previewAdapter{}.Descriptor() }

func TestExternalPreviewContracts(t *testing.T) {
	config := sdk.CodeConfig{CheckArgv: []string{"/operator/fixed-check", "--synthetic"}, MaxOutputBytes: 65536}
	if err := config.Validate(); err != nil {
		t.Fatal("public CodeConfig validation unavailable", err)
	}
	for _, protocol := range []sdk.ModelProtocol{sdk.ModelResponses, sdk.ModelChatCompletions, sdk.ModelMessages, sdk.ModelGenerateContent} {
		baseURL := "https://gateway.invalid/v1"
		if protocol == sdk.ModelMessages || protocol == sdk.ModelGenerateContent {
			baseURL = "https://gateway.invalid"
		}
		env := sdk.Environment{Executable: "/operator/runtime", Home: "/allocation/home", Workspace: "/allocation/workspace", ControlDir: "/allocation/controller",
			Model: &sdk.ModelConfig{Protocol: protocol, BaseURL: baseURL, APIKey: "synthetic-run-cap", Model: "synthetic-model", CAFile: "/allocation/public-ca", FileTool: "/operator/file-tool", MaxOutputTokens: 2048}, Code: &config}
		if !env.Model.Protocol.Valid() || env.Code != &config || env.ControlDir == env.Home || env.ControlDir == env.Workspace {
			t.Fatal("public Environment fields lost their type or value")
		}
	}
	if sdk.ModelProtocol("unknown.v1").Valid() {
		t.Fatal("unknown protocol accepted")
	}
	key := sdk.AssetKey{Kind: "workspace", ID: "initial/project"}
	spec := sdk.Spec{Mode: sdk.CodeTurn, Instruction: "synthetic compile/data only", Output: "delivery.tar",
		InitialWorkspace: sdk.AssetRef{Key: key, Version: 3, SHA256: strings.Repeat("a", 64), ContentPath: key.ContentPath(3)}}
	raw, err := json.Marshal(spec)
	var restored sdk.Spec
	if err != nil || !spec.Valid() || json.Unmarshal(raw, &restored) != nil || restored != spec {
		t.Fatal("public pinned Code Spec did not preserve its comparable identity", err)
	}
	spec.Mode = sdk.TextTurn
	if spec.Valid() {
		t.Fatal("initial code workspace accepted for a text task")
	}
	legacy, err := json.Marshal(sdk.Spec{Instruction: "synthetic", Input: "data", Output: "reply.txt"})
	if err != nil || string(legacy) != `{"instruction":"synthetic","input":"data","output":"reply.txt"}` {
		t.Fatal("zero InitialWorkspace changed old Spec JSON", string(legacy), err)
	}
	for _, code := range []string{sdk.CodeNativeFailed, sdk.CodeNativeRejected, sdk.CodeCheckFailed, sdk.CodeIntegrityFailed, sdk.CodeOutputLimited} {
		failure := &sdk.CodeFailure{Code: code, Receipt: []byte(`{"outcome":"failed"}`), CheckStdout: []byte("check"), CheckStderr: []byte("error"), NativeStdout: []byte("native"), NativeStderr: []byte("stderr")}
		if failure.Validate() != nil || failure.Error() != code {
			t.Fatal("public failure fields or fixed code unavailable", code)
		}
	}
	if (&sdk.CodeFailure{Code: "arbitrary", Receipt: []byte("data")}).Validate() == nil || (sdk.CodeConfig{CheckArgv: config.CheckArgv}).Validate() == nil {
		t.Fatal("invalid public failure/config accepted")
	}
	if contracttest.ValidateDescriptor(previewAdapter{}) != nil || contracttest.ValidateDescriptor(codeDeclarationOnly{}) == nil {
		t.Fatal("Code declaration/interface relationship was not checked")
	}
	paths := contracttest.Paths{Workspace: t.TempDir(), Sessions: t.TempDir(), Runtime: t.TempDir()}
	fixture := prepare(t, paths)
	root, err := os.OpenRoot(paths.Workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	put(t, fixture.Native.Executable+".version", []byte("synthetic version header\n"+testedVersion+"\n"), 0600)
	info, err := sdk.Inspect(t.Context(), previewAdapter{}, root, fixture.Native.Executable)
	if err != nil || !info.Tested || info.RuntimeVersion != testedVersion {
		t.Fatal("recognized complete version shape was not normalized", info, err)
	}
	put(t, fixture.Native.Executable+".version", []byte(testedVersion+"\n"), 0600)
	info, err = sdk.Inspect(t.Context(), previewAdapter{}, root, fixture.Native.Executable)
	if err != nil || info.Tested || info.RuntimeVersion != testedVersion {
		t.Fatal("unrecognized canonical-looking version was marked tested", info, err)
	}
	t.Log("EXTERNAL_SDK preview_contracts=data-only code_execution=false isolated_execution=false")
}

const boundedCommand = `#!/bin/sh
set -eu
case "$1" in
duplex)
  [ -z "${SDK_PARENT_SENTINEL+x}" ] && [ "$ONLY" = explicit ] || exit 80
  IFS= read -r line
  printf 'out:%s' "$line"
  printf 'err' >&2
  exit 7;;
budget)
  printf '123456'
  printf 'abcdef' >&2;;
cancel)
  printf ready > "$2"
  exec /bin/sleep 30;;
*) exit 81;;
esac
`

func TestExternalCommandOutputContracts(t *testing.T) {
	workspace := t.TempDir()
	exe := filepath.Join(t.TempDir(), "trusted-synthetic-command")
	put(t, exe, []byte(boundedCommand), 0700)
	t.Setenv("SDK_PARENT_SENTINEL", "synthetic-parent-only")
	t.Run("duplex-exit", func(t *testing.T) {
		out, err := sdk.RunCLIWithOutput(t.Context(), exe, workspace, []string{"ONLY=explicit"}, strings.NewReader("hello\n"), 128, 128, "duplex")
		if err == nil || out.ExitCode != 7 || string(out.Stdout) != "out:hello" || string(out.Stderr) != "err" || out.StartedAt.IsZero() || out.CompletedAt.Before(out.StartedAt) {
			t.Fatal("actual exit/streams/explicit environment contract failed", out, err)
		}
	})
	t.Run("shared-budget", func(t *testing.T) {
		out, err := sdk.RunCLIWithOutputBudget(t.Context(), exe, workspace, nil, nil, 8, 8, 10, "budget")
		if !errors.Is(err, sdk.ErrOutputLimit) || len(out.Stdout)+len(out.Stderr) > 10 || len(out.Stdout) > 8 || len(out.Stderr) > 8 {
			t.Fatal("shared output budget did not reject combined overflow", out, err)
		}
	})
	t.Run("cancel-active", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		ready := filepath.Join(workspace, "ready")
		done := make(chan error, 1)
		go func() {
			_, err := sdk.RunCLIWithOutput(ctx, exe, workspace, nil, nil, 128, 128, "cancel", ready)
			done <- err
		}()
		for {
			if raw, err := os.ReadFile(ready); err == nil && string(raw) == "ready" {
				break
			}
			select {
			case err := <-done:
				t.Fatal("synthetic command ended before active cancellation", err)
			case <-ctx.Done():
				t.Fatal("synthetic command never became active")
			case <-time.After(5 * time.Millisecond):
			}
		}
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal("active command did not return original cancellation", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("assigned command group did not stop promptly")
		}
	})
	t.Log("EXTERNAL_SDK command_helpers=trusted-generated-only shared_budget=true active_cancel=true sandbox_proof=false")
}
