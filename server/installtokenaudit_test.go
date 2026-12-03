package server

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

type memAuditSink struct {
	mu   sync.Mutex
	rows []sqlc.InsertOrganizationAuditEventParams
}

func (m *memAuditSink) InsertOrganizationAuditEvent(_ context.Context, a sqlc.InsertOrganizationAuditEventParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, a)
	return nil
}

// An install token's create and revoke each write one organization audit row
// under the install organization, naming the token and its role and never its
// set, through the real install token routes (IMM-2839).
func TestInstallTokenCreateAndRevokeWriteAuditRows(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	sink := &memAuditSink{}
	rig.api.WithAudit(NewInstallTokenAuditWriter(sink))
	tok := rig.mint(t, "ops", itAllReads)
	path := AdminTokensPath + "/" + tok.Token.ID
	if rec := rig.as(itAdmin, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code)
	}
	// A repeated revoke, a duplicate name and a refused create write nothing.
	rig.as(itAdmin, http.MethodDelete, path, "")
	rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body("ops", itRead, rig.now.Add(3600e9)))
	rig.as(itPlain, http.MethodPost, AdminTokensPath, rig.body("nope", itRead, rig.now.Add(3600e9)))
	var got []string
	for _, r := range sink.rows {
		got = append(got, strings.Join([]string{uuidString(r.OrganizationID), r.Actor, r.Kind, r.Action, r.Subject}, "|"))
	}
	want := []string{
		db.InstallOrganizationID + "|" + itAdmin + "|token|create|ops (Custom)",
		db.InstallOrganizationID + "|" + itAdmin + "|token|revoke|ops (Custom)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("audit rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, g := range got {
		if strings.Contains(g, "Users: Read") || strings.Contains(g, "hgo_") {
			t.Errorf("audit row %q names a permission or a secret", g)
		}
	}
}

// A rotation's row names the old token and its replacement, never the set,
// under the install organization.
func TestInstallTokenRotateWritesAnAuditRow(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	sink := &memAuditSink{}
	rig.api.WithAudit(NewInstallTokenAuditWriter(sink))
	_, old := rig.seedInstall("ops", itAllReads, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	if code, _ := rig.rotate(t, itAdmin, uuidString(old.ID)); code != http.StatusCreated {
		t.Fatal(code)
	}
	if len(sink.rows) != 1 {
		t.Fatalf("%d rows, want 1", len(sink.rows))
	}
	r := sink.rows[0]
	if uuidString(r.OrganizationID) != db.InstallOrganizationID || r.Actor != itAdmin || r.Kind != "token" || r.Action != "rotate" || r.Subject != "ops (Custom) -> ops-2" {
		t.Errorf("row = %+v", r)
	}
}
