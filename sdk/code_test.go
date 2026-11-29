package sdk_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/sdk"
)

func TestPublicSDKCanBuildAndRoundTripPinnedCodeRequest(t *testing.T) {
	key := sdk.AssetKey{Kind: "workspace", ID: "project"}
	spec := sdk.Spec{Mode: sdk.CodeTurn, Instruction: "fix the failing test", Output: "delivery.tar",
		InitialWorkspace: sdk.AssetRef{Key: key, Version: 3, SHA256: strings.Repeat("a", 64), ContentPath: key.ContentPath(3)}}
	if !spec.Valid() {
		t.Fatal("SDK-only construction of initial code request failed")
	}
	raw, err := json.Marshal(spec)
	var decoded sdk.Spec
	if err != nil || json.Unmarshal(raw, &decoded) != nil || decoded != spec {
		t.Fatal("public pinned request lost its comparable identity", err)
	}
	config := sdk.CodeConfig{CheckArgv: []string{"/usr/local/bin/python3", "-I", "-m", "unittest"}, MaxOutputBytes: 65536}
	if config.Validate() != nil || (&sdk.CodeFailure{Code: sdk.CodeCheckFailed, Receipt: []byte(`{"outcome":"failed"}`)}).Validate() != nil {
		t.Fatal("public optional code types lost their validation methods")
	}
}
