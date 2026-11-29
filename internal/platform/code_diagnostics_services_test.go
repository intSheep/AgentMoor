//go:build integration

package platform

import (
	"bytes"
	"io"
	"testing"
	"time"

	"github.com/intSheep/AgentMoor/internal/task"
)

func checkCodeDiagnosticsPostgres(t *testing.T, catalog *Catalog, dir, dsn string) {
	t.Helper()
	reader, err := OpenAuditReader(t.Context(), dir, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	f := newCodePlatformFixtureWithCatalog(t, auditFixture{c: catalog, r: reader, dir: dir}, scope("code-postgres"))
	before := len(auditEvents(t, reader, f.address.Scope))
	if _, err = catalog.writer.ExecContext(t.Context(), `CREATE FUNCTION reject_code_diagnostic() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.event LIKE '%"action":"diagnostics.linked"%' THEN RAISE EXCEPTION 'synthetic diagnostic audit rejection'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER reject_code_diagnostic BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION reject_code_diagnostic()`); err != nil {
		t.Fatal(err)
	}
	drop := func() {
		if _, err := catalog.writer.ExecContext(t.Context(), "DROP TRIGGER IF EXISTS reject_code_diagnostic ON audit_events; DROP FUNCTION IF EXISTS reject_code_diagnostic()"); err != nil {
			t.Error(err)
		}
	}
	defer drop()
	var record task.Record
	if err = f.client.JSON(t.Context(), "POST", f.route()+"/finish", f.finish, &record); err == nil {
		t.Fatal("audit rejection committed failure")
	}
	stored, err := catalog.readStoredTask(t.Context(), taskAddress{Scope: f.address.Scope})
	if err != nil || stored.State != task.Running || stored.Diagnostics != (task.Ref{}) || len(auditEvents(t, reader, f.address.Scope)) != before {
		t.Fatal("Postgres failure proof/link did not roll back", err)
	}
	drop()
	if err = f.client.JSON(t.Context(), "POST", f.route()+"/finish", f.finish, &record); err != nil || record.State != task.Failed || record.Diagnostics != f.finish.Diagnostics {
		t.Fatal("sealed diagnostic could not retry after rollback", err)
	}
	events := auditEvents(t, reader, f.address.Scope)
	if len(events) != before+3 || events[len(events)-2].Action != "sandbox.failure_accepted" || events[len(events)-1].Action != "diagnostics.linked" {
		t.Fatal("Postgres failure audit not atomic")
	}
	if err = f.client.JSON(t.Context(), "POST", f.route()+"/finish", f.finish, &record); err != nil || len(auditEvents(t, reader, f.address.Scope)) != len(events) {
		t.Fatal("Postgres ACK duplicated failure proof", err)
	}
	codePublishDiagnostic(t, catalog, f.address.Scope, "", platformDiagnosticTarWith(t, "newer version"), 1)
	if _, err = catalog.Collect(t.Context(), f.address.Scope, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	metadata, stream, err := f.client.Content(t.Context(), f.finish.Diagnostics.Key, f.finish.Diagnostics.Version)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(stream)
	stream.Close()
	if err != nil || metadata.SHA256 != f.finish.Diagnostics.SHA256 || !bytes.Equal(raw, f.diagnostics) {
		t.Fatal("S3 immutable failure diagnostic changed or was collected", err)
	}
}
