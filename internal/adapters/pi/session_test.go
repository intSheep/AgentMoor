package pi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func put(t *testing.T, root *os.Root, name, raw string) {
	t.Helper()
	if err := root.WriteFile(name, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
}

func headerJSON(t *testing.T, id, cwd string) string {
	t.Helper()
	raw, err := json.Marshal(sessionHeader{Type: "session", Version: 3, ID: id, CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func TestSessionsUseOriginalHeaderIdentityAndTree(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("--original-workspace--", 0700); err != nil {
		t.Fatal(err)
	}
	const name = "--original-workspace--/not-the-session-id.jsonl"
	const id = "native-custom_session.v3"
	raw := headerJSON(t, id, "/assigned/workspace") + "{ \"type\":\"message\",\"opaque\":true }\n"
	put(t, root, name, raw)
	got, err := sessions(t.Context(), root)
	if err != nil || len(got) != 1 || got[0].ID != id || got[0].Raw || got[0].Format != sessionFormat || got[0].Entries[0].Source != name || got[0].Entries[0].Name != name {
		t.Fatalf("sessions = %+v, error = %v", got, err)
	}
	after, err := root.ReadFile(name)
	if err != nil || string(after) != raw {
		t.Fatal("reading metadata changed the original transcript", err)
	}
}

func TestSessionsRejectUnknownMetadataDuplicateAndSymlink(t *testing.T) {
	for label, raw := range map[string]string{
		"message":   `{"type":"message","version":3,"id":"good","cwd":"/work"}`,
		"version":   `{"type":"session","version":2,"id":"good","cwd":"/work"}`,
		"escape-id": `{"type":"session","version":3,"id":"../other","cwd":"/work"}`,
		"cwd":       `{"type":"session","version":3,"id":"good","cwd":"relative"}`,
		"broken":    `{`,
	} {
		t.Run(label, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			put(t, root, "session.jsonl", raw)
			if _, err := sessions(t.Context(), root); err == nil {
				t.Fatal("accepted unsupported native metadata")
			}
		})
	}
	t.Run("duplicate", func(t *testing.T) {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		put(t, root, "one.jsonl", headerJSON(t, "same-id", "/work"))
		put(t, root, "two.jsonl", headerJSON(t, "same-id", "/work"))
		if _, err := sessions(t.Context(), root); err == nil {
			t.Fatal("accepted two transcripts with the same native ID")
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		put(t, root, "original.jsonl", headerJSON(t, "native-id", "/work"))
		if err := os.Symlink("original.jsonl", filepath.Join(dir, "linked.jsonl")); err != nil {
			t.Fatal(err)
		}
		if _, err := sessions(t.Context(), root); err == nil {
			t.Fatal("accepted a transcript symlink")
		}
	})
}

func TestAssignedTranscriptRequiresOriginalWorkspaceAndCancellation(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	put(t, root, "session.jsonl", headerJSON(t, "native-id", "/old/workspace"))
	if _, err := assignedTranscript(t.Context(), dir, "native-id", "/new/workspace"); err == nil {
		t.Fatal("accepted a session bound to another workspace")
	}
	if _, err := assignedTranscript(t.Context(), dir, "other-id", "/old/workspace"); err == nil {
		t.Fatal("accepted a different native session identity")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := sessions(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatal("session discovery ignored cancellation", err)
	}
}
