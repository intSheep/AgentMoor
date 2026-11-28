package kimi

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/snapshot"
)

const sessionFormat = "kimi-code-session-tree.v2"

type sessionIdentity struct {
	ID, CWD string
}

func nativeID(id string) bool {
	return strings.HasPrefix(id, "session_") && sessionfile.UUID(strings.TrimPrefix(id, "session_"))
}

func identity(root *os.Root, name string) (sessionIdentity, error) {
	var out sessionIdentity
	raw, err := readFile(root, name, 64<<10)
	if err != nil {
		return out, err
	}
	o, err := object(raw)
	if err != nil {
		return out, err
	}
	var version int
	if json.Unmarshal(o["version"], &version) != nil || version != 2 {
		return out, fmt.Errorf("unsupported Kimi session version")
	}
	out.ID, err = stringField(o, "id")
	if err != nil || !nativeID(out.ID) {
		return out, fmt.Errorf("invalid Kimi native session ID")
	}
	out.CWD, err = stringField(o, "cwd")
	if err != nil || !filepath.IsAbs(out.CWD) {
		return out, fmt.Errorf("invalid Kimi native workspace")
	}
	return out, nil
}

// Assets keep the entire original per-session tree. Whether a restored tree
// may execute as a text turn is checked separately before starting the CLI.
func sessions(ctx context.Context, root *os.Root) ([]adapter.NativeSession, error) {
	var out []adapter.NativeSession
	seen := make(map[string]bool)
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		parts := strings.Split(name, "/")
		if entry.IsDir() || len(parts) != 3 || parts[2] != "state.json" {
			return nil
		}
		h, err := identity(root, name)
		if err != nil {
			return err
		}
		if parts[1] != h.ID || seen[h.ID] {
			return fmt.Errorf("duplicate or mismatched Kimi native session identity")
		}
		seen[h.ID] = true
		directory := path.Dir(name)
		out = append(out, adapter.NativeSession{ID: h.ID, Format: sessionFormat,
			Entries: []snapshot.Entry{{Source: directory, Name: directory}}})
		return nil
	})
	return out, err
}

func assignedSession(ctx context.Context, history, id, cwd string) (string, error) {
	root, err := os.OpenRoot(history)
	if err != nil {
		return "", err
	}
	defer root.Close()
	items, err := sessions(ctx, root)
	if err != nil {
		return "", err
	}
	if len(items) != 1 || items[0].ID != id {
		return "", fmt.Errorf("Kimi text turn needs exactly its assigned native session")
	}
	dir := items[0].Entries[0].Source
	h, err := identity(root, path.Join(dir, "state.json"))
	if err != nil || h.CWD != cwd {
		return "", fmt.Errorf("Kimi session belongs to a different workspace")
	}
	return filepath.Join(history, filepath.FromSlash(dir)), nil
}
