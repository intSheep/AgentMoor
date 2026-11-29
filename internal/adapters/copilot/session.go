package copilot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/intSheep/AgentMoor/internal/adapter"
	"github.com/intSheep/AgentMoor/internal/adapters/sessionfile"
	"github.com/intSheep/AgentMoor/internal/snapshot"
)

const maxJournal = 8 << 20

func onlyKeys(o map[string]json.RawMessage, keys ...string) error {
	for k := range o {
		known := false
		for _, name := range keys {
			known = known || k == name
		}
		if !known {
			return fmt.Errorf("unsupported Copilot field %s", k)
		}
	}
	return nil
}
func equalField(o map[string]json.RawMessage, k, want string) error {
	v, err := stringField(o, k)
	if err != nil || v != want {
		return fmt.Errorf("Copilot %s changed", k)
	}
	return nil
}
func array(raw []byte) ([]json.RawMessage, error) {
	var out []json.RawMessage
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &out) != nil {
		return nil, fmt.Errorf("expected explicit Copilot array")
	}
	return out, nil
}
func stringsEqual(raw []byte, want ...string) error {
	values, err := array(raw)
	if err != nil || len(values) != len(want) {
		return fmt.Errorf("Copilot collection changed")
	}
	for i, v := range values {
		var s string
		if json.Unmarshal(v, &s) != nil || s != want[i] {
			return fmt.Errorf("Copilot collection changed")
		}
	}
	return nil
}

func sessionIdentity(raw []byte) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 4096), 1<<20)
	if !scanner.Scan() {
		return "", fmt.Errorf("empty Copilot session")
	}
	o, err := object(scanner.Bytes())
	if err != nil || equalField(o, "type", "session.start") != nil {
		return "", fmt.Errorf("Copilot session omitted original identity")
	}
	d, err := object(o["data"])
	if err != nil {
		return "", err
	}
	id, err := stringField(d, "sessionId")
	if err != nil || !sessionfile.UUID(id) {
		return "", fmt.Errorf("invalid Copilot session ID")
	}
	return id, nil
}
func sessions(ctx context.Context, root *os.Root) ([]adapter.NativeSession, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var found []adapter.NativeSession
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !entry.IsDir() || !sessionfile.UUID(entry.Name()) {
			continue
		}
		raw, err := readFile(root, filepath.Join(entry.Name(), "events.jsonl"), maxJournal)
		if err != nil {
			return nil, err
		}
		id, err := sessionIdentity(raw)
		if err != nil || id != entry.Name() {
			return nil, fmt.Errorf("Copilot directory identity mismatch")
		}
		found = append(found, adapter.NativeSession{ID: id, Format: "copilot-session-tree.v1", Entries: []snapshot.Entry{{Source: entry.Name(), Name: entry.Name()}}})
	}
	return found, nil
}
func assignedSession(ctx context.Context, history, id string) (string, error) {
	root, err := os.OpenRoot(history)
	if err != nil {
		return "", err
	}
	defer root.Close()
	found, err := sessions(ctx, root)
	if err != nil || len(found) != 1 || found[0].ID != id {
		return "", fmt.Errorf("Copilot requires its one original assigned session")
	}
	return filepath.Join(history, id), nil
}
func onlyAssignedHistory(history, id string) error {
	entries, err := os.ReadDir(history)
	if err != nil {
		return err
	}
	if len(entries) != 1 || entries[0].Name() != id || !entries[0].IsDir() {
		return fmt.Errorf("Copilot restore contains unassigned sessions or global state")
	}
	return nil
}
func readSession(ctx context.Context, directory, id string) ([]byte, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	count := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > 16 {
			return fmt.Errorf("too many Copilot native files")
		}
		if entry.IsDir() {
			if name == "." || name == "checkpoints" || name == "rewind-file-snapshots" || name == "files" || name == "research" {
				return nil
			}
		} else if entry.Type().IsRegular() {
			switch name {
			case "events.jsonl", "workspace.yaml", ".workspace-fork.lock", "checkpoints/index.md", "rewind-file-snapshots/tracking.json":
				return nil
			}
		}
		return fmt.Errorf("unsupported Copilot session resource %q (%s)", name, entry.Type())
	})
	if err != nil {
		return nil, err
	}
	for name, limit := range map[string]int64{"workspace.yaml": 64 << 10, ".workspace-fork.lock": 64 << 10, "checkpoints/index.md": 4096, "rewind-file-snapshots/tracking.json": 4096} {
		raw, err := readFile(root, name, limit)
		if err != nil {
			return nil, err
		}
		switch name {
		case ".workspace-fork.lock":
			if len(raw) != 0 {
				return nil, fmt.Errorf("unsupported Copilot fork lock")
			}
		case "rewind-file-snapshots/tracking.json":
			o, err := object(raw)
			if err != nil || onlyKeys(o, "schema", "tracking") != nil || string(o["schema"]) != "1" || string(o["tracking"]) != "true" {
				return nil, fmt.Errorf("unsupported Copilot rewind state")
			}
		case "checkpoints/index.md":
			if string(raw) != "# Checkpoint History\n\nCheckpoints are listed in chronological order. Checkpoint 1 is the oldest, higher numbers are more recent.\n\n| # | Title | File |\n|---|-------|------|\n" {
				return nil, fmt.Errorf("Copilot checkpoint restore is not supported")
			}
		case "workspace.yaml":
			if err := workspaceMetadata(raw, id); err != nil {
				return nil, err
			}
		}
	}
	raw, err := readFile(root, "events.jsonl", maxJournal)
	if err != nil {
		return nil, err
	}
	original, err := sessionIdentity(raw)
	if err != nil || original != id {
		return nil, fmt.Errorf("Copilot original session identity changed")
	}
	return raw, nil
}
func validPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, '\x00')
}
