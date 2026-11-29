package worker

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/task"
)

type diagnosticPublicationFixture struct {
	h       *isolatedExecutionHarness
	engine  Engine
	record  task.Record
	result  nativeguest.Result
	capture string
	raw     []byte
}

// These tests exercise the data-only publisher with synthetic captured bytes,
// not a native runtime or isolation provider.
func newDiagnosticPublicationFixture(t *testing.T) diagnosticPublicationFixture {
	t.Helper()
	h := newIsolatedExecutionHarness(t)
	engine := h.engine()
	engine.Adapter = &codePublicationAdapter{h.adapter}
	capture := t.TempDir()
	raw := codeDiagnosticFixture(t)
	if err := os.WriteFile(filepath.Join(capture, nativeguest.DiagnosticsFilename), raw, 0600); err != nil {
		t.Fatal(err)
	}
	meta := nativeguest.BlobMeta{Format: nativeguest.CodeDiagnosticsFormat, MediaType: nativeguest.CodeDiagnosticsMediaType,
		SHA256: sandboxPublicationDigest(raw), Size: int64(len(raw))}
	return diagnosticPublicationFixture{h: h, engine: engine, capture: capture, raw: raw,
		record: task.Record{TurnID: uuid.NewString(), Spec: task.Spec{Mode: task.CodeTurn}},
		result: nativeguest.Result{Error: task.CodeCheckFailed, Diagnostics: &meta}}
}

func TestCodeDiagnosticsPublicationRetriesCommittedOperationAfterLostACK(t *testing.T) {
	f := newDiagnosticPublicationFixture(t)
	original := f.h.api
	var dropped atomic.Bool
	var commits, uploads atomic.Int32
	var mu sync.Mutex
	var changes [][]byte
	var operation string
	f.h.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/changes" {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			mu.Lock()
			changes = append(changes, append([]byte(nil), raw...))
			mu.Unlock()
		}
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/content") {
			uploads.Add(1)
			raw, err := io.ReadAll(r.Body)
			if err != nil || !bytes.Equal(raw, f.raw) {
				t.Error("upload replaced frozen diagnostic bytes", err)
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
			mu.Lock()
			operation = strings.TrimSuffix(r.URL.Path, "/content")
			mu.Unlock()
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/commit") {
			commits.Add(1)
			if dropped.CompareAndSwap(false, true) {
				ack := httptest.NewRecorder()
				original.ServeHTTP(ack, r)
				if ack.Code != http.StatusOK {
					t.Error("real commit failed before synthetic lost ACK", ack.Code)
				}
				http.Error(w, "synthetic lost successful commit ACK", http.StatusServiceUnavailable)
				return
			}
		}
		original.ServeHTTP(w, r)
	})
	ref, err := f.engine.publishSandboxDiagnostics(t.Context(), f.record, f.result, f.capture)
	if !dropped.Load() || err != nil {
		t.Fatal("diagnostic publication did not recover its lost successful commit ACK", err)
	}
	if ref.Key != task.TurnKey(f.record.TurnID, asset.Key{Kind: "artifact", ID: "diagnostics/diagnostics.tar"}) || ref.Version != 1 || ref.SHA256 != f.result.Diagnostics.SHA256 {
		t.Fatal("retry changed frozen diagnostic identity", ref)
	}
	// The second begin returns the already committed version, so it needs no
	// duplicate upload or commit. Both begin requests must identify one change.
	if commits.Load() != 1 || uploads.Load() != 1 {
		t.Fatal("committed retry duplicated upload or commit", uploads.Load(), commits.Load())
	}
	mu.Lock()
	observedChanges, observedOperation := changes, operation
	mu.Unlock()
	if len(observedChanges) != 2 || !bytes.Equal(observedChanges[0], observedChanges[1]) {
		t.Fatal("retry changed frozen Change bytes", len(observedChanges))
	}
	var change asset.Change
	if err := json.Unmarshal(observedChanges[0], &change); err != nil || observedOperation != "/v1/changes/"+asset.Fingerprint(change) {
		t.Fatal("retry changed operation identity", observedOperation, err)
	}
	metadata, reader, err := f.h.worker.Content(t.Context(), ref.Key, ref.Version)
	if err != nil {
		t.Fatal(err)
	}
	raw, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || !bytes.Equal(raw, f.raw) || metadata.SHA256 != f.result.Diagnostics.SHA256 {
		t.Fatal("retry changed committed bytes or hash", readErr, closeErr)
	}
	if f.h.adapter.nativeCalls.Load() != 0 {
		t.Fatal("data-only diagnostic publication invoked native execution")
	}
}

func TestCodeDiagnosticsPublicationPreservesPreexistingWorkspace(t *testing.T) {
	f := newDiagnosticPublicationFixture(t)
	if err := os.Mkdir(f.engine.Config.Workspace, 0700); err != nil {
		t.Fatal(err)
	}
	canary := filepath.Join(f.engine.Config.Workspace, "owned-canary")
	if err := os.WriteFile(canary, []byte("preexisting"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.engine.publishSandboxDiagnostics(t.Context(), f.record, f.result, f.capture); err == nil {
		t.Fatal("diagnostic publication reused an existing workspace")
	}
	if raw, err := os.ReadFile(canary); err != nil || string(raw) != "preexisting" {
		t.Fatal("rejection deleted or changed a preexisting workspace", err)
	}
}
