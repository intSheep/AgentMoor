package worker

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

func TestCodeTaskRefusesLocalWorkerBeforeClaimOrWorkspace(t *testing.T) {
	h := newIsolatedExecutionHarness(t)
	queued := h.submit("")
	queued.Spec.Mode = task.CodeTurn
	key := asset.Key{Kind: "workspace", ID: "uploaded-project"}
	queued.Spec.InitialWorkspace = task.Ref{Key: key, Version: 1, SHA256: strings.Repeat("a", 64), ContentPath: key.ContentPath(1)}
	original := h.api
	h.api = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == h.route("") {
			json.NewEncoder(w).Encode(queued)
			return
		}
		original.ServeHTTP(w, r)
	})
	e := h.engine()
	e.Config.Endpoint = h.server.URL
	e.Config.ExecutionPolicy, e.Config.IsolatedProvider = ExecutionTrustedLocal, ""
	e.Config.RuntimeCLI = "/bin/false"
	if err := e.RunTask(t.Context(), 0); err == nil || !strings.Contains(err.Error(), "gVisor") {
		t.Fatal("local code task was not rejected", err)
	}
	h.claimMu.Lock()
	claims := len(h.claims)
	h.claimMu.Unlock()
	if claims != 0 || h.adapter.nativeCalls.Load() != 0 || h.controller.creates != 0 {
		t.Fatal("rejected code task claimed or executed", claims)
	}
	if _, err := os.Lstat(e.Config.Workspace); !os.IsNotExist(err) {
		t.Fatal("rejected code task created workspace", err)
	}
	if _, _, err := e.execute(t.Context(), queued); err == nil {
		t.Fatal("direct Worker execution bypassed code rejection")
	}
	if _, err := os.Lstat(e.Config.Workspace); !os.IsNotExist(err) || h.adapter.nativeCalls.Load() != 0 {
		t.Fatal("direct rejection touched native/workspace", err)
	}
}
