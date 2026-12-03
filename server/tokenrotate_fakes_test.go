package server

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// In-memory versions of the three rotation queries (IMM-2842), shared by the
// fakes of the project, organization and install token stores. They mirror
// the SQL: the row must be of the scope and target named, a rotated token's
// expiry only ever moves earlier, and a revoked row is not touched.

func rotMatch(r sqlc.ProjectToken, scope string, project, org pgtype.UUID) bool {
	return r.Scope == scope && r.ProjectID == project && r.OrganizationID == org
}

func rotGet(rows []sqlc.ProjectToken, a sqlc.GetTokenForRotationParams) (sqlc.GetTokenForRotationRow, error) {
	for _, r := range rows {
		if r.ID == a.ID && rotMatch(r, a.Scope, a.ProjectID, a.OrganizationID) {
			pred := ""
			for _, p := range rows {
				if p.ReplacedBy == r.ID {
					pred = p.Name
				}
			}
			return sqlc.GetTokenForRotationRow{ID: r.ID, Name: r.Name, Role: r.Role, Permissions: r.Permissions,
				CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt,
				RotatedAt: r.RotatedAt, PredecessorName: pred}, nil
		}
	}
	return sqlc.GetTokenForRotationRow{}, pgx.ErrNoRows
}

func rotTaken(rows []sqlc.ProjectToken, a sqlc.TokenNameTakenParams) bool {
	for _, r := range rows {
		if r.Name == a.Name && rotMatch(r, a.Scope, a.ProjectID, a.OrganizationID) {
			return true
		}
	}
	return false
}

func rotShorten(rows []sqlc.ProjectToken, a sqlc.EndRotatedTokenParams) int64 {
	for i, r := range rows {
		if r.ID == a.ID && rotMatch(r, a.Scope, a.ProjectID, a.OrganizationID) && !r.RevokedAt.Valid && !r.RotatedAt.Valid {
			if !r.ExpiresAt.Valid || a.Deadline.Time.Before(r.ExpiresAt.Time) {
				rows[i].ExpiresAt = a.Deadline
			}
			rows[i].RotatedAt, rows[i].ReplacedBy = a.RotatedAt, a.ReplacedBy
			return 1
		}
	}
	return 0
}

func (t *memOrgTokenTx) GetTokenForRotation(_ context.Context, a sqlc.GetTokenForRotationParams) (sqlc.GetTokenForRotationRow, error) {
	return rotGet(t.rows, a)
}
func (t *memOrgTokenTx) TokenNameTaken(_ context.Context, a sqlc.TokenNameTakenParams) (bool, error) {
	return !t.m.hideNames && rotTaken(t.rows, a), nil
}
func (t *memOrgTokenTx) EndRotatedToken(_ context.Context, a sqlc.EndRotatedTokenParams) (int64, error) {
	return rotShorten(t.rows, a), nil
}

func (t *memProjectTokenTx) GetTokenForRotation(_ context.Context, a sqlc.GetTokenForRotationParams) (sqlc.GetTokenForRotationRow, error) {
	return rotGet(t.rows, a)
}
func (t *memProjectTokenTx) TokenNameTaken(_ context.Context, a sqlc.TokenNameTakenParams) (bool, error) {
	return !t.m.hideNames && rotTaken(t.rows, a), nil
}
func (t *memProjectTokenTx) EndRotatedToken(_ context.Context, a sqlc.EndRotatedTokenParams) (int64, error) {
	return rotShorten(t.rows, a), nil
}

// memTokens keeps rows by secret hash; these view them as a slice and write
// a changed row back.
func (m *memTokens) rotSlice() ([]sqlc.ProjectToken, []string) {
	var rows []sqlc.ProjectToken
	var keys []string
	for k, r := range m.rows {
		rows, keys = append(rows, r), append(keys, k)
	}
	return rows, keys
}

func (m *memInstallTokens) GetTokenForRotation(_ context.Context, a sqlc.GetTokenForRotationParams) (sqlc.GetTokenForRotationRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows, _ := m.rotSlice()
	return rotGet(rows, a)
}

func (m *memInstallTokens) TokenNameTaken(_ context.Context, a sqlc.TokenNameTakenParams) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rows, _ := m.rotSlice()
	return !m.hideNames && rotTaken(rows, a), nil
}

func (m *memInstallTokens) EndRotatedToken(_ context.Context, a sqlc.EndRotatedTokenParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shortenNone {
		return 0, nil
	}
	rows, keys := m.rotSlice()
	n := rotShorten(rows, a)
	for i, r := range rows {
		m.rows[keys[i]] = r
	}
	return n, nil
}

// seedToken is a stored token with a real secret, created at created and
// expiring at expires (zero: never), not yet revoked.
func seedToken(scope db.TokenScope, project, org pgtype.UUID, name, role string, perms []string, created, expires time.Time) (string, sqlc.ProjectToken) {
	secret, err := db.NewProjectTokenSecret()
	if err != nil {
		panic(err)
	}
	id, err := newUUID()
	if err != nil {
		panic(err)
	}
	row := sqlc.ProjectToken{ID: id, Scope: string(scope), ProjectID: project, OrganizationID: org, Name: name, Role: role,
		Permissions: perms, SecretSha256: db.HashProjectToken(secret), CreatedBy: "seeder",
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}}
	if !expires.IsZero() {
		row.ExpiresAt = pgtype.Timestamptz{Time: expires, Valid: true}
	}
	return secret, row
}

func (m *memTokens) put(row sqlc.ProjectToken) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows[hex.EncodeToString(row.SecretSha256)] = row
}
