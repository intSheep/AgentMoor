package kimi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeKimiFile(t *testing.T, name string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func replaceKimiFile(t *testing.T, name, old, next string) {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	writeKimiFile(t, name, []byte(stringsReplace(t, string(raw), old, next)))
}

func stringsReplace(t *testing.T, raw, old, next string) string {
	t.Helper()
	index := strings.Index(raw, old)
	if index < 0 {
		t.Fatal("test fixture replacement not found", old)
	}
	return raw[:index] + next + raw[index+len(old):]
}

func TestSessionAssetsKeepOriginalBucketAndEntireTree(t *testing.T) {
	dir := t.TempDir()
	const bucket = "original-bucket-without-recomputed-hash"
	session := filepath.Join(dir, bucket, testSessionID)
	writeTextSession(t, session)
	// Asset discovery preserves arbitrary original session content. Only the
	// separate execution gate decides whether that history may be resumed.
	const opaque = "original\x00custom native bytes\n"
	writeKimiFile(t, filepath.Join(session, "agents/other/attachment.bin"), []byte(opaque))
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	got, err := sessions(t.Context(), root)
	want := bucket + "/" + testSessionID
	if err != nil || len(got) != 1 || got[0].ID != testSessionID || got[0].Format != sessionFormat || got[0].Raw || len(got[0].Entries) != 1 || got[0].Entries[0].Source != want || got[0].Entries[0].Name != want {
		t.Fatalf("session discovery = %+v, error = %v", got, err)
	}
	after, err := os.ReadFile(filepath.Join(session, "agents/other/attachment.bin"))
	if err != nil || string(after) != opaque {
		t.Fatal("session discovery changed original native bytes", err)
	}
	if _, err := inspectTextSession(t.Context(), session, testSessionID, "/synthetic/workspace"); err == nil {
		t.Fatal("asset preservation incorrectly authorized extra-agent execution")
	}
}

func TestSessionDiscoveryRejectsInvalidIdentityAndAmbiguity(t *testing.T) {
	for label, change := range map[string]func(*testing.T, string){
		"version": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `"version":2`, `"version":1`)
		},
		"relative-cwd": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `"cwd":"/synthetic/workspace"`, `"cwd":"relative"`)
		},
		"id-traversal": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), testSessionID, "../escape")
		},
		"directory-mismatch": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), testSessionID, "session_11111111-1111-4111-8111-111111111111")
		},
		"duplicate-id-field": func(t *testing.T, dir string) {
			replaceKimiFile(t, filepath.Join(dir, "state.json"), `"version":2`, `"version":2,"id":"`+testSessionID+`"`)
		},
		"state-symlink": func(t *testing.T, dir string) {
			name := filepath.Join(dir, "state.json")
			if err := os.Remove(name); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(t.TempDir(), "state.json"), name); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			history := t.TempDir()
			dir := filepath.Join(history, "bucket", testSessionID)
			writeTextSession(t, dir)
			change(t, dir)
			root, err := os.OpenRoot(history)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if _, err := sessions(t.Context(), root); err == nil {
				t.Fatal("accepted invalid native session metadata")
			}
		})
	}
	t.Run("duplicate-id-under-different-buckets", func(t *testing.T) {
		history := t.TempDir()
		writeTextSession(t, filepath.Join(history, "one", testSessionID))
		writeTextSession(t, filepath.Join(history, "two", testSessionID))
		root, err := os.OpenRoot(history)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if _, err := sessions(t.Context(), root); err == nil {
			t.Fatal("accepted ambiguous native identity")
		}
	})
}

func TestAssignedSessionRequiresOriginalWorkspaceAndOnlyAssignedID(t *testing.T) {
	history := t.TempDir()
	want := filepath.Join(history, "native-bucket", testSessionID)
	writeTextSession(t, want)
	got, err := assignedSession(t.Context(), history, testSessionID, "/synthetic/workspace")
	if err != nil || got != want {
		t.Fatal("assigned original directory not found", got, err)
	}
	for _, tc := range []struct{ id, cwd string }{{testSessionID, "/other/workspace"}, {"session_11111111-1111-4111-8111-111111111111", "/synthetic/workspace"}} {
		if _, err := assignedSession(t.Context(), history, tc.id, tc.cwd); err == nil {
			t.Fatal("accepted unrelated continuation allocation")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := assignedSession(ctx, history, testSessionID, "/synthetic/workspace"); !errors.Is(err, context.Canceled) {
		t.Fatal("session discovery ignored cancellation", err)
	}
	writeTextSession(t, filepath.Join(history, "native-bucket", "session_11111111-1111-4111-8111-111111111111"))
	replaceKimiFile(t, filepath.Join(history, "native-bucket", "session_11111111-1111-4111-8111-111111111111", "state.json"), testSessionID, "session_11111111-1111-4111-8111-111111111111")
	if _, err := assignedSession(t.Context(), history, testSessionID, "/synthetic/workspace"); err == nil {
		t.Fatal("accepted an extra native session in allocation")
	}
}
