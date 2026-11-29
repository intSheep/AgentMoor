package kimi_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/adapters/kimi"
	"github.com/intSheep/AgentMoor/sdk/contracttest"
)

// This synthetic filesystem suite proves shared asset preservation and retry
// semantics. It is neither native vendor execution nor sandbox admission proof.
func TestKimiFilesystemAssetContract(t *testing.T) {
	contracttest.Run(t, contracttest.Case{Name: "kimi-native-session-tree", Prepare: func(t *testing.T, paths contracttest.Paths) contracttest.Fixture {
		if err := os.Mkdir(filepath.Join(paths.Workspace, ".kimi-code"), 0700); err != nil {
			t.Fatal(err)
		}
		const id = "session_554238cc-c792-4c79-a97e-f7e8bce45a00"
		const original = "original-workspace-bucket/" + id
		state, err := json.Marshal(map[string]any{"version": 2, "id": id, "cwd": paths.Workspace, "custom": map[string]any{"opaque": "original native metadata"}})
		if err != nil {
			t.Fatal(err)
		}
		files := map[string][]byte{
			original + "/state.json":                     state,
			original + "/agents/main/wire.jsonl":         []byte("{ \"type\":\"metadata\",\"protocol_version\":\"1.5\",\"opaque\":true }\n{\"type\":\"synthetic.original\",\"text\":\"keep original bytes\"}\n"),
			original + "/agents/delegate/attachment.bin": []byte("original\x00native attachment\n"),
		}
		for name, raw := range files {
			absolute := filepath.Join(paths.Sessions, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(absolute, raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		return contracttest.Fixture{Adapter: kimi.New(), Mechanism: contracttest.Filesystem,
			SessionID: id, SessionFormat: "kimi-code-session-tree.v2", SkillManifest: ".kimi-code/skills/greeting/SKILL.md", SessionFiles: files}
	}})
}
