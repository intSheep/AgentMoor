package platform

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/task"
)

func platformDiagnosticTar(t *testing.T) []byte {
	return platformDiagnosticTarWith(t, "")
}
func platformDiagnosticTarWith(t *testing.T, note string) []byte {
	t.Helper()
	var out bytes.Buffer
	writer := tar.NewWriter(&out)
	for _, name := range []string{"receipt.json", "check.stdout", "check.stderr", "native.stdout", "native.stderr"} {
		body := []byte("original synthetic " + name + note)
		if name == "receipt.json" {
			body = []byte(`{"check_exit":1,"status":"failed"}`)
		}
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body)), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR, ModTime: time.Unix(0, 0)}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func codePublishDiagnostic(t *testing.T, c *Catalog, s asset.Scope, turn string, raw []byte, base int64) task.Ref {
	t.Helper()
	ch := change(string(raw), base)
	ch.Key = diagnosticKey(turn)
	ch.Format, ch.MediaType, ch.Origin = nativeguest.CodeDiagnosticsFormat, nativeguest.CodeDiagnosticsMediaType, "sandbox-diagnostics"
	ticket := upload(t, c, s, ch, string(raw))
	version, err := c.Commit(t.Context(), s, ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task.Ref{Key: ch.Key, Version: version, SHA256: ch.SHA256, ContentPath: ch.Key.ContentPath(version)}
}

type codePlatformFixture struct {
	auditFixture
	address     SandboxAddress
	profile     SandboxExecutionProfile
	spec        task.Spec
	api         *API
	client      *Client
	run         SandboxRun
	finish      task.Finish
	diagnostics []byte
}

// Synthetic sealed transport; no CLI, project command or Kubernetes runs.
func newCodePlatformFixture(t *testing.T) *codePlatformFixture {
	t.Helper()
	return newCodePlatformFixtureWithCatalog(t, newAuditFixture(t), scope("code-failure-"+uuid.NewString()[:8]))
}

func newCodePlatformFixtureWithCatalog(t *testing.T, catalog auditFixture, s asset.Scope) *codePlatformFixture {
	t.Helper()
	f := &codePlatformFixture{auditFixture: catalog}
	f.address = SandboxAddress{Scope: s, Attempt: uuid.NewString()}
	f.profile = handoffProfile(s)
	f.profile.CodeEnabled = true
	project := handoffPublish(t, f.c, s, asset.Key{Kind: "workspace", ID: "projects/source"}, handoffTree(t, "main.py", "# original synthetic project\n"), "workspace-tar.v1", "application/x-tar", "", 0)
	f.spec = task.Spec{Mode: task.CodeTurn, Instruction: "edit original project", Output: "delivery.tar", InitialWorkspace: project}
	if _, err := f.c.submitTask(t.Context(), taskAddress{Scope: s}, f.spec); err != nil {
		t.Fatal(err)
	}
	if _, err := f.c.claimTask(t.Context(), taskAddress{Scope: s}, task.Claim{Attempt: f.address.Attempt, ExecutionPolicy: task.ExecutionUntrustedIsolated}); err != nil {
		t.Fatal(err)
	}
	run, request, err := f.c.PrepareSandboxInput(t.Context(), f.address, f.profile)
	if err != nil {
		t.Fatal(err)
	}
	permit, err := f.c.FenceSandboxCreate(t.Context(), f.address, run.Deadline)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.c.SealSandboxPodTemplate(t.Context(), f.address, "handoff-fixture", sandboxTestProfile); err != nil {
		t.Fatal(err)
	}
	pod := uuid.NewString()
	if _, err = f.c.BindSandboxPod(t.Context(), f.address, pod); err != nil {
		t.Fatal(err)
	}
	f.diagnostics = platformDiagnosticTar(t)
	blob := sandboxTestBlob(string(f.diagnostics))
	meta := nativeguest.BlobMeta{Format: nativeguest.CodeDiagnosticsFormat, MediaType: nativeguest.CodeDiagnosticsMediaType, SHA256: blob.SHA256, Size: blob.Size}
	result := nativeguest.Result{Version: nativeguest.Protocol, AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, RuntimeVersion: request.RuntimeVersion, Error: task.CodeCheckFailed, Diagnostics: &meta}
	var output bytes.Buffer
	if err = nativeguest.WriteResult(t.Context(), &output, result, func(name string) (io.ReadCloser, error) {
		if name != nativeguest.DiagnosticsFilename {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(bytes.NewReader(f.diagnostics)), nil
	}, nativeguest.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if _, err = f.c.SealSandboxOutput(t.Context(), permit.Capabilities.Output, sandboxTestBlob(output.String()), bytes.NewReader(output.Bytes())); err != nil {
		t.Fatal(err)
	}
	if _, err = f.c.RecordSandboxTerminal(t.Context(), f.address, pod, 0); err != nil {
		t.Fatal(err)
	}
	sandboxTestGuestStop(t, f.c, f.address, pod, 0)
	f.run, err = f.c.ConfirmSandboxDeleted(t.Context(), f.address, pod)
	if err != nil {
		t.Fatal(err)
	}
	f.finish = task.Finish{Attempt: f.address.Attempt, Error: task.CodeCheckFailed, Diagnostics: codePublishDiagnostic(t, f.c, s, "", f.diagnostics, 0)}
	secret := bytes.Repeat([]byte{61}, 32)
	f.api = &API{Catalog: f.c, Secret: secret, Temp: t.TempDir(), CodeTaskAdapters: map[string]bool{s.Adapter: true}, SandboxControl: &handoffControl{c: f.c}, SandboxProfiles: func(got asset.Scope) (SandboxExecutionProfile, bool) { return f.profile, got == s }, TurnEnabled: func(asset.Scope) bool { return true }}
	server := httptest.NewServer(f.api.Handler())
	t.Cleanup(server.Close)
	token, err := Issue(secret, Grant{Scope: s, Read: true, Write: true, Submit: true, Execute: true, Expires: time.Now().Add(time.Hour).Unix()}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.client, err = NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *codePlatformFixture) route() string { return "/v1/tasks/" + f.address.Scope.Runtime }

func TestCodeDiagnosticsActualHTTPAtomicFailureACKAndRetention(t *testing.T) {
	f := newCodePlatformFixture(t)
	before := len(auditEvents(t, f.r, f.address.Scope))
	var record task.Record
	if err := f.client.JSON(t.Context(), "POST", f.route()+"/finish", f.finish, &record); err != nil {
		t.Fatal(err)
	}
	if record.State != task.Failed || record.Diagnostics != f.finish.Diagnostics || len(record.Assets) != 0 || record.Error != task.CodeCheckFailed {
		t.Fatal("failure produced success state", record)
	}
	if _, err := f.c.latestCheckpoint(t.Context(), f.address.Scope); !errors.Is(err, ErrConflict) {
		t.Fatal("failed initial code created checkpoint", err)
	}
	events := auditEvents(t, f.r, f.address.Scope)
	if len(events) != before+3 {
		t.Fatal("failure, proof and diagnostic link not atomic")
	}
	actions := []string{events[len(events)-3].Action, events[len(events)-2].Action, events[len(events)-1].Action}
	if strings.Join(actions, ",") != "task.failed,sandbox.failure_accepted,diagnostics.linked" {
		t.Fatal(actions)
	}
	accepted := events[len(events)-2]
	linked := events[len(events)-1]
	if accepted.RunID != f.run.ID || accepted.PodUID != f.run.PodUID || accepted.Digest != f.run.Output.SHA256 || linked.Digest != f.finish.Diagnostics.SHA256 || linked.SessionIDSHA256 != "" {
		t.Fatal("failure audit lost immutable source")
	}
	// ACK replay does not re-open the old envelope or require a still-enabled profile.
	f.api.SandboxProfiles = nil
	f.api.SandboxControl = nil
	if err := os.Remove(filepath.Join(f.objects.Dir, sandboxObjectKey(f.address.Scope, SandboxInput, f.run.Input.SHA256))); err != nil {
		t.Fatal(err)
	}
	if err := f.client.JSON(t.Context(), "POST", f.route()+"/finish", f.finish, &record); err != nil || len(auditEvents(t, f.r, f.address.Scope)) != len(events) {
		t.Fatal("failure ACK replay changed audit or needed retired input", err)
	}
	changed := f.finish
	changed.Diagnostics = codePublishDiagnostic(t, f.c, f.address.Scope, "", platformDiagnosticTarWith(t, " changed revision"), 1)
	if changed.Diagnostics == f.finish.Diagnostics {
		t.Fatal("test did not create a distinct revision")
	}
	if err := f.client.JSON(t.Context(), "POST", f.route()+"/finish", changed, &record); !errors.Is(err, ErrConflict) {
		t.Fatal("same Error accepted a different diagnostic revision", err)
	}
	if _, err := f.c.Collect(t.Context(), f.address.Scope, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	metadata, stream, err := f.client.Content(t.Context(), f.finish.Diagnostics.Key, f.finish.Diagnostics.Version)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(stream)
	stream.Close()
	if err != nil || metadata.SHA256 != f.finish.Diagnostics.SHA256 || !bytes.Equal(raw, f.diagnostics) {
		t.Fatal("old diagnostic changed after head advance/collection", err)
	}
}

func TestCodeClaimRequiresIsolationAndInitialWorkspaceRemainsPinned(t *testing.T) {
	f := newCodePlatformFixture(t)
	// A newer workspace head cannot alter the exact initial allocation.
	handoffPublish(t, f.c, f.address.Scope, f.spec.InitialWorkspace.Key, handoffTree(t, "main.py", "# newer unselected project\n"), "workspace-tar.v1", "application/x-tar", "", 1)
	request, _, err := f.c.sandboxRequest(t.Context(), f.address.Scope, f.run.Source, f.profile)
	if err != nil || request.Workspace == nil || request.Workspace.SHA256 != f.spec.InitialWorkspace.SHA256 || request.Session != nil || request.ParentSessionID != "" {
		t.Fatal("initial code ref followed mutable head", err)
	}
	for _, policy := range []string{"", task.ExecutionTrustedLocal} {
		if _, err := f.c.claimTask(t.Context(), taskAddress{Scope: f.address.Scope}, task.Claim{Attempt: f.address.Attempt, ExecutionPolicy: policy}); !errors.Is(err, errUnsupported) {
			t.Fatal("Catalog accepted local/default code even as ACK replay", err)
		}
	}
	for _, condition := range []string{"missing-profile", "disabled-code", "missing-controller", "missing-capability"} {
		t.Run(condition, func(t *testing.T) {
			savedProfiles, savedController, savedCapability := f.api.SandboxProfiles, f.api.SandboxControl, f.api.CodeTaskAdapters
			defer func() {
				f.api.SandboxProfiles, f.api.SandboxControl, f.api.CodeTaskAdapters = savedProfiles, savedController, savedCapability
			}()
			switch condition {
			case "missing-profile":
				f.api.SandboxProfiles = nil
			case "disabled-code":
				f.api.SandboxProfiles = func(asset.Scope) (SandboxExecutionProfile, bool) {
					p := f.profile
					p.CodeEnabled = false
					return p, true
				}
			case "missing-controller":
				f.api.SandboxControl = nil
			case "missing-capability":
				f.api.CodeTaskAdapters = nil
			}
			var record task.Record
			if err := f.client.JSON(t.Context(), "PUT", f.route(), f.spec, &record); err == nil {
				t.Fatal("unconfigured code submit accepted")
			}
			if err := f.client.JSON(t.Context(), "POST", f.route()+"/claim", task.Claim{Attempt: f.address.Attempt, ExecutionPolicy: task.ExecutionUntrustedIsolated}, &record); err == nil {
				t.Fatal("unconfigured code claim accepted")
			}
		})
	}
}

func TestCodeDiagnosticsRejectMismatchedProofAndCancelledOrExpiredRun(t *testing.T) {
	for _, condition := range []string{"wrong-code", "cross-turn-ref", "wrong-sha", "wrong-origin", "unsealed-output", "missing-stop", "not-deleted", "different-profile", "cancelled", "expired"} {
		t.Run(condition, func(t *testing.T) {
			f := newCodePlatformFixture(t)
			finish := f.finish
			switch condition {
			case "wrong-code":
				finish.Error = task.CodeNativeRejected
			case "cross-turn-ref":
				finish.Diagnostics.ID = "turns/" + uuid.NewString() + "/diagnostics/diagnostics.tar"
				finish.Diagnostics.ContentPath = finish.Diagnostics.Key.ContentPath(finish.Diagnostics.Version)
			case "wrong-sha":
				finish.Diagnostics.SHA256 = strings.Repeat("f", 64)
			case "wrong-origin":
				var raw string
				if err := f.c.db.QueryRowContext(t.Context(), "SELECT metadata FROM revisions WHERE scope=$1 AND kind=$2 AND asset_id=$3 AND version=$4", f.address.Scope.Prefix(), finish.Diagnostics.Kind, finish.Diagnostics.ID, finish.Diagnostics.Version).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var m asset.Metadata
				json.Unmarshal([]byte(raw), &m)
				m.Origin = "unrelated"
				rawBytes, _ := json.Marshal(m)
				if _, err := f.c.db.ExecContext(t.Context(), "UPDATE revisions SET metadata=$1 WHERE scope=$2 AND kind=$3 AND asset_id=$4 AND version=$5", string(rawBytes), f.address.Scope.Prefix(), finish.Diagnostics.Kind, finish.Diagnostics.ID, finish.Diagnostics.Version); err != nil {
					t.Fatal(err)
				}
			case "different-profile":
				f.api.SandboxProfiles = func(asset.Scope) (SandboxExecutionProfile, bool) {
					p := f.profile
					p.Fingerprint = strings.Repeat("d", 64)
					return p, true
				}
			case "cancelled":
				if _, err := f.c.cancelTask(t.Context(), taskAddress{Scope: f.address.Scope}); err != nil {
					t.Fatal(err)
				}
			case "expired":
				slot, err := f.c.readStoredTask(t.Context(), taskAddress{Scope: f.address.Scope})
				if err != nil {
					t.Fatal(err)
				}
				slot.Deadline = time.Now().Add(-time.Second)
				raw, _ := json.Marshal(slot.Record)
				if _, err = f.c.db.ExecContext(t.Context(), "UPDATE tasks SET record=$1 WHERE scope=$2", string(raw), f.address.Scope.Prefix()); err != nil {
					t.Fatal(err)
				}
			default:
				run := f.run
				if condition == "unsealed-output" {
					run.Output.Sealed = false
				}
				if condition == "missing-stop" {
					run.GuestStopProof = nil
				}
				if condition == "not-deleted" {
					run.PodDeleted = false
				}
				raw, _ := json.Marshal(run)
				if _, err := f.c.db.ExecContext(t.Context(), "UPDATE sandbox_runs SET record=$1 WHERE scope=$2 AND id=$3", string(raw), f.address.Scope.Prefix(), run.ID); err != nil {
					t.Fatal(err)
				}
			}
			before := len(auditEvents(t, f.r, f.address.Scope))
			var record task.Record
			if err := f.client.JSON(t.Context(), "POST", f.route()+"/finish", finish, &record); err == nil {
				t.Fatal("unbound diagnostic accepted")
			}
			if len(auditEvents(t, f.r, f.address.Scope)) != before {
				t.Fatal("rejected receipt emitted audit")
			}
		})
	}
}

func TestDisabledCodeProfileStillPermitsStatusAndCleanup(t *testing.T) {
	f := newCodePlatformFixture(t)
	control := f.api.SandboxControl.(*handoffControl)
	f.api.SandboxProfiles = func(asset.Scope) (SandboxExecutionProfile, bool) {
		p := f.profile
		p.CodeEnabled = false
		return p, true
	}
	if _, _, err := f.c.PrepareSandboxInput(t.Context(), f.address, SandboxExecutionProfile{Fingerprint: f.profile.Fingerprint, AdapterID: f.profile.AdapterID, AdapterVersion: f.profile.AdapterVersion, RuntimeVersion: f.profile.RuntimeVersion}); !errors.Is(err, errUnsupported) {
		t.Fatal("disabled code profile could prepare", err)
	}
	var status SandboxTaskStatus
	if err := f.client.JSON(t.Context(), "POST", f.route()+"/sandbox/status", map[string]string{"attempt": f.address.Attempt}, &status); err != nil || control.reconciles != 1 {
		t.Fatal("code capability removal blocked status", err)
	}
	if err := f.client.JSON(t.Context(), "POST", f.route()+"/sandbox/cancel", map[string]string{"attempt": f.address.Attempt}, &status); err != nil || control.cancellations != 1 {
		t.Fatal("code capability removal blocked cleanup", err)
	}
}

func TestInitialCodeWorkspaceRevisionAuthorization(t *testing.T) {
	f := newCodePlatformFixture(t)
	valid := f.spec.InitialWorkspace
	foreignScope := f.address.Scope
	foreignScope.Tenant = "foreign-code-tenant"
	foreign := handoffPublish(t, f.c, foreignScope, asset.Key{Kind: "workspace", ID: "projects/foreign"}, handoffTree(t, "main.py", "foreign project"), "workspace-tar.v1", "application/x-tar", "", 0)
	wrongFormat := handoffPublish(t, f.c, f.address.Scope, asset.Key{Kind: "workspace", ID: "projects/not-tar"}, []byte("not a project archive"), "file.v1", "text/plain", "", 0)
	for name, ref := range map[string]task.Ref{"foreign-scope": foreign, "wrong-format": wrongFormat, "missing-version": {Key: valid.Key, Version: 99, SHA256: valid.SHA256, ContentPath: valid.Key.ContentPath(99)}, "wrong-digest": {Key: valid.Key, Version: valid.Version, SHA256: strings.Repeat("f", 64), ContentPath: valid.ContentPath}, "wrong-content-path": {Key: valid.Key, Version: valid.Version, SHA256: valid.SHA256, ContentPath: "/wrong"}} {
		t.Run(name, func(t *testing.T) {
			spec := f.spec
			spec.InitialWorkspace = ref
			var row task.Record
			if err := f.client.JSON(t.Context(), "PUT", f.route(), spec, &row); err == nil {
				t.Fatal("unauthorized project revision accepted")
			}
			stored, err := f.c.readStoredTask(t.Context(), taskAddress{Scope: f.address.Scope})
			if err != nil || stored.Spec != f.spec {
				t.Fatal("rejected initial ref changed frozen task", err)
			}
		})
	}
}
