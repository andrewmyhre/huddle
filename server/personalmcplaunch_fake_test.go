package server

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// GetProjectPersonalMCPSwitches is the project's switches, as
// db/query/personal_mcp_switches.sql reads them.
func (m *memConvDB) GetProjectPersonalMCPSwitches(_ context.Context, id pgtype.UUID) (sqlc.GetProjectPersonalMCPSwitchesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failSwitches {
		return sqlc.GetProjectPersonalMCPSwitchesRow{}, errors.New("db down")
	}
	if r, ok := m.personalSwitches[id]; ok {
		return r, nil
	}
	return sqlc.GetProjectPersonalMCPSwitchesRow{IsPersonal: true}, nil
}
