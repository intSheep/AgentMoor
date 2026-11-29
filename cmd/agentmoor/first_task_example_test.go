package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/httptrace"
	"github.com/intSheep/AgentMoor/internal/platform"
	"github.com/intSheep/AgentMoor/internal/task"
)

// This exercises the public Python client against the real HTTP API/catalog.
// The trusted publisher below is synthetic: it does not execute a CLI, model,
// Worker, Kubernetes Job, or sandbox, and its history bytes are not native data.
func TestFirstTaskHTTPExample(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	python, err := exec.LookPath("python3")
	check(err)
	key := make([]byte, 32)
	_, err = rand.Read(key)
	check(err)
	scope := asset.Scope{Tenant: "example", Project: "reports", Runtime: "report-job", Adapter: "codex"}
	token := func(execute bool) string {
		value, err := platform.Issue(key, platform.Grant{Scope: scope, Read: true, Submit: !execute, Write: execute, Execute: execute, Expires: time.Now().Add(time.Hour).Unix()}, time.Now())
		check(err)
		return value
	}
	submit, execute := token(false), token(true)
	catalog, err := platform.OpenCatalog(ctx, t.TempDir(), "", platform.DiskObjects{Dir: t.TempDir()})
	check(err)
	defer catalog.Close()
	api := platform.API{Catalog: catalog, Secret: key, Temp: t.TempDir(), TaskAdapters: map[string]bool{"codex": true}, TurnEnabled: func(s asset.Scope) bool { return s == scope }, RequestLog: func(httptrace.Event) {}}
	handler := api.Handler()
	allocations := make(chan string, 3)
	var requests []string
	var questions []task.Question
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isConsumer := r.Header.Get("Authorization") == "Bearer "+submit
		if isConsumer {
			mu.Lock()
			requests = append(requests, r.Method+" "+r.URL.Path)
			mu.Unlock()
			if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/turns/") {
				raw, readErr := io.ReadAll(io.LimitReader(r.Body, 1<<20))
				var question task.Question
				if readErr == nil && json.Unmarshal(raw, &question) == nil {
					mu.Lock()
					questions = append(questions, question)
					mu.Unlock()
				}
				r.Body = io.NopCloser(bytes.NewReader(raw))
			}
		}
		handler.ServeHTTP(w, r)
		if isConsumer && r.Method == http.MethodPut {
			allocations <- r.URL.Path
		}
	}))
	defer server.Close()
	publisher, err := platform.NewClient(server.URL, execute)
	check(err)
	fixtureDir := t.TempDir()
	session := uuid.NewString()
	publication := make(chan error, 1)
	go func() {
		for round := range 3 {
			var route string
			select {
			case route = <-allocations:
			case <-ctx.Done():
				publication <- ctx.Err()
				return
			}
			attempt := uuid.NewString()
			var record task.Record
			if err := publisher.JSON(ctx, "POST", route+"/claim", task.Claim{Attempt: attempt}, &record); err != nil {
				publication <- err
				return
			}
			turn := record.TurnID
			for _, item := range []struct {
				key  asset.Key
				data string
			}{
				{asset.Key{Kind: "artifact", ID: "out/reply.txt"}, fmt.Sprintf("synthetic API reply %d\n", round+1)},
				{asset.Key{Kind: "workspace", ID: "root"}, "synthetic workspace, not an archive"},
				{asset.Key{Kind: "session", ID: session}, "synthetic session, not native CLI history"},
			} {
				path := filepath.Join(fixtureDir, uuid.NewString())
				if err := os.WriteFile(path, []byte(item.data), 0600); err != nil {
					publication <- err
					return
				}
				change := asset.Change{Metadata: asset.Metadata{Key: task.TurnKey(turn, item.key), AdapterVersion: "synthetic-api-test", Format: "synthetic.v1", MediaType: "text/plain", Name: "synthetic", SessionID: session, Origin: "synthetic-api-test", Completeness: "complete", SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(item.data))), Size: int64(len(item.data))}}
				if _, err := publisher.Publish(ctx, change, path); err != nil {
					publication <- err
					return
				}
			}
			if err := publisher.JSON(ctx, "POST", route+"/finish", task.Finish{Attempt: attempt, SessionID: session}, &record); err != nil {
				publication <- err
				return
			}
		}
		publication <- nil
	}()
	private := t.TempDir()
	tokenPath := filepath.Join(private, "submit-token")
	check(os.WriteFile(tokenPath, []byte(submit), 0600))
	clientPath, err := filepath.Abs("../../examples/first-task/client.py")
	check(err)
	output := filepath.Join(private, "downloads")
	command := exec.CommandContext(ctx, python, clientPath, "--endpoint", server.URL, "--token-file", tokenPath, "--output-dir", output, "--timeout", "10", "--interval", "0.01")
	command.Env = []string{"PYTHONDONTWRITEBYTECODE=1"}
	if data, err := command.CombinedOutput(); err != nil {
		select {
		case publicationErr := <-publication:
			t.Fatalf("client: %v: %s; publisher: %v", err, data, publicationErr)
		default:
			t.Fatalf("client: %v: %s", err, data)
		}
	}
	check(<-publication)
	data, err := os.ReadFile(filepath.Join(output, "receipts.json"))
	check(err)
	var receipts []struct {
		TurnID     string          `json:"turn_id"`
		SessionID  string          `json:"session_id"`
		Artifact   task.Ref        `json:"artifact"`
		Checkpoint task.Checkpoint `json:"checkpoint"`
	}
	check(json.Unmarshal(data, &receipts))
	if len(receipts) != 3 || receipts[0].TurnID != "" || receipts[1].TurnID == receipts[2].TurnID {
		t.Fatalf("invalid round receipts: %s", data)
	}
	for i, receipt := range receipts {
		if receipt.SessionID != session || receipt.Artifact.Version != 1 || (i > 0 && uuid.Validate(receipt.TurnID) != nil) {
			t.Fatalf("invalid receipt %+v", receipt)
		}
		data, err := os.ReadFile(filepath.Join(output, fmt.Sprintf("%02d-reply.txt", i+1)))
		check(err)
		if string(data) != fmt.Sprintf("synthetic API reply %d\n", i+1) {
			t.Fatalf("wrong reply %q", data)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	var puts, contexts, downloads int
	for _, request := range requests {
		switch {
		case request == "GET /v1/content":
			downloads++
		case request == "GET /v1/tasks/report-job/checkpoint":
		case request == "GET /v1/context":
			contexts++
		case strings.HasPrefix(request, "PUT /v1/tasks/report-job"):
			puts++
		case strings.HasPrefix(request, "GET /v1/tasks/report-job"):
		default:
			t.Fatalf("SaaS client used a non-consumer route: %s", request)
		}
	}
	if puts != 3 || contexts < 1 || downloads != 3 || len(questions) != 2 {
		t.Fatalf("missing public flow requests: %v", requests)
	}
	for index, question := range questions {
		want := receipts[index].Checkpoint
		if question.ExpectedParent == nil || !question.ExpectedParent.Valid() ||
			question.ExpectedParent.SessionID != want.SessionID || question.ExpectedParent.Session != want.Session ||
			question.ExpectedParent.Workspace != want.Workspace || len(question.ExpectedParent.Skills) != 0 {
			t.Fatalf("follow-up did not bind its complete prior receipt checkpoint: %+v", question.ExpectedParent)
		}
	}
}
