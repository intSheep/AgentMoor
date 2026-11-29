package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"time"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/task"
)

type sandboxFailureEvidence struct {
	transport sandboxSuccessEvidence
	blob      nativeguest.BlobMeta
}

func diagnosticKey(turn string) asset.Key {
	return task.TurnKey(turn, asset.Key{Kind: "artifact", ID: "diagnostics/diagnostics.tar"})
}

func (c *Catalog) diagnosticRevision(ctx context.Context, q querier, a taskAddress, ref task.Ref, blob nativeguest.BlobMeta) error {
	if ref.Key != diagnosticKey(a.turn) || ref.Version < 1 || !sandboxDigest(ref.SHA256) || ref.ContentPath != ref.Key.ContentPath(ref.Version) || ref.SHA256 != blob.SHA256 {
		return errBadRequest
	}
	var raw string
	err := q.QueryRowContext(ctx, "SELECT metadata FROM revisions WHERE scope=$1 AND kind=$2 AND asset_id=$3 AND version=$4", a.Prefix(), ref.Kind, ref.ID, ref.Version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotReady
	}
	if err != nil {
		return err
	}
	var metadata asset.Metadata
	if err = json.Unmarshal([]byte(raw), &metadata); err != nil {
		return err
	}
	if metadata.Key != ref.Key || metadata.SHA256 != blob.SHA256 || metadata.Size != blob.Size || metadata.Format != nativeguest.CodeDiagnosticsFormat || metadata.MediaType != nativeguest.CodeDiagnosticsMediaType || metadata.SessionID != "" || metadata.Origin != "sandbox-diagnostics" {
		return ErrConflict
	}
	return nil
}

// Read sealed input/output before acquiring the serialized catalog writer.
// Nothing is restored or executed on the platform. Diagnostic content remains
// untrusted; this proves its allocation and immutable bytes, not program quality.
func (c *Catalog) prepareSandboxFailure(ctx context.Context, a taskAddress, finish task.Finish) (*sandboxFailureEvidence, error) {
	if finish.Diagnostics == (task.Ref{}) {
		return nil, nil
	}
	slot, err := c.readStoredTask(ctx, a)
	if err != nil {
		return nil, err
	}
	if slot.State == task.Failed {
		if slot.attempt == finish.Attempt && slot.Error == finish.Error && slot.Diagnostics == finish.Diagnostics {
			return nil, nil
		}
		return nil, ErrConflict
	}
	if slot.Spec.Mode != task.CodeTurn || slot.ExecutionPolicy != task.ExecutionUntrustedIsolated || slot.State != task.Running || slot.attempt != finish.Attempt || !task.ValidCodeFailure(finish.Error) || !time.Now().Before(slot.Deadline) {
		return nil, ErrConflict
	}
	p, err := currentSandboxFinishProfile(ctx, a.Scope)
	if err != nil || !p.CodeEnabled {
		return nil, ErrConflict
	}
	ctx, cancel := context.WithDeadline(ctx, slot.Deadline)
	defer cancel()
	run, err := c.loadSandbox(ctx, SandboxAddress{Scope: a.Scope, TurnID: a.turn, Attempt: slot.attempt})
	if err != nil {
		return nil, err
	}
	if err = checkSandboxSuccessRun(a, slot, run, p); err != nil {
		return nil, err
	}
	expected, _, err := c.sandboxRequest(ctx, a.Scope, slot.Record, p)
	if err != nil {
		return nil, err
	}
	_, input, err := c.readSandboxBlob(ctx, run, SandboxInput, run.Input)
	if err != nil {
		return nil, err
	}
	actual, err := nativeguest.InspectRequest(ctx, input, nativeguest.Limits{MaxInputBytes: run.Input.Size})
	if err == nil {
		_, err = io.Copy(io.Discard, input)
	}
	err = errors.Join(err, input.Close())
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(actual, expected) {
		return nil, ErrConflict
	}
	_, output, err := c.readSandboxBlob(ctx, run, SandboxOutput, run.Output)
	if err != nil {
		return nil, err
	}
	result, err := nativeguest.InspectResult(ctx, output, expected, nativeguest.Limits{MaxOutputBytes: run.Output.Size})
	if err == nil {
		_, err = io.Copy(io.Discard, output)
	}
	err = errors.Join(err, output.Close())
	if err != nil {
		return nil, err
	}
	if result.Error != finish.Error || result.Diagnostics == nil {
		return nil, ErrConflict
	}
	if err = c.diagnosticRevision(ctx, c.db, a, finish.Diagnostics, *result.Diagnostics); err != nil {
		return nil, err
	}
	return &sandboxFailureEvidence{transport: sandboxSuccessEvidence{run: run, profile: p}, blob: *result.Diagnostics}, nil
}

func (c *Catalog) recheckSandboxFailure(ctx context.Context, a taskAddress, slot taskSlot, ref task.Ref, evidence *sandboxFailureEvidence) (*SandboxRun, error) {
	if evidence == nil || slot.Spec.Mode != task.CodeTurn {
		return nil, ErrConflict
	}
	run, err := c.recheckSandboxSuccess(ctx, a, slot, &evidence.transport)
	if err != nil {
		return nil, err
	}
	if err = c.diagnosticRevision(ctx, c.writer, a, ref, evidence.blob); err != nil {
		return nil, err
	}
	return run, nil
}

func appendCodeDiagnosticsAccepted(ctx context.Context, tx *sql.Tx, a taskAddress, slot taskSlot, run SandboxRun) error {
	if slot.Diagnostics == (task.Ref{}) || slot.Diagnostics.Key != diagnosticKey(a.turn) || !task.ValidCodeFailure(slot.Error) {
		return ErrAudit
	}
	event := AuditEvent{Scope: a.Scope, Actor: auditActor(ctx, "internal"), Action: "sandbox.failure_accepted", TaskID: a.Runtime, TurnID: a.turn, AttemptSHA256: auditHash("attempt", slot.attempt), RunID: run.ID, PodUID: run.PodUID, Digest: run.Output.SHA256, PreviousState: task.Running, State: task.Failed}
	if err := appendAudit(ctx, tx, event); err != nil {
		return err
	}
	return appendAudit(ctx, tx, AuditEvent{Scope: a.Scope, Actor: auditActor(ctx, "internal"), Action: "diagnostics.linked", TaskID: a.Runtime, TurnID: a.turn, AttemptSHA256: auditHash("attempt", slot.attempt), AssetKind: "artifact", AssetIDSHA256: auditHash("asset-id/artifact", slot.Diagnostics.ID), Version: slot.Diagnostics.Version, Digest: slot.Diagnostics.SHA256, State: task.Failed})
}
