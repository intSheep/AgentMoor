package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/nativeguest"
	"github.com/intSheep/AgentMoor/internal/task"
)

func (a *API) codeProfile(scope asset.Scope) error {
	if !a.CodeTaskAdapters[scope.Adapter] || a.SandboxProfiles == nil || a.SandboxControl == nil {
		return errUnsupported
	}
	p, ok := a.SandboxProfiles(scope)
	if !ok || !p.CodeEnabled || p.AdapterID != scope.Adapter || !sandboxDigest(p.Fingerprint) {
		return errUnsupported
	}
	return nil
}

// Only revision metadata is read here. The platform neither expands nor runs
// the customer project, and a newer head cannot replace this immutable ref.
func (c *Catalog) initialCodeWorkspace(ctx context.Context, scope asset.Scope, ref task.Ref) error {
	if !ref.ValidWorkspace() {
		return errBadRequest
	}
	var raw string
	err := c.db.QueryRowContext(ctx, "SELECT metadata FROM revisions WHERE scope=$1 AND kind=$2 AND asset_id=$3 AND version=$4", scope.Prefix(), ref.Kind, ref.ID, ref.Version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	var metadata asset.Metadata
	if err = json.Unmarshal([]byte(raw), &metadata); err != nil {
		return err
	}
	if metadata.Key != ref.Key || metadata.SHA256 != ref.SHA256 {
		return ErrConflict
	}
	if metadata.Format != "workspace-tar.v1" || metadata.MediaType != "application/x-tar" || metadata.Size < 1 || metadata.Size > nativeguest.MaxBundleBytes {
		return errBadRequest
	}
	return nil
}
