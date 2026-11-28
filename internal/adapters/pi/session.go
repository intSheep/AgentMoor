package pi

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/snapshot"
)

const sessionFormat = "pi-session-jsonl.v3"

type sessionHeader struct {
	Type    string `json:"type"`
	Version int    `json:"version"`
	ID      string `json:"id"`
	CWD     string `json:"cwd"`
}

// Pi permits custom IDs as well as UUIDs. Keep their original spelling while
// excluding separators and the special dot directory names.
func nativeID(id string) bool {
	if len(id) == 0 || len(id) > 256 {
		return false
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }
	if !alnum(id[0]) || !alnum(id[len(id)-1]) {
		return false
	}
	for i := range len(id) {
		if !alnum(id[i]) && id[i] != '.' && id[i] != '_' && id[i] != '-' {
			return false
		}
	}
	return true
}

func readHeader(root *os.Root, name string) (sessionHeader, error) {
	var h sessionHeader
	if err := sessionfile.Header(root, name, &h); err != nil {
		return h, err
	}
	if h.Type != "session" || h.Version != 3 || !nativeID(h.ID) || !filepath.IsAbs(h.CWD) {
		return h, fmt.Errorf("unknown Pi session format %q", name)
	}
	return h, nil
}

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
		if entry.IsDir() || path.Ext(name) != ".jsonl" {
			return nil
		}
		h, err := readHeader(root, name)
		if err != nil {
			return err
		}
		if seen[h.ID] {
			return fmt.Errorf("duplicate Pi session identity")
		}
		seen[h.ID] = true
		out = append(out, adapter.NativeSession{ID: h.ID, Format: sessionFormat,
			Entries: []snapshot.Entry{{Source: name, Name: name}}})
		return nil
	})
	return out, err
}

func assignedTranscript(ctx context.Context, directory, id, workspace string) (string, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer root.Close()
	items, err := sessions(ctx, root)
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if item.ID != id {
			continue
		}
		name := item.Entries[0].Source
		h, err := readHeader(root, name)
		if err != nil {
			return "", err
		}
		if h.CWD != workspace {
			return "", fmt.Errorf("Pi session belongs to a different workspace")
		}
		return filepath.Join(directory, filepath.FromSlash(name)), nil
	}
	return "", fmt.Errorf("missing native Pi transcript for assigned session")
}
