package qwencode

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

// Match the fixed native JS /[^a-zA-Z0-9]/g transform, including UTF-16
// surrogate pairs. The controller is assigned; this never grants a new path.
func projectSlug(path string) string {
	var out strings.Builder
	for _, r := range path {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			out.WriteRune(r)
		} else {
			out.WriteByte('-')
			if r > 0xffff {
				out.WriteByte('-')
			}
		}
	}
	return out.String()
}
func validPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, '\x00')
}
func onlyKeys(o map[string]json.RawMessage, keys ...string) error {
	for k := range o {
		known := false
		for _, name := range keys {
			known = known || k == name
		}
		if !known {
			return fmt.Errorf("unsupported Qwen field %s", k)
		}
	}
	return nil
}
func equalField(o map[string]json.RawMessage, k, want string) error {
	v, err := stringField(o, k)
	if err != nil || v != want {
		return fmt.Errorf("Qwen %s changed", k)
	}
	return nil
}
func array(raw []byte) ([]json.RawMessage, error) {
	var a []json.RawMessage
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '[' || json.Unmarshal(raw, &a) != nil {
		return nil, fmt.Errorf("expected explicit Qwen array")
	}
	return a, nil
}

func sessionIdentity(raw []byte) (string, string, error) {
	s := bufio.NewScanner(bytes.NewReader(raw))
	s.Buffer(make([]byte, 4096), 1<<20)
	if !s.Scan() {
		return "", "", fmt.Errorf("empty Qwen native session")
	}
	if err := uniqueJSON(s.Bytes()); err != nil {
		return "", "", err
	}
	o, err := object(s.Bytes())
	if err != nil {
		return "", "", err
	}
	id, err := stringField(o, "sessionId")
	cwd, cerr := stringField(o, "cwd")
	if err != nil || cerr != nil || !sessionfile.UUID(id) || !validPath(cwd) || equalField(o, "version", "0.29.0") != nil {
		return "", "", fmt.Errorf("unsupported Qwen original identity")
	}
	return id, cwd, nil
}

// Sessions roots are .qwen/projects. Preserve each original slug/chats/UUID
// filename and raw JSONL; native settings, indexes and runtime state are excluded.
func sessions(ctx context.Context, root *os.Root) ([]adapter.NativeSession, error) {
	var found []adapter.NativeSession
	err := fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if e.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("Qwen session discovery does not follow links")
		}
		if e.IsDir() {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(name), "/")
		if len(parts) != 3 || parts[1] != "chats" || !strings.HasSuffix(parts[2], ".jsonl") {
			return nil
		}
		id := strings.TrimSuffix(parts[2], ".jsonl")
		if !sessionfile.UUID(id) {
			return nil
		}
		raw, err := readFile(root, name, maxJournal)
		if err != nil {
			return err
		}
		original, cwd, err := sessionIdentity(raw)
		if err != nil || original != id || parts[0] != projectSlug(cwd) {
			return fmt.Errorf("Qwen native filename/project identity differs")
		}
		found = append(found, adapter.NativeSession{ID: id, Format: "qwen-session-jsonl.v1", Entries: []snapshot.Entry{{Source: name, Name: name}}})
		return nil
	})
	return found, err
}

func assignedSession(ctx context.Context, history, id, control string) (string, []byte, error) {
	return readAssignedSession(ctx, history, id, control, false)
}

func completedSession(ctx context.Context, history, id, control string) (string, []byte, error) {
	return readAssignedSession(ctx, history, id, control, true)
}

func readAssignedSession(ctx context.Context, history, id, control string, completed bool) (string, []byte, error) {
	expected := filepath.Join(projectSlug(control), "chats", id+".jsonl")
	root, err := os.OpenRoot(history)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	count := 0
	err = fs.WalkDir(root.FS(), ".", func(name string, e fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		limit := 4
		if completed {
			limit = 6
		}
		if count > limit {
			return fmt.Errorf("Qwen restored state contains extra resources")
		}
		if e.IsDir() && (name == "." || name == projectSlug(control) || name == filepath.Join(projectSlug(control), "chats")) {
			return nil
		}
		if name == expected && e.Type().IsRegular() {
			return nil
		}
		if completed && (name == strings.TrimSuffix(expected, ".jsonl")+".title.json" || name == strings.TrimSuffix(expected, ".jsonl")+".prompt-time.json") {
			_, err := readFile(root, name, 1<<20)
			return err
		}
		return fmt.Errorf("Qwen restore must contain only its original assigned session at the fixed controller")
	})
	if err != nil {
		return "", nil, err
	}
	raw, err := readFile(root, expected, maxJournal)
	if err != nil {
		return "", nil, err
	}
	original, cwd, err := sessionIdentity(raw)
	if err != nil || original != id || cwd != control {
		return "", nil, fmt.Errorf("Qwen requires its unchanged absolute logical controller")
	}
	return filepath.Join(history, expected), raw, nil
}
