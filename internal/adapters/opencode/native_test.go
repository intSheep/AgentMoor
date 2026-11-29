package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeExportSelectsAssignedWorkspace(t *testing.T) {
	dir, work, other, exported := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	// This small executable stands in for the CLI and returns two real paths.
	// Exit on an attempt to export the session that belongs to the other one.
	path := filepath.Join(dir, "runtime")
	script := `#!/bin/sh
case "$1" in
  session) cat "$0.list" ;;
  export) [ "$2" = "ses_local" ] || exit 3
          [ -z "${AGENTMOOR_TOKEN:-}" ] || exit 4
          echo '{"info":{"id":"ses_local"},"messages":[]}' ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	rows, err := json.Marshal([]map[string]string{{"id": "ses_foreign", "directory": other}, {"id": "ses_local", "directory": work}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".list", rows, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTMOOR_TOKEN", "synthetic-test-token")
	if err := New().ExportNative(t.Context(), path, work, exported); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(exported)
	if err != nil || len(entries) != 1 || entries[0].Name() != "ses_local.json" {
		t.Fatalf("exports = %v, error = %v", entries, err)
	}
}

func importFixture(t *testing.T) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(fixture(t, "file-0-export.json"), &object); err != nil {
		t.Fatal(err)
	}
	return object
}

func fakeImporter(t *testing.T, work string, output map[string]any) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "native")
	canonicalWork, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	output["info"].(map[string]any)["directory"] = canonicalWork
	output["info"].(map[string]any)["projectID"] = "synthetic-rebound-project"
	raw, err := json.Marshal(output)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe+".export", raw, 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
[ "$3" = --pure ] || exit 2
case "$1" in
 import) mkdir -p "$XDG_DATA_HOME"
         printf '%s' "$HOME" > "$0.import-called" ;;
 export) [ "$(cat "$0.import-called")" = "$HOME" ] || exit 3
         cat "$0.export" ;;
 *) exit 4 ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestImportRejectsDuplicateAndForeignOriginalRowsBeforeNativeExecution(t *testing.T) {
	for _, name := range []string{"duplicate message", "duplicate part", "duplicate call", "foreign message session", "foreign part session", "wrong part owner", "foreign parent", "tool under user"} {
		t.Run(name, func(t *testing.T) {
			input := importFixture(t)
			messages := input["messages"].([]any)
			info := func(index int) map[string]any { return messages[index].(map[string]any)["info"].(map[string]any) }
			parts := func(index int) []any { return messages[index].(map[string]any)["parts"].([]any) }
			switch name {
			case "duplicate message":
				copyBytes, _ := json.Marshal(messages[0])
				var duplicate map[string]any
				json.Unmarshal(copyBytes, &duplicate)
				duplicate["parts"].([]any)[0].(map[string]any)["text"] = "conflicting content must not silently disappear"
				input["messages"] = append(messages, duplicate)
			case "duplicate part":
				parts(1)[1].(map[string]any)["id"] = parts(0)[0].(map[string]any)["id"]
			case "duplicate call":
				copyBytes, _ := json.Marshal(messages[1])
				var duplicate map[string]any
				json.Unmarshal(copyBytes, &duplicate)
				mid := "msg_duplicate_call"
				duplicate["info"].(map[string]any)["id"] = mid
				for _, part := range duplicate["parts"].([]any) {
					p := part.(map[string]any)
					p["id"] = p["id"].(string) + "Unique"
					p["messageID"] = mid
				}
				input["messages"] = append(messages, duplicate)
			case "foreign message session":
				info(1)["sessionID"] = "ses_foreign"
			case "foreign part session":
				parts(1)[1].(map[string]any)["sessionID"] = "ses_foreign"
			case "wrong part owner":
				parts(1)[1].(map[string]any)["messageID"] = info(0)["id"]
			case "foreign parent":
				info(1)["parentID"] = "msg_foreign"
			case "tool under user":
				info(1)["role"] = "user"
			}
			dir := t.TempDir()
			source := filepath.Join(dir, "source.json")
			raw, _ := json.Marshal(input)
			os.WriteFile(source, raw, 0600)
			exe := fakeImporter(t, dir, importFixture(t))
			if err := New().ImportNative(t.Context(), exe, dir, source, filepath.Join(dir, "fresh")); err == nil {
				t.Fatal("accepted duplicate or foreign original rows")
			}
			if _, err := os.Stat(exe + ".import-called"); !os.IsNotExist(err) {
				t.Fatal("invalid original history reached native importer")
			}
		})
	}
}

func TestImportImmediatelyRejectsNativeHistoryLossAndMutation(t *testing.T) {
	for _, name := range []string{"preserved", "dropped message", "dropped part", "changed text", "changed tool argument"} {
		t.Run(name, func(t *testing.T) {
			original := importFixture(t)
			output := importFixture(t)
			messages := output["messages"].([]any)
			switch name {
			case "dropped message":
				output["messages"] = append(messages[:1], messages[2:]...)
			case "dropped part":
				message := messages[1].(map[string]any)
				parts := message["parts"].([]any)
				message["parts"] = append(parts[:1], parts[2:]...)
			case "changed text":
				messages[0].(map[string]any)["parts"].([]any)[0].(map[string]any)["text"] = "modified original"
			case "changed tool argument":
				messages[1].(map[string]any)["parts"].([]any)[1].(map[string]any)["state"].(map[string]any)["input"].(map[string]any)["operation"] = "audit"
			}
			dir := t.TempDir()
			source := filepath.Join(dir, "source.json")
			raw, _ := json.Marshal(original)
			os.WriteFile(source, raw, 0600)
			exe := fakeImporter(t, dir, output)
			err := New().ImportNative(t.Context(), exe, dir, source, filepath.Join(dir, "fresh"))
			if (err == nil) != (name == "preserved") {
				t.Fatalf("%s: %v", name, err)
			}
			home, readErr := os.ReadFile(exe + ".import-called")
			if readErr != nil {
				t.Fatal(readErr)
			}
			if _, err := os.Stat(strings.TrimSpace(string(home))); !os.IsNotExist(err) {
				t.Fatal("private importer HOME remained after verification")
			}
			if after, err := os.ReadFile(source); err != nil || string(after) != string(raw) {
				t.Fatal("original asset bytes changed")
			}
		})
	}
}

func TestOversizedImportReportsNativeLimitBeforeExecution(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "oversized.json")
	f, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxNativeExportBytes + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	err = New().ImportNative(t.Context(), filepath.Join(dir, "must-not-run"), dir, source, filepath.Join(dir, "fresh"))
	if err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("missing actionable import limit: %v", err)
	}
	if stat, err := os.Stat(source); err != nil || stat.Size() != maxNativeExportBytes+1 {
		t.Fatal("oversized original asset was changed")
	}
}
