package task

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/asset"
)

func TestCodeFieldsPreserveExistingTaskWireAndComparableIdentity(t *testing.T) {
	spec := Spec{Instruction: "report", Input: "data", Output: "result.txt"}
	for _, test := range []struct {
		value any
		want  string
	}{
		{spec, `{"instruction":"report","input":"data","output":"result.txt"}`},
		{Finish{Attempt: "attempt", Error: "failed"}, `{"attempt":"attempt","error":"failed"}`},
		{Record{ID: "runtime", State: Queued, Spec: spec}, `{"id":"runtime","state":"queued","spec":{"instruction":"report","input":"data","output":"result.txt"}}`},
	} {
		raw, err := json.Marshal(test.value)
		if err != nil || string(raw) != test.want {
			t.Fatalf("wire changed: %s, %v", raw, err)
		}
	}
	key := asset.Key{Kind: "workspace", ID: "project"}
	ref := Ref{Key: key, Version: 2, SHA256: strings.Repeat("a", 64), ContentPath: key.ContentPath(2)}
	spec.Mode, spec.InitialWorkspace = CodeTurn, ref
	if !spec.Valid() {
		t.Fatal("valid initial code workspace rejected")
	}
	raw, _ := json.Marshal(spec)
	var restored Spec
	if err := json.Unmarshal(raw, &restored); err != nil || restored != spec {
		t.Fatal("task identity changed across JSON", err)
	}
	for _, mode := range []string{"", TextTurn, FileTurn} {
		spec.Mode = mode
		if spec.Valid() {
			t.Fatal("non-code mode accepted project input", mode)
		}
	}
	spec.Mode = CodeTurn
	spec.InitialWorkspace.SHA256 = strings.Repeat("A", 64)
	if spec.Valid() {
		t.Fatal("accepted noncanonical workspace digest")
	}
}

func TestCodeConfigBoundsEncodedArgumentsBeforeGuestLaunch(t *testing.T) {
	config := CodeConfig{CheckArgv: []string{"/usr/local/bin/python3", "-I", "-m", "unittest"}, MaxOutputBytes: 65536}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	// Escaping can exceed the serialized guest flag bound even when each
	// individual deployment argument is within its own raw byte bound.
	config.CheckArgv = append(config.CheckArgv, strings.Repeat("\n", 8192), strings.Repeat("\n", 8192))
	if config.Validate() == nil {
		t.Fatal("profile accepted a configuration that guest-run must reject")
	}
}
