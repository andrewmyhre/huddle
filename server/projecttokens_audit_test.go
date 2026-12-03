package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Project tokens are audited too (IMM-2839, decision 6 of IMM-2836): a create
// and a revoke each write a project_audit_events row naming the token and its
// role, in the change's own transaction. These run the handlers over an
// in-memory transaction; the same rows against Postgres are asserted in
// projecttokens_test.go.

type memProjectTokenStore struct {
	rows      []sqlc.ProjectToken
	audit     []sqlc.ProjectAuditEvent
	failAudit bool
	// hideNames: see memOrgTokenStore.
	hideNames bool
}

func (m *memProjectTokenStore) inTx(_ context.Context, fn func(projectTokenTx) error) error {
	tx := &memProjectTokenTx{m: m, rows: append([]sqlc.ProjectToken(nil), m.rows...), audit: append([]sqlc.ProjectAuditEvent(nil), m.audit...)}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit = tx.rows, tx.audit
	return nil
}

type memProjectTokenTx struct {
	m     *memProjectTokenStore
	rows  []sqlc.ProjectToken
	audit []sqlc.ProjectAuditEvent
}

func (t *memProjectTokenTx) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	for _, r := range t.rows {
		if r.Scope == a.Scope && r.ProjectID == a.ProjectID && r.Name == a.Name {
			return sqlc.ProjectToken{}, &pgconn.PgError{Code: "23505", ConstraintName: "project_tokens_project_id_name_key"}
		}
	}
	row := sqlc.ProjectToken{ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, Name: a.Name, SecretSha256: a.SecretSha256, Role: a.Role,
		CreatedBy: a.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ExpiresAt: a.ExpiresAt, Permissions: a.Permissions}
	t.rows = append(t.rows, row)
	return row, nil
}

func (t *memProjectTokenTx) GetProjectTokenInProject(_ context.Context, a sqlc.GetProjectTokenInProjectParams) (sqlc.GetProjectTokenInProjectRow, error) {
	for _, r := range t.rows {
		if r.ID == a.ID && r.ProjectID == a.ProjectID {
			return sqlc.GetProjectTokenInProjectRow{ID: r.ID, Name: r.Name, Role: r.Role}, nil
		}
	}
	return sqlc.GetProjectTokenInProjectRow{}, pgx.ErrNoRows
}

func (t *memProjectTokenTx) RevokeProjectToken(_ context.Context, a sqlc.RevokeProjectTokenParams) (int64, error) {
	for i, r := range t.rows {
		if r.ID == a.ID && r.ProjectID == a.ProjectID && !r.RevokedAt.Valid {
			t.rows[i].RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memProjectTokenTx) InsertProjectAuditEvent(_ context.Context, a sqlc.InsertProjectAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.ProjectAuditEvent{ID: a.ID, ProjectID: a.ProjectID, Actor: a.Actor, Kind: a.Kind, Action: a.Action, Subject: a.Subject})
	return nil
}

func newProjectTokenAuditRig() (*ProjectTokenAPI, *memProjectTokenStore, context.Context) {
	store := &memProjectTokenStore{}
	api := &ProjectTokenAPI{log: zap.NewNop(), now: time.Now, inTx: store.inTx}
	return api, store, noteRequestSession(context.Background(), &Session{UserID: testSub})
}

func projectTokenCreate(t *testing.T, api *ProjectTokenAPI, ctx context.Context, project, name, role string) *ProjectTokenCreatedOutput {
	t.Helper()
	in := &CreateProjectTokenInput{ProjectID: project}
	in.Body.Name, in.Body.Role = name, role
	out, err := api.Create(ctx, in)
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return out
}

func (m *memProjectTokenStore) lines() []string {
	var out []string
	for _, e := range m.audit {
		out = append(out, strings.Join([]string{uuidString(e.ProjectID), e.Actor, e.Kind, e.Action, e.Subject}, "|"))
	}
	return out
}

func TestProjectTokenAuditRows(t *testing.T) {
	t.Parallel()
	api, store, ctx := newProjectTokenAuditRig()
	a := projectTokenCreate(t, api, ctx, tokProjectA, "ci", db.ProjectAgentClientRole)
	projectTokenCreate(t, api, ctx, tokProjectA, "plain", "")
	if _, err := api.Revoke(ctx, &RevokeProjectTokenInput{ProjectID: tokProjectA, TokenID: a.Body.Token.ID}); err != nil {
		t.Fatal(err)
	}
	// A repeated revoke, a token of another project and a missing one write
	// nothing.
	if _, err := api.Revoke(ctx, &RevokeProjectTokenInput{ProjectID: tokProjectA, TokenID: a.Body.Token.ID}); err != nil {
		t.Errorf("second revoke: %v", err)
	}
	for _, c := range []RevokeProjectTokenInput{
		{ProjectID: tokProjectB, TokenID: a.Body.Token.ID},
		{ProjectID: tokProjectA, TokenID: tokProjectNone},
	} {
		_, err := api.Revoke(ctx, &c)
		var se interface{ GetStatus() int }
		if !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
			t.Errorf("revoke %+v = %v, want 404", c, err)
		}
	}
	want := []string{
		tokProjectA + "|" + testSub + "|token|create|ci (Project Agent Client)",
		tokProjectA + "|" + testSub + "|token|create|plain (Agent Client)",
		tokProjectA + "|" + testSub + "|token|revoke|ci (Project Agent Client)",
	}
	if got := store.lines(); !reflect.DeepEqual(got, want) {
		t.Errorf("audit rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !store.rows[0].RevokedAt.Valid || store.rows[1].RevokedAt.Valid {
		t.Errorf("revoked flags = %v %v", store.rows[0].RevokedAt.Valid, store.rows[1].RevokedAt.Valid)
	}
}

// A failed audit write leaves no token and no revocation, and a failed
// create does not show a secret.
func TestProjectTokenAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	api, store, ctx := newProjectTokenAuditRig()
	keep := projectTokenCreate(t, api, ctx, tokProjectA, "keep", "")
	store.failAudit = true
	in := &CreateProjectTokenInput{ProjectID: tokProjectA}
	in.Body.Name = "lost"
	if out, err := api.Create(ctx, in); err == nil || out != nil {
		t.Errorf("create with a failing audit = %v, %v", out, err)
	}
	if _, err := api.Revoke(ctx, &RevokeProjectTokenInput{ProjectID: tokProjectA, TokenID: keep.Body.Token.ID}); err == nil {
		t.Error("revoke with a failing audit succeeded")
	}
	if len(store.rows) != 1 || store.rows[0].RevokedAt.Valid || len(store.audit) != 1 {
		t.Errorf("rows %d, revoked %v, audit %d after the rolled-back writes", len(store.rows), store.rows[0].RevokedAt.Valid, len(store.audit))
	}
}

// The audit events read declares every action a token audit row can carry:
// the spec's action enum must contain what the token audit writers emit
// (create and revoke today, rotate with IMM-2842) and the migration allows.
func TestProjectAuditEventActionEnumCoversTokenActions(t *testing.T) {
	t.Parallel()
	f, ok := reflect.TypeOf(ProjectAuditEvent{}).FieldByName("Action")
	if !ok {
		t.Fatal("no Action field")
	}
	declared := map[string]bool{}
	for _, a := range strings.Split(f.Tag.Get("enum"), ",") {
		declared[a] = true
	}
	for _, a := range []string{tokenAuditCreate, tokenAuditRevoke, "rotate"} {
		if !declared[a] {
			t.Errorf("the audit event action enum lacks %q, which a token audit row carries", a)
		}
	}
	// A control: an action that was always there.
	if !declared["set"] {
		t.Error("the enum was not parsed")
	}
}

// auditTokenProject writes one organization row naming the project and the
// token, with the token's actor, and returns the sink's error.
func TestAuditTokenProjectRow(t *testing.T) {
	t.Parallel()
	sink := &memAuditSink{}
	org := mustUUID(t, scopeOrgA)
	actor := db.TokenActor(db.TokenScopeOrganization, scopeOrgA, "maker")
	if err := auditTokenProject(context.Background(), sink, org, actor, "web", "maker"); err != nil {
		t.Fatal(err)
	}
	if len(sink.rows) != 1 {
		t.Fatalf("%d rows, want 1", len(sink.rows))
	}
	r := sink.rows[0]
	if r.OrganizationID != org || r.Actor != "token:org:"+scopeOrgA+":maker" || r.Kind != "project" || r.Action != "create" || r.Subject != "web (by token maker)" {
		t.Errorf("row = %+v", r)
	}
	if err := auditTokenProject(context.Background(), failingSink{}, org, actor, "web", "maker"); err == nil {
		t.Error("a failing sink's error was swallowed")
	}
}

type failingSink struct{}

func (failingSink) InsertOrganizationAuditEvent(context.Context, sqlc.InsertOrganizationAuditEventParams) error {
	return errors.New("sink down")
}
