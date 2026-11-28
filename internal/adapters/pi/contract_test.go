package pi_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/intSheep/AgentMoor/internal/adapters/pi"
	"github.com/intSheep/AgentMoor/internal/worker/contracttest"
)

// This synthetic filesystem case verifies the common asset contract, not a
// live vendor model or a third-party engineer's independent SDK integration.
func TestPiFilesystemAssetContract(t *testing.T) {
	contracttest.Run(t, contracttest.Case{Name: "pi-native-jsonl-files", Prepare: func(t *testing.T, paths contracttest.Paths) contracttest.Fixture {
		if err := os.Mkdir(filepath.Join(paths.Workspace, ".pi"), 0700); err != nil {
			t.Fatal(err)
		}
		const id = "554238cc-c792-4c79-a97e-f7e8bce45a00"
		header, err := json.Marshal(map[string]any{"type": "session", "version": 3, "id": id, "cwd": paths.Workspace, "opaque": "original native field"})
		if err != nil {
			t.Fatal(err)
		}
		const name = "different-filename.jsonl"
		raw := append(header, []byte("\n{ \"type\": \"message\", \"id\":\"native-entry\",\"parentId\":null,\"message\": {\"role\":\"user\",\"content\":\"original synthetic Pi history\"} }\n")...)
		if err := os.WriteFile(filepath.Join(paths.Sessions, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return contracttest.Fixture{Adapter: pi.New(), Mechanism: contracttest.Filesystem,
			SessionID: id, SessionFormat: "pi-session-jsonl.v3", SkillManifest: ".pi/skills/greeting/SKILL.md",
			SessionFiles: map[string][]byte{name: raw}}
	}})
}
