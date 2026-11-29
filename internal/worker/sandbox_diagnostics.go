package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/task"
)

// Only publishSandboxResult constructs this after the entire assigned sealed
// outcome and its closed diagnostic slots have passed ReadResult validation.
type isolatedCodeFailure struct {
	Code        string
	Diagnostics task.Ref
}

func (f *isolatedCodeFailure) Error() string { return f.Code }

func (e *Engine) publishSandboxDiagnostics(ctx context.Context, record task.Record, result nativeguest.Result, capture string) (task.Ref, error) {
	if record.Spec.Mode != task.CodeTurn || result.Diagnostics == nil || !task.ValidCodeFailure(result.Error) {
		return task.Ref{}, fmt.Errorf("unexpected isolated failure outcome")
	}
	c := e.Config
	c.RuntimeCLI, c.ControlDir, c.RuntimeVersion, c.Sessions = "", "", "", ""
	c.NativeSessions, c.Artifacts, c.ArtifactSession = false, "", ""
	// Keep the original stable publication identity. This fresh empty directory
	// only satisfies the shared journal's root contract; no customer workspace
	// is restored, scanned, executed or published on the failure path.
	if err := os.Mkdir(c.Workspace, 0700); err != nil {
		return task.Ref{}, fmt.Errorf("diagnostics require a fresh publication root: %w", err)
	}
	defer os.RemoveAll(c.Workspace)
	c.StateDir = filepath.Join(c.StateDir, "diagnostics")
	publisher := Engine{Config: c, Adapter: e.Adapter, Client: e.Client}
	var ref task.Ref
	// A task receipt enables the existing frozen-operation retry semantics.
	// Diagnostics remain separate from the successful Finish.Artifacts list.
	var publicationReceipt []task.Ref
	err := publisher.syncWithCapture(ctx, record.TurnID, &publicationReceipt, func(s *scan, _ *os.Root) error {
		s.runtimeVersion = e.Adapter.Descriptor().TestedRuntime
		root, err := os.OpenRoot(capture)
		if err != nil {
			return err
		}
		defer root.Close()
		blob, err := sandboxFrozenBlob(ctx, root, "diagnostics.tar", *result.Diagnostics, c.StateDir)
		if err != nil {
			return err
		}
		defer func() {
			if s.journal.Pending == nil || s.journal.Pending.Blob != filepath.Base(blob.Path) {
				blob.Remove()
			}
		}()
		key := asset.Key{Kind: "artifact", ID: "diagnostics/diagnostics.tar"}
		if err = s.publish(ctx, asset.Metadata{Key: key, Format: result.Diagnostics.Format, MediaType: result.Diagnostics.MediaType,
			Name: "diagnostics.tar", Origin: "sandbox-diagnostics"}, blob); err != nil {
			return err
		}
		key = task.TurnKey(record.TurnID, key)
		version := s.journal.Cursors[asset.Fingerprint(key)].Version
		if version < 1 {
			return fmt.Errorf("diagnostic publication has no committed version")
		}
		ref = task.Ref{Key: key, Version: version, SHA256: blob.SHA256, ContentPath: key.ContentPath(version)}
		return nil
	})
	return ref, err
}
