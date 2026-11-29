package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/asset"
)

func (a Adapter) ExportNative(ctx context.Context, exe, workspace, dir string) error {
	var list bytes.Buffer
	vars := nativeSafetyEnvironment()
	if err := adapter.RunCLI(ctx, exe, workspace, vars, &list, 16<<20, "session", "list", "--format", "json", "--pure"); err != nil {
		return err
	}
	if len(bytes.TrimSpace(list.Bytes())) == 0 {
		return nil
	}
	var rows []struct{ ID, Directory string }
	if err := json.Unmarshal(list.Bytes(), &rows); err != nil {
		return err
	}
	cwd, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if !filepath.IsAbs(r.Directory) {
			return fmt.Errorf("native session has no absolute project directory")
		}
		resolved, err := filepath.EvalSymlinks(r.Directory)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if resolved != cwd {
			continue
		}
		if err := exportSession(ctx, exe, cwd, vars, dir, r.ID); err != nil {
			return err
		}
	}
	return nil
}

// Both capture paths use the native export format and bind it to one validated ID.
func exportSession(ctx context.Context, exe, workspace string, vars []string, dir, id string) error {
	if !sessionfile.OpenCodeID.MatchString(id) {
		return fmt.Errorf("unexpected native session ID")
	}
	path := filepath.Join(dir, id+".json")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	runErr := adapter.RunCLI(ctx, exe, workspace, vars, f, asset.MaxBytes, "export", id, "--pure")
	if err = errors.Join(runErr, f.Close()); err != nil {
		os.Remove(path)
	}
	return err
}

func (a Adapter) ImportNative(ctx context.Context, exe, workspace, file, freshState string) error {
	if !filepath.IsAbs(freshState) || !filepath.IsAbs(workspace) || !filepath.IsAbs(file) {
		return fmt.Errorf("OpenCode import requires private absolute paths")
	}
	// Startup also creates config/state/cache/bin. Importing into a fresh data
	// directory must never borrow the trusted Worker's HOME for those writes.
	home, err := os.MkdirTemp(filepath.Dir(freshState), ".opencode-import-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	vars, err := configurationEnvironment(nativeEnvironment(home, freshState), map[string]any{"permission": "deny"})
	if err != nil {
		return err
	}
	return adapter.RunCLI(ctx, exe, workspace, vars, io.Discard, 1<<20, "import", file, "--pure")
}
