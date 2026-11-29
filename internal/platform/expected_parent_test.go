package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/intSheep/AgentMoor/internal/asset"
	"github.com/intSheep/AgentMoor/internal/task"
)

// This uses the real HTTP API, SQLite catalog and immutable object store. It
// publishes synthetic bytes without a Worker, native CLI or project execution.
func expectedParentHTTP(t *testing.T, skills bool) (*auditLinksHTTP, task.Checkpoint) {
	t.Helper()
	base := newAuditFixture(t)
	return expectedParentOnCatalog(t, base.c, scope("expected-parent"), skills)
}

func expectedParentOnCatalog(t *testing.T, c *Catalog, s asset.Scope, skills bool) (*auditLinksHTTP, task.Checkpoint) {
	t.Helper()
	f := newAuditLinksHTTP(t, c, nil, s)
	var pins []task.SkillPin
	if skills {
		ref := f.publish(t, f.worker, asset.Key{Kind: "skill", ID: "catalog/report"}, "synthetic original rules", "", 0)
		pins = []task.SkillPin{{Name: "report-rules", Source: ref}}
	}
	return f, seedExpectedParentHTTP(t, f, pins)
}

func seedExpectedParentHTTP(t *testing.T, f *auditLinksHTTP, pins []task.SkillPin) task.Checkpoint {
	t.Helper()
	f.json(t, f.submit, "PUT", f.route(""), task.Spec{Mode: task.FileTurn, Instruction: "synthetic source", Output: "report.json"}, new(task.Record))
	attempt, session := uuid.NewString(), uuid.NewString()
	f.json(t, f.worker, "POST", f.route("")+"/claim", task.Claim{Attempt: attempt, Skills: pins}, new(task.Record))
	finish, _ := f.receipt(t, "", session, attempt, "first")
	f.json(t, f.worker, "POST", f.route("")+"/finish", finish, new(task.Record))
	var cp task.Checkpoint
	f.json(t, f.submit, "GET", f.route("")+"/checkpoint", nil, &cp)
	if !cp.Valid() || !slices.Equal(cp.Skills, pins) {
		t.Fatal("real successful checkpoint is incomplete", cp)
	}
	return cp
}

func parentRequest(t *testing.T, f *auditLinksHTTP, method, route string, body any, status int, output any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	parentRawRequest(t, f, method, route, raw, status, output)
}

func parentRawRequest(t *testing.T, f *auditLinksHTTP, method, route string, raw []byte, status int, output any) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+route, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+f.submit.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := f.server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	content, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != status {
		t.Fatalf("%s %s = %d: %s (%v), want %d", method, route, response.StatusCode, content, err, status)
	}
	if output != nil {
		if err = json.Unmarshal(content, output); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExpectedParentHTTPRejectsStaleNewTurnButReplaysOriginalUUID(t *testing.T) {
	base := newAuditFixture(t)
	checkExpectedParentHTTP(t, base.c, scope("expected-parent"))
}

func checkExpectedParentHTTP(t *testing.T, c *Catalog, s asset.Scope) {
	t.Helper()
	f, cp1 := expectedParentOnCatalog(t, c, s, true)
	a, b := uuid.NewString(), uuid.NewString()
	questionA := task.Question{SessionID: cp1.SessionID, Message: "Client A saved this exact parent.", ExpectedParent: &cp1}
	// A has already observed its own UUID absent. B then advances the same
	// native session before A submits its frozen request.
	parentRequest(t, f, "GET", f.route(a), nil, http.StatusNotFound, nil)
	questionB := task.Question{SessionID: cp1.SessionID, Message: "Client B advances first.", ExpectedParent: &cp1}
	var accepted task.Record
	parentRequest(t, f, "PUT", f.route(b), questionB, http.StatusOK, &accepted)
	if accepted.Parent == nil || !reflect.DeepEqual(*accepted.Parent, cp1) {
		t.Fatal("turn did not freeze full expected checkpoint", accepted)
	}
	attempt := uuid.NewString()
	f.json(t, f.worker, "POST", f.route(b)+"/claim", task.Claim{Attempt: attempt, Skills: cp1.Skills}, new(task.Record))
	finish, _ := f.receipt(t, b, cp1.SessionID, attempt, "second")
	f.json(t, f.worker, "POST", f.route(b)+"/finish", finish, new(task.Record))
	var cp2 task.Checkpoint
	f.json(t, f.submit, "GET", f.route("")+"/checkpoint", nil, &cp2)
	if cp2.SessionID != cp1.SessionID || cp2.Session == cp1.Session || cp2.Workspace == cp1.Workspace || !slices.Equal(cp2.Skills, cp1.Skills) {
		t.Fatal("fixture did not advance complete refs in the same native session", cp1, cp2)
	}
	auditCount := func() int {
		t.Helper()
		var count int
		if err := f.c.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM audit_events WHERE scope=$1", f.scope.Prefix()).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	auditBefore := auditCount()
	parentRequest(t, f, "PUT", f.route(a), questionA, http.StatusConflict, nil)
	parentRequest(t, f, "GET", f.route(a), nil, http.StatusNotFound, nil)
	var turns int
	if err := f.c.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM turns WHERE scope=$1", f.scope.Prefix()).Scan(&turns); err != nil || turns != 1 {
		t.Fatal("stale condition allocated a turn", turns, err)
	}
	ensures := 0
	if err := f.c.DispatchQueued(t.Context(), f.scope, func(context.Context, asset.Scope, string) (bool, error) { ensures++; return false, nil }); err != nil || ensures != 0 {
		t.Fatal("stale condition scheduled work", ensures, err)
	}
	if auditCount() != auditBefore {
		t.Fatal("rejected condition inserted an audit transition")
	}
	// The original accepted UUID is immutable, so it remains retryable after
	// latest has advanced. Rebinding that UUID to cp2 is a conflict.
	var completed, retry task.Record
	parentRequest(t, f, "GET", f.route(b), nil, http.StatusOK, &completed)
	parentRequest(t, f, "PUT", f.route(b), questionB, http.StatusOK, &retry)
	if !reflect.DeepEqual(completed, retry) {
		t.Fatal("retry changed the original accepted record", completed, retry)
	}
	wrong := questionB
	wrong.ExpectedParent = &cp2
	parentRequest(t, f, "PUT", f.route(b), wrong, http.StatusConflict, nil)
	wrong = questionB
	wrong.Message += " changed"
	parentRequest(t, f, "PUT", f.route(b), wrong, http.StatusConflict, nil)
	// Omitting the new condition retains existing retries and admission.
	questionB.ExpectedParent = nil
	parentRequest(t, f, "PUT", f.route(b), questionB, http.StatusOK, &retry)
	parentRequest(t, f, "PUT", f.route(a), task.Question{SessionID: cp1.SessionID, Message: questionA.Message}, http.StatusOK, &retry)
	if retry.Parent == nil || !reflect.DeepEqual(*retry.Parent, cp2) {
		t.Fatal("legacy omitted condition no longer selects latest", retry)
	}
}

func TestExpectedParentHTTPChecksCompleteIdentityBeforeAllocation(t *testing.T) {
	f, cp := expectedParentHTTP(t, true)
	mutations := []struct {
		name   string
		change func(*task.Checkpoint)
		status int
	}{
		{"session ID", func(c *task.Checkpoint) { c.SessionID = "other-native" }, 409},
		{"session version", func(c *task.Checkpoint) {
			c.Session.Version++
			c.Session.ContentPath = c.Session.Key.ContentPath(c.Session.Version)
		}, 409},
		{"session hash", func(c *task.Checkpoint) { c.Session.SHA256 = strings.Repeat("f", 64) }, 409},
		{"session key", func(c *task.Checkpoint) {
			c.Session.ID = "other"
			c.Session.ContentPath = c.Session.Key.ContentPath(c.Session.Version)
		}, 409},
		{"workspace version", func(c *task.Checkpoint) {
			c.Workspace.Version++
			c.Workspace.ContentPath = c.Workspace.Key.ContentPath(c.Workspace.Version)
		}, 409},
		{"workspace hash", func(c *task.Checkpoint) { c.Workspace.SHA256 = strings.Repeat("f", 64) }, 409},
		{"workspace key", func(c *task.Checkpoint) {
			c.Workspace.ID = "other"
			c.Workspace.ContentPath = c.Workspace.Key.ContentPath(c.Workspace.Version)
		}, 409},
		{"pin version", func(c *task.Checkpoint) {
			c.Skills[0].Source.Version++
			c.Skills[0].Source.ContentPath = c.Skills[0].Source.Key.ContentPath(c.Skills[0].Source.Version)
		}, 409},
		{"pin name", func(c *task.Checkpoint) { c.Skills[0].Name = "different-rules" }, 409},
		{"pin omitted", func(c *task.Checkpoint) { c.Skills = nil }, 409},
		{"missing session ID", func(c *task.Checkpoint) { c.SessionID = "" }, 400},
		{"unsafe session ID", func(c *task.Checkpoint) { c.SessionID = "../other" }, 400},
		{"session kind", func(c *task.Checkpoint) { c.Session.Kind = "workspace" }, 400},
		{"session missing key", func(c *task.Checkpoint) { c.Session.ID = "" }, 400},
		{"session unsafe key", func(c *task.Checkpoint) { c.Session.ID = "../other" }, 400},
		{"session missing version", func(c *task.Checkpoint) { c.Session.Version = 0 }, 400},
		{"session missing hash", func(c *task.Checkpoint) { c.Session.SHA256 = "" }, 400},
		{"session noncanonical hash", func(c *task.Checkpoint) { c.Session.SHA256 = strings.Repeat("A", 64) }, 400},
		{"session unversioned path", func(c *task.Checkpoint) { c.Session.ContentPath = "/v1/content" }, 400},
		{"workspace kind", func(c *task.Checkpoint) { c.Workspace.Kind = "artifact" }, 400},
		{"workspace missing key", func(c *task.Checkpoint) { c.Workspace.ID = "" }, 400},
		{"workspace missing version", func(c *task.Checkpoint) { c.Workspace.Version = 0 }, 400},
		{"workspace missing hash", func(c *task.Checkpoint) { c.Workspace.SHA256 = "" }, 400},
		{"workspace cross-origin path", func(c *task.Checkpoint) { c.Workspace.ContentPath = "https://other.invalid" + c.Workspace.ContentPath }, 400},
		{"invalid pin", func(c *task.Checkpoint) { c.Skills[0].Source.SHA256 = "" }, 400},
		{"duplicate pin", func(c *task.Checkpoint) { c.Skills = append(c.Skills, c.Skills[0]) }, 400},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			changed := cp
			changed.Skills = slices.Clone(cp.Skills)
			tc.change(&changed)
			turn := uuid.NewString()
			parentRequest(t, f, "PUT", f.route(turn), task.Question{SessionID: cp.SessionID, Message: "Same message.", ExpectedParent: &changed}, tc.status, nil)
			if _, err := f.c.readTask(t.Context(), taskAddress{f.scope, turn}); !errors.Is(err, ErrMissing) {
				t.Fatal("rejected condition allocated a turn", err)
			}
		})
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`null`), json.RawMessage(`{}`), json.RawMessage(`[]`), json.RawMessage(`true`),
		json.RawMessage(`{"session_id":"first","session_id":"second"}`),
		json.RawMessage(`{"session_id":"native","unknown":true}`),
	} {
		parentRequest(t, f, "PUT", f.route(uuid.NewString()), map[string]any{"session_id": cp.SessionID, "message": "Same message.", "expected_parent": raw}, 400, nil)
	}
	// Otherwise complete conditions prove the strict decoder, rather than
	// merely failing because a required reference is missing.
	validRaw, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{`,"unknown":true}`, fmt.Sprintf(`,"session_id":%q}`, cp.SessionID)} {
		changed := append(slices.Clone(validRaw[:len(validRaw)-1]), suffix...)
		parentRequest(t, f, "PUT", f.route(uuid.NewString()), map[string]any{"session_id": cp.SessionID, "message": "Same message.", "expected_parent": json.RawMessage(changed)}, 400, nil)
	}
	validQuestion, err := json.Marshal(task.Question{SessionID: cp.SessionID, Message: "Same message.", ExpectedParent: &cp})
	if err != nil {
		t.Fatal(err)
	}
	duplicateCondition := append(slices.Clone(validQuestion[:len(validQuestion)-1]), []byte(`,"expected_parent":`)...)
	duplicateCondition = append(duplicateCondition, validRaw...)
	duplicateCondition = append(duplicateCondition, '}')
	parentRawRequest(t, f, "PUT", f.route(uuid.NewString()), duplicateCondition, 400, nil)
	parentRawRequest(t, f, "PUT", f.route(uuid.NewString()), append(slices.Clone(validQuestion), []byte(` {}`)...), 400, nil)
	invalid := cp
	invalid.Workspace = task.Ref{}
	if _, err := f.c.submitTurn(t.Context(), taskAddress{f.scope, uuid.NewString()}, task.Question{SessionID: cp.SessionID, Message: "Direct catalog.", ExpectedParent: &invalid}); !errors.Is(err, errBadRequest) {
		t.Fatal("direct catalog accepted malformed parent", err)
	}
	var count int
	if err := f.c.db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM turns WHERE scope=$1", f.scope.Prefix()).Scan(&count); err != nil || count != 0 {
		t.Fatal("invalid conditions inserted rows", count, err)
	}
}

func TestExpectedParentHTTPEmptySkillsEqualOmittedSkills(t *testing.T) {
	f, cp := expectedParentHTTP(t, false)
	raw, err := json.Marshal(cp)
	if err != nil {
		t.Fatal(err)
	}
	var parent map[string]any
	if err = json.Unmarshal(raw, &parent); err != nil {
		t.Fatal(err)
	}
	parent["skills"] = []any{}
	turn := uuid.NewString()
	var accepted task.Record
	parentRequest(t, f, "PUT", f.route(turn), map[string]any{"session_id": cp.SessionID, "message": "Continue.", "expected_parent": parent}, 200, &accepted)
	if accepted.Parent == nil || len(accepted.Parent.Skills) != 0 {
		t.Fatal("empty pin list changed checkpoint", accepted)
	}
	parentRequest(t, f, "PUT", f.route(turn), task.Question{SessionID: cp.SessionID, Message: "Continue.", ExpectedParent: &cp}, 200, nil)
}

func TestExpectedParentHTTPBoundsAllowCompletePinsAndKeepLegacyLimit(t *testing.T) {
	base := newAuditFixture(t)
	f := newAuditLinksHTTP(t, base.c, base.r, scope("expected-parent-large"))
	var pins []task.SkillPin
	for i := range task.MaxSkills {
		key := asset.Key{Kind: "skill", ID: "catalog/" + strings.Repeat("s", 4000) + fmt.Sprintf("%02d", i)}
		ref := f.publish(t, f.worker, key, "synthetic original rules", "", 0)
		pins = append(pins, task.SkillPin{Name: fmt.Sprintf("report-%02d", i), Source: ref})
	}
	cp := seedExpectedParentHTTP(t, f, pins)
	raw, err := json.Marshal(task.Question{SessionID: cp.SessionID, Message: "Continue.", ExpectedParent: &cp})
	if err != nil || len(raw) <= 64<<10 || len(raw) >= 1<<20 {
		t.Fatal("fixture does not exercise the larger complete-checkpoint bound", len(raw), err)
	}
	turn := f.route(uuid.NewString())
	parentRawRequest(t, f, "PUT", turn, raw, 200, nil)
	tooLarge := append(slices.Clone(raw), bytes.Repeat([]byte(" "), (1<<20)+1-len(raw))...)
	parentRawRequest(t, f, "PUT", turn, tooLarge, 400, nil)
	// Leading/trailing whitespace counts toward the old request-body limit.
	legacy, err := json.Marshal(task.Question{SessionID: cp.SessionID, Message: "Continue."})
	if err != nil {
		t.Fatal(err)
	}
	legacy = append(legacy, bytes.Repeat([]byte(" "), (64<<10)+1-len(legacy))...)
	parentRawRequest(t, f, "PUT", f.route(uuid.NewString()), legacy, 400, nil)
}
