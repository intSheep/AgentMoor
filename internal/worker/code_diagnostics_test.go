package worker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/platform"
	"github.com/intSheep/AgentMoor/internal/task"
)

type codePublicationAdapter struct{ *isolatedExecutionAdapter }

func (a *codePublicationAdapter) ExecuteCode(context.Context, task.Environment, task.Spec, string, string, task.RestoreHistory) (task.Execution, error) {
	return task.Execution{}, a.forbidden()
}

// This controller only supplies synthetic sealed data to the real API/Worker.
// It is not a gVisor acceptance substitute and may never invoke native methods.
type codeOutcomeControl struct{ *isolatedExecutionControl }

func (c *codeOutcomeControl) Start(ctx context.Context, a platform.SandboxAddress) (platform.SandboxRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.starts++
	run, err := c.h.catalog.SandboxRun(ctx, a)
	if err != nil {
		return run, err
	}
	permit, err := c.h.catalog.FenceSandboxCreate(ctx, a, run.Deadline)
	if err != nil || !permit.CreateAllowed {
		return permit.Run, err
	}
	c.creates++
	c.addresses[a.TurnID] = a
	if _, err = c.h.catalog.SealSandboxPodTemplate(ctx, a, "synthetic-sandbox", sandboxPublicationDigest([]byte("fixed synthetic code Pod"))); err != nil {
		return run, err
	}
	uid := uuid.NewString()
	if _, err = c.h.catalog.BindSandboxPod(ctx, a, uid); err != nil {
		return run, err
	}
	var packet []byte
	if a.TurnID == "" {
		workspace := sandboxPublicationWorkspace(c.h.t, "synthetic first successful code delivery")
		session := []byte("opaque original synthetic code session")
		result := sandboxPublicationResult(c.h.adapter.Descriptor(), c.h.session, workspace, session)
		packet = sandboxPublicationEncode(c.h.t, result, workspace, session)
	} else {
		diagnostics := codeDiagnosticFixture(c.h.t)
		meta := nativeguest.BlobMeta{Format: nativeguest.CodeDiagnosticsFormat, MediaType: nativeguest.CodeDiagnosticsMediaType, SHA256: sandboxPublicationDigest(diagnostics), Size: int64(len(diagnostics))}
		d := c.h.adapter.Descriptor()
		result := nativeguest.Result{Version: nativeguest.Protocol, AdapterID: d.ID, AdapterVersion: d.Version, RuntimeVersion: d.TestedRuntime, Error: task.CodeCheckFailed, Diagnostics: &meta}
		var buffer bytes.Buffer
		err = nativeguest.WriteResult(ctx, &buffer, result, func(name string) (io.ReadCloser, error) {
			if name != nativeguest.DiagnosticsFilename {
				return nil, errors.New("unexpected diagnostic envelope slot")
			}
			return io.NopCloser(bytes.NewReader(diagnostics)), nil
		}, nativeguest.DefaultLimits())
		if err != nil {
			return run, err
		}
		packet = buffer.Bytes()
	}
	if _, err = c.h.catalog.SealSandboxOutput(ctx, permit.Capabilities.Output, sandboxPublicationBlob(packet), bytes.NewReader(packet)); err != nil {
		return run, err
	}
	if _, err = c.h.catalog.RecordSandboxTerminal(ctx, a, uid, 0); err != nil {
		return run, err
	}
	if err = fixtureGuestStopped(ctx, c.h.catalog, a, uid, 0); err != nil {
		return run, err
	}
	return c.h.catalog.ConfirmSandboxDeleted(ctx, a, uid)
}

func codeDiagnosticFixture(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, slot := range []struct{ name, data string }{
		{"receipt.json", `{"schema":"synthetic-code-failure.v1","exit_code":1}`},
		{"check.stdout", "actual synthetic test output\n"},
		{"check.stderr", "FAILED (failures=1)\n"},
		{"native.stdout", "synthetic opaque native events\n"},
		{"native.stderr", ""},
	} {
		if err := writer.WriteHeader(&tar.Header{Name: slot.name, Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, Size: int64(len(slot.data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, slot.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestSealedCodeFailurePublishesOnlyDiagnosticsAndKeepsCheckpoint(t *testing.T) {
	h := newIsolatedExecutionHarness(t)
	control := &codeOutcomeControl{h.controller}
	h.realAPI = (&platform.API{Catalog: h.catalog, Secret: h.secret, Temp: t.TempDir(),
		TaskAdapters: map[string]bool{"codex": true}, FileTaskAdapters: map[string]bool{"codex": true}, CodeTaskAdapters: map[string]bool{"codex": true},
		TurnEnabled: func(s asset.Scope) bool { return s == h.scope }, SandboxControl: control,
		SandboxProfiles: func(s asset.Scope) (platform.SandboxExecutionProfile, bool) {
			d := h.adapter.Descriptor()
			return platform.SandboxExecutionProfile{Fingerprint: h.profile().Fingerprint, AdapterID: d.ID, AdapterVersion: d.Version, RuntimeVersion: d.TestedRuntime, CodeEnabled: true}, s == h.scope
		}}).Handler()
	// Upload a genuine, fixed data blob through the ordinary asset API. This
	// fixture does not execute the synthetic source on the test host.
	raw := sandboxPublicationTree(t, []sandboxPublicationEntry{{name: "tests/test_original.py", value: "# opaque synthetic project\n"}})
	file := filepath.Join(t.TempDir(), "project.tar")
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	key := asset.Key{Kind: "workspace", ID: "uploaded-project"}
	meta := asset.Metadata{Key: key, AdapterVersion: h.adapter.Descriptor().Version, RuntimeVersion: h.adapter.Descriptor().TestedRuntime, Format: "workspace-tar.v1", MediaType: "application/x-tar", Name: "project", Origin: "platform-managed", Completeness: "persisted-files", SHA256: sandboxPublicationDigest(raw), Size: int64(len(raw))}
	version, err := h.worker.Publish(t.Context(), asset.Change{Metadata: meta}, file)
	if err != nil {
		t.Fatal(err)
	}
	initial := task.Ref{Key: key, Version: version, SHA256: meta.SHA256, ContentPath: key.ContentPath(version)}
	var record task.Record
	if err = h.saas.JSON(t.Context(), http.MethodPut, h.route(""), task.Spec{Mode: task.CodeTurn, Instruction: "synthetic code", Output: "report.txt", InitialWorkspace: initial}, &record); err != nil {
		t.Fatal(err)
	}
	engine := h.engine()
	engine.Adapter = &codePublicationAdapter{h.adapter}
	if err = engine.RunTask(t.Context(), 0); err != nil {
		t.Fatal("first sealed synthetic success failed", err)
	}
	checkpoint := h.checkpoint()
	oldWorkspace := h.download(checkpoint.Workspace)
	turn := uuid.NewString()
	record = task.Record{}
	if err = h.saas.JSON(t.Context(), http.MethodPut, h.route(turn), task.Question{SessionID: checkpoint.SessionID, Message: "synthetic check failure"}, &record); err != nil || record.Spec.Mode != task.CodeTurn || record.Spec.InitialWorkspace != (task.Ref{}) {
		t.Fatal("code continuation did not inherit mode/parent", record, err)
	}
	next := h.engine()
	next.Adapter = &codePublicationAdapter{h.adapter}
	err = next.RunTurn(t.Context(), turn)
	var failed *isolatedCodeFailure
	if !errors.As(err, &failed) || failed.Code != task.CodeCheckFailed || failed.Diagnostics == (task.Ref{}) {
		t.Fatal("sealed code failure lost its typed diagnostics", err)
	}
	record = task.Record{}
	if err = h.saas.JSON(t.Context(), http.MethodGet, h.route(turn), nil, &record); err != nil || record.State != task.Failed || record.Error != task.CodeCheckFailed || record.Diagnostics != failed.Diagnostics || len(record.Assets) != 0 {
		t.Fatal("failure did not bind diagnostics separately", record, err)
	}
	if !bytes.Equal(h.download(record.Diagnostics), codeDiagnosticFixture(t)) || !reflect.DeepEqual(h.checkpoint(), checkpoint) || !bytes.Equal(h.download(checkpoint.Workspace), oldWorkspace) {
		t.Fatal("failed turn changed prior successful data")
	}
	if h.controller.cancels != 0 || h.controller.creates != 2 || h.adapter.nativeCalls.Load() != 0 {
		t.Fatal("sealed business failure cancelled its proof or invoked native on Worker", h.controller.cancels, h.controller.creates)
	}
	if _, err := os.Lstat(next.Config.Workspace); !os.IsNotExist(err) {
		t.Fatal("failure restored or retained a workspace", err)
	}
}
