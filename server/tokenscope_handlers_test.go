package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// oneInstrStore answers one project's instructions; the rest of the store
// interface is nil and would panic if the handler reached it.
type oneInstrStore struct{ projectInstructionStore }

func (oneInstrStore) GetProject(context.Context, pgtype.UUID) (sqlc.Project, error) {
	return sqlc.Project{}, nil
}
func (oneInstrStore) GetProjectInstructions(context.Context, pgtype.UUID) (sqlc.ProjectInstruction, error) {
	return sqlc.ProjectInstruction{Body: "SECRET-INSTRUCTIONS", UpdatedBy: "someone"}, nil
}
func (oneInstrStore) GetOrganizationInstructions(context.Context, pgtype.UUID) (sqlc.OrganizationInstruction, error) {
	return sqlc.OrganizationInstruction{Body: "ORG-INSTRUCTIONS"}, nil
}

// oneSwitchStore answers one project's personal-MCP switch.
type oneSwitchStore struct{ personalMCPSwitchStore }

func (oneSwitchStore) GetProjectPersonalMCPSwitches(context.Context, pgtype.UUID) (sqlc.GetProjectPersonalMCPSwitchesRow, error) {
	return sqlc.GetProjectPersonalMCPSwitchesRow{ProjectExplicit: pgtype.Bool{Bool: true, Valid: true}}, nil
}

// An organization token holding Projects: Read passes the guard on every
// project read of its organization (IMM-2838 resolves reach only), so the
// handlers that were never meant for a token refuse it themselves: 403, with
// the exact words, and nothing returned. Each handler has a store that
// would answer, so with the refusal removed it returns data and the test
// fails on its assertions, not on a crash. A caller that is no token gets
// the data (the control).
func TestTokensAreRefusedByHandlersMeantForPeople(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	secrets := newSecretRig(t)
	pid := mustUUID(t, secrets.project)
	secrets.store.rows = append(secrets.store.rows, memSecretRow{id: pid, project: pid, name: "API_KEY", createdBy: "someone"})
	secrets.store.audit = append(secrets.store.audit, sqlc.ProjectAuditEvent{ID: pid, ProjectID: pid, Kind: "secret", Action: "set", Subject: "API_KEY", Actor: "someone"})
	instr := &ProjectInstructionAPI{store: oneInstrStore{}}
	sw := &PersonalMCPSwitchAPI{store: oneSwitchStore{}}
	tokens := map[string]*Token{
		"project":      {Scope: db.TokenScopeProject, ProjectID: scopeA1, Name: "p"},
		"organization": {Scope: db.TokenScopeOrganization, OrganizationID: scopeOrgA, Name: "o", Role: db.CustomTokenRole, Permissions: []string{"Projects: Read", "Projects: Create"}},
		"install":      {Scope: db.TokenScopeInstall, Name: "i"},
	}
	// Each call returns whether it handed back data, and its error.
	calls := []struct {
		name, refusal string
		call          func(context.Context) (bool, error)
	}{
		{"secret names", "cannot list a project's secrets", func(c context.Context) (bool, error) {
			out, err := secrets.api.List(c, &ProjectSecretsInput{ProjectID: secrets.project})
			return out != nil && len(out.Body.Secrets) == 1, err
		}},
		{"audit events", "cannot read a project's audit events", func(c context.Context) (bool, error) {
			out, err := secrets.api.AuditEvents(c, &ProjectAuditEventsInput{ProjectID: secrets.project})
			return out != nil && len(out.Body.Events) == 1, err
		}},
		{"instructions", "cannot read a project's instructions", func(c context.Context) (bool, error) {
			out, err := instr.Get(c, &ProjectInstructionsInput{ProjectID: scopeA1})
			return out != nil && out.Body.Body == "SECRET-INSTRUCTIONS", err
		}},
		{"personal MCP switch", "cannot read a project's personal MCP switch", func(c context.Context) (bool, error) {
			out, err := sw.GetProject(c, &ProjectPersonalMCPInput{ProjectID: scopeA1})
			return out != nil && out.Body.Explicit, err
		}},
	}
	for _, c := range calls {
		if data, err := c.call(ctx); err != nil || !data {
			t.Fatalf("control: %s with no token = data %v, err %v, want data", c.name, data, err)
		}
		for kind, tok := range tokens {
			data, err := c.call(noteRequestToken(ctx, tok))
			var se huma.StatusError
			if !errors.As(err, &se) || se.GetStatus() != http.StatusForbidden {
				t.Errorf("%s token, %s = %v, want 403", kind, c.name, err)
				continue
			}
			if want := tokenArticle(tok) + " " + c.refusal; se.Error() != want {
				t.Errorf("%s token, %s: refusal %q, want %q", kind, c.name, se.Error(), want)
			}
			if data {
				t.Errorf("%s token, %s returned data with its refusal", kind, c.name)
			}
		}
	}
	if err := refuseToken(ctx, "x"); err != nil {
		t.Errorf("refuseToken for no token = %v, want nil", err)
	}
}
