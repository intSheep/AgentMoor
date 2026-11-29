package nativeguest

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

func codeBundleRequest(t *testing.T) (Request, []byte) {
	t.Helper()
	raw := bundleTree(t, "main.py", []byte("# original synthetic project\n"))
	meta := bundleTestMeta(raw, "workspace-tar.v1", "application/x-tar")
	key := asset.Key{Kind: "workspace", ID: "projects/original"}
	req := bundleTestRequest()
	req.Spec = task.Spec{Mode: task.CodeTurn, Instruction: "edit synthetic project", Output: "delivery.tar", InitialWorkspace: task.Ref{Key: key, Version: 1, SHA256: meta.SHA256, ContentPath: key.ContentPath(1)}}
	req.Workspace = &meta
	return req, raw
}

func codeFailureFixture() *task.CodeFailure {
	return &task.CodeFailure{Code: task.CodeCheckFailed, Receipt: []byte(`{"status":"failed","check_exit":1}`), CheckStdout: []byte("synthetic actual check output"), CheckStderr: []byte("synthetic assertion failed"), NativeStdout: []byte("original synthetic native stdout\n"), NativeStderr: []byte("original synthetic native stderr\n")}
}

func TestCodeFailureEnvelopeOnlyContainsBoundedDiagnostics(t *testing.T) {
	req, _ := codeBundleRequest(t)
	raw, err := diagnosticBytes(codeFailureFixture(), task.MaxCodeCheckOutput)
	if err != nil {
		t.Fatal(err)
	}
	meta := bundleTestMeta(raw, CodeDiagnosticsFormat, CodeDiagnosticsMediaType)
	result := Result{Version: Protocol, AdapterID: req.AdapterID, AdapterVersion: req.AdapterVersion, RuntimeVersion: req.RuntimeVersion, Error: task.CodeCheckFailed, Diagnostics: &meta}
	var envelope bytes.Buffer
	if err = WriteResult(t.Context(), &envelope, result, bundleOpen(map[string][]byte{DiagnosticsFilename: raw}), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	for _, inspect := range []bool{true, false} {
		var got Result
		if inspect {
			got, err = InspectResult(t.Context(), bytes.NewReader(envelope.Bytes()), req, DefaultLimits())
		} else {
			dir := filepath.Join(t.TempDir(), "result")
			got, err = ReadResult(t.Context(), bytes.NewReader(envelope.Bytes()), dir, req, DefaultLimits())
			if err == nil {
				entries, e := os.ReadDir(dir)
				if e != nil || len(entries) != 2 {
					t.Fatal("failure captured success state", e)
				}
				if b, e := os.ReadFile(filepath.Join(dir, DiagnosticsFilename)); e != nil || !bytes.Equal(b, raw) {
					t.Fatal("diagnostics bytes changed", e)
				}
			}
		}
		if err != nil || got.Error != task.CodeCheckFailed || got.Workspace != (BlobMeta{}) || got.Session != (BlobMeta{}) || got.SessionID != "" || got.Text != "" {
			t.Fatal("failure not distinct from success", got, err)
		}
	}
	wrongMode := req
	wrongMode.Spec.Mode = task.FileTurn
	wrongMode.Spec.InitialWorkspace = task.Ref{}
	wrongMode.Workspace = nil
	if _, err = InspectResult(t.Context(), bytes.NewReader(envelope.Bytes()), wrongMode, DefaultLimits()); err == nil {
		t.Fatal("file task accepted code failure")
	}
	for _, change := range []func(*Result){func(r *Result) { r.Text = "fake success" }, func(r *Result) { r.SessionID = "fake-session" }, func(r *Result) { r.Workspace = meta }, func(r *Result) { r.Error = "unknown_error" }, func(r *Result) { r.Diagnostics = nil }} {
		bad := result
		change(&bad)
		if bad.Match(req) == nil {
			t.Fatal("mixed/unknown failure outcome accepted")
		}
	}
}

func TestDiagnosticsRejectExtraSlotsLinksTruncationAndCombinedBudget(t *testing.T) {
	valid, err := diagnosticBytes(codeFailureFixture(), task.MaxCodeCheckOutput)
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateDiagnostics(t.Context(), bytes.NewReader(valid)); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{"truncated": valid[:len(valid)-1], "trailing": append(bytes.Clone(valid), 1), "wrong-slot": bytes.Replace(valid, []byte("receipt.json"), []byte("unknown.json"), 1)} {
		t.Run(name, func(t *testing.T) {
			if ValidateDiagnostics(t.Context(), bytes.NewReader(raw)) == nil {
				t.Fatal("unsafe diagnostics admitted")
			}
		})
	}
	var linked bytes.Buffer
	writer := tar.NewWriter(&linked)
	if err = writer.WriteHeader(&tar.Header{Name: "receipt.json", Linkname: "/outside", Typeflag: tar.TypeSymlink, Mode: 0600, Format: tar.FormatUSTAR}); err != nil {
		t.Fatal(err)
	}
	writer.Close()
	if ValidateDiagnostics(t.Context(), bytes.NewReader(linked.Bytes())) == nil {
		t.Fatal("linked diagnostics accepted")
	}
	failure := codeFailureFixture()
	failure.CheckStdout = bytes.Repeat([]byte("x"), task.MaxCodeCheckOutput)
	failure.CheckStderr = []byte("x")
	if _, err = diagnosticBytes(failure, task.MaxCodeCheckOutput); err == nil {
		t.Fatal("combined stdout/stderr budget not enforced")
	}
	failure = codeFailureFixture()
	if _, err = diagnosticBytes(failure, 1); err == nil {
		t.Fatal("assigned check bound not enforced")
	}
	failure.Receipt = []byte("not JSON")
	if _, err = diagnosticBytes(failure, task.MaxCodeCheckOutput); err == nil {
		t.Fatal("non-JSON receipt accepted")
	}
}

type codeExecutionFixture struct {
	executionFixture
	failure bool
}

func (a codeExecutionFixture) ExecuteCode(ctx context.Context, env task.Environment, spec task.Spec, result, id string, history task.RestoreHistory) (task.Execution, error) {
	if env.Code == nil || env.Code.Validate() != nil {
		return task.Execution{}, fmt.Errorf("missing code configuration")
	}
	if raw, err := os.ReadFile(filepath.Join(env.Workspace, "main.py")); err != nil || !bytes.Contains(raw, []byte("original synthetic project")) {
		return task.Execution{}, fmt.Errorf("original project was not restored")
	}
	if a.failure {
		return task.Execution{}, codeFailureFixture()
	}
	return a.executionFixture.ExecuteFile(ctx, env, spec, result, id, history)
}

func TestGuestCodeDispatchRestoresProjectAndFailureSealsWithoutSuccess(t *testing.T) {
	_, exe, base := executionEnvironment(t)
	req, project := codeBundleRequest(t)
	req.AdapterID, req.AdapterVersion, req.RuntimeVersion = base.AdapterID, base.AdapterVersion, base.RuntimeVersion
	input := bundleWrite(t, req, map[string][]byte{"workspace.tar": project})
	code := &task.CodeConfig{CheckArgv: []string{"/synthetic/deployment/check"}, MaxOutputBytes: task.MaxCodeCheckOutput}
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			var out bytes.Buffer
			root := filepath.Join(t.TempDir(), "guest")
			err := ExecuteWithConfiguration(t.Context(), codeExecutionFixture{failure: failure}, exe, root, bytes.NewReader(input), &out, DefaultLimits(), nil, code)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = os.Stat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("guest root retained", err)
			}
			got, err := InspectResult(t.Context(), bytes.NewReader(out.Bytes()), req, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if failure {
				if got.Error != task.CodeCheckFailed || got.SessionID != "" {
					t.Fatal("business failure became success")
				}
			} else if got.Error != "" || got.SessionID == "" {
				t.Fatal("code success omitted original session")
			}
		})
	}
	var out bytes.Buffer
	if err := ExecuteWithModel(t.Context(), codeExecutionFixture{}, exe, filepath.Join(t.TempDir(), "without-code"), bytes.NewReader(input), &out, DefaultLimits(), nil); err == nil || out.Len() != 0 {
		t.Fatal("missing trusted CodeConfig admitted")
	}
}

func TestLegacyResultJSONDoesNotGainCodeFields(t *testing.T) {
	m := BlobMeta{Format: "fixture", MediaType: "application/octet-stream", SHA256: strings.Repeat("a", 64), Size: 1}
	r := Result{Version: Protocol, AdapterID: "fixture", AdapterVersion: "1", RuntimeVersion: "1", SessionID: "fixture", Text: "", Workspace: m, Session: m}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var old struct {
		Version        string   `json:"version"`
		AdapterID      string   `json:"adapter_id"`
		AdapterVersion string   `json:"adapter_version"`
		RuntimeVersion string   `json:"runtime_version"`
		SessionID      string   `json:"session_id"`
		Text           string   `json:"text"`
		Workspace      BlobMeta `json:"workspace"`
		Session        BlobMeta `json:"session"`
	}
	if err = json.Unmarshal(raw, &old); err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(old)
	if !bytes.Equal(raw, before) {
		t.Fatal("old success JSON bytes changed")
	}
}

func TestCodeRequestOnlyAllowsAssignedInitialWorkspaceOrCompleteParent(t *testing.T) {
	request, _ := codeBundleRequest(t)
	if err := request.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*Request){
		"missing-ref":         func(r *Request) { r.Spec.InitialWorkspace = task.Ref{} },
		"missing-workspace":   func(r *Request) { r.Workspace = nil },
		"initial-session":     func(r *Request) { m := *r.Workspace; r.Session = &m },
		"wrong-original-hash": func(r *Request) { m := *r.Workspace; m.SHA256 = strings.Repeat("b", 64); r.Workspace = &m },
		"file-with-project":   func(r *Request) { r.Spec.Mode = task.FileTurn; r.Spec.InitialWorkspace = task.Ref{} },
	} {
		t.Run(name, func(t *testing.T) {
			bad := request
			edit(&bad)
			if bad.Validate() == nil {
				t.Fatal("invalid initial project shape accepted")
			}
		})
	}
	parent := request
	parent.Spec.InitialWorkspace = task.Ref{}
	parent.ParentSessionID = "original-session"
	session := bundleTestMeta([]byte("session"), "fixture-session.v1", "application/octet-stream")
	parent.Session = &session
	if err := parent.Validate(); err != nil {
		t.Fatal("complete code continuation rejected", err)
	}
	parent.Spec.InitialWorkspace = request.Spec.InitialWorkspace
	if parent.Validate() == nil {
		t.Fatal("continuation accepted two competing workspace sources")
	}
}

type cancellingCodeFixture struct {
	executionFixture
	cancel context.CancelFunc
}

func (a cancellingCodeFixture) ExecuteCode(context.Context, task.Environment, task.Spec, string, string, task.RestoreHistory) (task.Execution, error) {
	a.cancel()
	return task.Execution{}, codeFailureFixture()
}
func TestCancelledCodeDoesNotSealTypedFailureAfterDeadline(t *testing.T) {
	_, exe, base := executionEnvironment(t)
	req, project := codeBundleRequest(t)
	req.AdapterID, req.AdapterVersion, req.RuntimeVersion = base.AdapterID, base.AdapterVersion, base.RuntimeVersion
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var output bytes.Buffer
	err := ExecuteWithConfiguration(ctx, cancellingCodeFixture{cancel: cancel}, exe, filepath.Join(t.TempDir(), "cancelled"), bytes.NewReader(bundleWrite(t, req, map[string][]byte{"workspace.tar": project})), &output, DefaultLimits(), nil, &task.CodeConfig{CheckArgv: []string{"/synthetic/check"}, MaxOutputBytes: 1024})
	if !errors.Is(err, context.Canceled) || output.Len() != 0 {
		t.Fatal("cancellation became a complete business failure", err)
	}
}

func TestBothFailureReadersRejectHashCorrectExtraDiagnosticMember(t *testing.T) {
	request, _ := codeBundleRequest(t)
	valid, err := diagnosticBytes(codeFailureFixture(), task.MaxCodeCheckOutput)
	if err != nil {
		t.Fatal(err)
	}
	var extended bytes.Buffer
	writer := tar.NewWriter(&extended)
	reader := tar.NewReader(bytes.NewReader(valid))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err = io.Copy(writer, reader); err != nil {
			t.Fatal(err)
		}
	}
	if err = writer.WriteHeader(&tar.Header{Name: "unassigned.log", Mode: 0600, Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	meta := bundleTestMeta(extended.Bytes(), CodeDiagnosticsFormat, CodeDiagnosticsMediaType)
	result := Result{Version: Protocol, AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, RuntimeVersion: request.RuntimeVersion, Error: task.CodeCheckFailed, Diagnostics: &meta}
	var envelope bytes.Buffer
	if err = WriteResult(t.Context(), &envelope, result, bundleOpen(map[string][]byte{DiagnosticsFilename: extended.Bytes()}), DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if _, err = InspectResult(t.Context(), bytes.NewReader(envelope.Bytes()), request, DefaultLimits()); err == nil {
		t.Fatal("metadata-only inspector accepted unassigned inner member")
	}
	destination := filepath.Join(t.TempDir(), "result")
	if _, err = ReadResult(t.Context(), bytes.NewReader(envelope.Bytes()), destination, request, DefaultLimits()); err == nil {
		t.Fatal("capture reader accepted unassigned inner member")
	}
	if _, err = os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed diagnostic validation published a directory", err)
	}
}
