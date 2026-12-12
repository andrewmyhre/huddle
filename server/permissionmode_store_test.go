package server

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The permission-mode queries of IMM-2581 over memConvDB, with the same
// semantics as db/query/permission_modes.sql: a set replaces the mode and
// remembers the one it replaced, and writes its audit row only when the mode
// changed.

func (m *memConvDB) GetSessionPermissionMode(_ context.Context, id pgtype.UUID) (sqlc.SessionPermissionMode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return sqlc.SessionPermissionMode{}, errStoreDown
	}
	row, ok := m.modes[id]
	if !ok {
		return sqlc.SessionPermissionMode{}, pgx.ErrNoRows
	}
	m.modeReads++
	if m.askAfterReads > 0 && m.modeReads >= m.askAfterReads {
		next := row
		next.Mode = "ask"
		m.modes[id] = next
	}
	return row, nil
}

func (m *memConvDB) SetSessionPermissionMode(_ context.Context, a sqlc.SetSessionPermissionModeParams) (sqlc.SetSessionPermissionModeRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return sqlc.SetSessionPermissionModeRow{}, errStoreDown
	}
	if m.modes == nil {
		m.modes = map[pgtype.UUID]sqlc.SessionPermissionMode{}
	}
	prev := "ask"
	if old, ok := m.modes[a.SessionID]; ok {
		prev = old.Mode
	}
	m.modes[a.SessionID] = sqlc.SessionPermissionMode{SessionID: a.SessionID, Mode: a.Mode, PreviousMode: prev, SetBy: a.SetBy}
	if prev != a.Mode {
		m.modeAudits = append(m.modeAudits, sqlc.InsertProjectAuditEventParams{ID: a.AuditID, ProjectID: a.ProjectID, Actor: a.Actor,
			Kind: "permission_mode", Action: "set", Subject: a.Subject + ": " + prev + " -> " + a.Mode})
	}
	return sqlc.SetSessionPermissionModeRow{Mode: a.Mode, PreviousMode: prev}, nil
}

func (m *memConvDB) InheritPermissionMode(_ context.Context, a sqlc.InheritPermissionModeParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return errStoreDown
	}
	if _, has := m.modes[a.SessionID]; has {
		return nil
	}
	if m.modes == nil {
		m.modes = map[pgtype.UUID]sqlc.SessionPermissionMode{}
	}
	m.modes[a.SessionID] = sqlc.SessionPermissionMode{SessionID: a.SessionID, Mode: a.Mode, PreviousMode: "ask", SetBy: a.SetBy}
	return nil
}

func (m *memConvDB) GetPermissionModeDefaults(_ context.Context, id pgtype.UUID) (sqlc.GetPermissionModeDefaultsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return sqlc.GetPermissionModeDefaultsRow{}, errStoreDown
	}
	r := sqlc.GetPermissionModeDefaultsRow{OrganizationMode: m.orgDefaultMode, InstallMode: m.installDefaultMode}
	if d, ok := m.projectModes[id]; ok {
		r.ProjectMode = pgtype.Text{String: d.Mode, Valid: true}
	}
	return r, nil
}

func (m *memConvDB) DeleteProjectPermissionMode(_ context.Context, a sqlc.DeleteProjectPermissionModeParams) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return "", errStoreDown
	}
	old, ok := m.projectModes[a.ProjectID]
	if !ok {
		return "", pgx.ErrNoRows
	}
	delete(m.projectModes, a.ProjectID)
	m.modeAudits = append(m.modeAudits, sqlc.InsertProjectAuditEventParams{ID: a.AuditID, ProjectID: a.ProjectID, Actor: a.SetBy,
		Kind: "permission_mode", Action: "delete", Subject: "project default: " + old.Mode + " -> inherit"})
	return old.Mode, nil
}

func (m *memConvDB) GetProjectPermissionMode(_ context.Context, id pgtype.UUID) (sqlc.ProjectPermissionMode, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return sqlc.ProjectPermissionMode{}, errStoreDown
	}
	row, ok := m.projectModes[id]
	if !ok {
		return sqlc.ProjectPermissionMode{}, pgx.ErrNoRows
	}
	return row, nil
}

func (m *memConvDB) SetProjectPermissionMode(_ context.Context, a sqlc.SetProjectPermissionModeParams) (sqlc.SetProjectPermissionModeRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failModes {
		return sqlc.SetProjectPermissionModeRow{}, errStoreDown
	}
	if m.projectModes == nil {
		m.projectModes = map[pgtype.UUID]sqlc.ProjectPermissionMode{}
	}
	prev := "ask"
	old, existed := m.projectModes[a.ProjectID]
	if existed {
		prev = old.Mode
	}
	m.projectModes[a.ProjectID] = sqlc.ProjectPermissionMode{ProjectID: a.ProjectID, Mode: a.Mode, PreviousMode: prev, SetBy: a.SetBy}
	if !existed || prev != a.Mode {
		from := prev
		if !existed {
			from = "inherit"
		}
		m.modeAudits = append(m.modeAudits, sqlc.InsertProjectAuditEventParams{ID: a.AuditID, ProjectID: a.ProjectID, Actor: a.SetBy,
			Kind: "permission_mode", Action: "set", Subject: "project default: " + from + " -> " + a.Mode})
	}
	return sqlc.SetProjectPermissionModeRow{Mode: a.Mode, PreviousMode: prev, Inserted: !existed}, nil
}
