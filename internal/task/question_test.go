package task

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/asset"
)

func TestQuestionParentConditionPreservesLegacyWire(t *testing.T) {
	legacy := Question{SessionID: "native-session", Message: "Continue."}
	raw, err := json.Marshal(legacy)
	if err != nil || string(raw) != `{"session_id":"native-session","message":"Continue."}` {
		t.Fatalf("legacy question bytes changed: %s, %v", raw, err)
	}
	ref := func(kind, id string) Ref {
		key := asset.Key{Kind: kind, ID: id}
		return Ref{Key: key, Version: 2, SHA256: strings.Repeat("a", 64), ContentPath: key.ContentPath(2)}
	}
	cp := Checkpoint{SessionID: legacy.SessionID, Session: ref("session", "turns/previous/native-session"), Workspace: ref("workspace", "turns/previous/root"),
		Skills: []SkillPin{{Name: "report-rules", Source: ref("skill", "catalog/report")}}}
	if !cp.Valid() {
		t.Fatal("complete immutable checkpoint rejected")
	}
	conditional := legacy
	conditional.ExpectedParent = &cp
	raw, err = json.Marshal(conditional)
	if err != nil {
		t.Fatal(err)
	}
	var restored Question
	if err = json.Unmarshal(raw, &restored); err != nil || !reflect.DeepEqual(restored, conditional) {
		t.Fatal("complete conditional question did not round-trip", restored, err)
	}
	// A supplied condition must be complete; old stored checkpoints are not
	// retroactively subject to this validation when the field is omitted.
	missing := cp
	missing.Session.ContentPath = ""
	if missing.Valid() {
		t.Fatal("unversioned session identity accepted")
	}
}
