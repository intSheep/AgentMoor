package platform

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

func TestCheckpointHTTPReadiness(t *testing.T) {
	catalog, err := OpenCatalog(t.Context(), t.TempDir(), "", DiskObjects{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	secret := bytes.Repeat([]byte{8}, 32)
	server := httptest.NewServer((&API{Catalog: catalog, Secret: secret, Temp: t.TempDir(),
		TaskAdapters: map[string]bool{"codex": true}, TurnEnabled: func(asset.Scope) bool { return true }}).Handler())
	defer server.Close()
	token := func(t *testing.T, s asset.Scope, grant Grant) string {
		t.Helper()
		grant.Scope, grant.Expires = s, time.Now().Add(time.Hour).Unix()
		value, err := Issue(secret, grant, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	request := func(t *testing.T, method, path, credential string, input any, status int, code, message string, output any) {
		t.Helper()
		var body io.Reader
		if input != nil {
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if credential != "" {
			req.Header.Set("Authorization", "Bearer "+credential)
		}
		if input != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != status || response.Header.Get("X-Agentmoor-Error-Code") != code {
			t.Fatalf("%s %s = %d, code %q, body %q; want %d, code %q", method, path,
				response.StatusCode, response.Header.Get("X-Agentmoor-Error-Code"), raw, status, code)
		}
		if message != "" && string(raw) != message+"\n" {
			t.Fatalf("%s %s body = %q; want %q", method, path, raw, message+"\n")
		}
		if output != nil {
			if err = json.Unmarshal(raw, output); err != nil {
				t.Fatal(err)
			}
		}
	}
	spec := task.Spec{Instruction: "Summarize synthetic sales.", Input: "east,98", Output: "report.json"}
	for _, state := range []string{task.Queued, task.Running, task.Failed, task.Cancelled} {
		t.Run(string(state), func(t *testing.T) {
			s := asset.Scope{Tenant: "saas", Project: "readiness", Runtime: string(state), Adapter: "codex"}
			submit := token(t, s, Grant{Read: true, Submit: true})
			execute := token(t, s, Grant{Read: true, Write: true, Execute: true})
			read := token(t, s, Grant{Read: true})
			route := "/v1/tasks/" + s.Runtime
			request(t, "PUT", route, submit, spec, 200, "", "", nil)
			if state == task.Running || state == task.Failed {
				attempt := uuid.NewString()
				request(t, "POST", route+"/claim", execute, task.Claim{Attempt: attempt}, 200, "", "", nil)
				if state == task.Failed {
					request(t, "POST", route+"/finish", execute, task.Finish{Attempt: attempt, Error: "synthetic execution failure"}, 200, "", "", nil)
				}
			} else if state == task.Cancelled {
				request(t, "POST", route+"/cancel", submit, nil, 200, "", "", nil)
			}
			request(t, "GET", route+"/checkpoint", read, nil, 409, "checkpoint_unavailable", "no successful checkpoint is available", nil)
			changed := spec
			changed.Input = "different synthetic sales"
			request(t, "PUT", route, submit, changed, 409, "", "version conflict", nil)
			var record task.Record
			request(t, "GET", route, read, nil, 200, "", "", &record)
			if record.State != state || record.Spec != spec || len(record.Assets) != 0 {
				t.Fatal("checkpoint lookup or conflicting submission changed the task", record)
			}
			request(t, "GET", route+"/checkpoint", "", nil, 401, "", "unauthorized", nil)
			request(t, "GET", route+"/checkpoint", token(t, s, Grant{Write: true}), nil, 403, "", "forbidden", nil)
			other := s
			other.Tenant = "other"
			request(t, "GET", route+"/checkpoint", token(t, other, Grant{Read: true}), nil, 404, "", ErrMissing.Error(), nil)
			request(t, "GET", "/v1/tasks/missing/checkpoint", read, nil, 404, "", ErrMissing.Error(), nil)
		})
	}
	t.Run("successful checkpoint survives failed or cancelled follow-up", func(t *testing.T) {
		s := asset.Scope{Tenant: "saas", Project: "readiness", Runtime: "successful", Adapter: "codex"}
		submit := token(t, s, Grant{Read: true, Submit: true})
		execute := token(t, s, Grant{Read: true, Write: true, Execute: true})
		route := "/v1/tasks/" + s.Runtime
		request(t, "PUT", route, submit, spec, 200, "", "", nil)
		attempt, session := uuid.NewString(), uuid.NewString()
		request(t, "POST", route+"/claim", execute, task.Claim{Attempt: attempt}, 200, "", "", nil)
		client, err := NewClient(server.URL, execute)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "synthetic-content")
		if err = os.WriteFile(file, []byte("synthetic content"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, key := range []asset.Key{{Kind: "artifact", ID: "out/report.json"}, {Kind: "session", ID: session}, {Kind: "workspace", ID: "root"}} {
			ch := change("synthetic content", 0)
			ch.Key, ch.SessionID = key, session
			if _, err = client.Publish(t.Context(), ch, file); err != nil {
				t.Fatal(err)
			}
		}
		var completed task.Record
		request(t, "POST", route+"/finish", execute, task.Finish{Attempt: attempt, SessionID: session}, 200, "", "", &completed)
		var checkpoint task.Checkpoint
		request(t, "GET", route+"/checkpoint", submit, nil, 200, "", "", &checkpoint)
		if completed.State != task.Succeeded || checkpoint.SessionID != session || checkpoint.Session.Version != 1 || checkpoint.Workspace.Version != 1 {
			t.Fatal("successful checkpoint changed", completed, checkpoint)
		}
		for _, state := range []string{task.Failed, task.Cancelled} {
			turn := route + "/turns/" + uuid.NewString()
			request(t, "PUT", turn, submit, task.Question{SessionID: session, Message: "Continue the synthetic report."}, 200, "", "", nil)
			if state == task.Failed {
				attempt := uuid.NewString()
				request(t, "POST", turn+"/claim", execute, task.Claim{Attempt: attempt}, 200, "", "", nil)
				request(t, "POST", turn+"/finish", execute, task.Finish{Attempt: attempt, Error: "synthetic follow-up failure"}, 200, "", "", nil)
			} else {
				request(t, "POST", turn+"/cancel", submit, nil, 200, "", "", nil)
			}
			var got task.Checkpoint
			request(t, "GET", route+"/checkpoint", submit, nil, 200, "", "", &got)
			if !reflect.DeepEqual(got, checkpoint) {
				t.Fatal("failed or cancelled follow-up changed the successful checkpoint", state, got, checkpoint)
			}
		}
	})
}
