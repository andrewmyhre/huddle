package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2749: the allow_personal_mcp switches. The SQL is exercised against
// Postgres in personalmcpswitches_db_test.go.

func tri(v *bool) pgtype.Bool {
	if v == nil {
		return pgtype.Bool{}
	}
	return pgtype.Bool{Bool: *v, Valid: true}
}

func boolPtr(b bool) *bool { return &b }

// TestPersonalMCPSwitchMatrix is the narrower-wins table: both switches, each
// explicit or defaulted, in a team and in a personal organization. Kills (each
// by the mutant that breaks only its row's term): ignoring the organization's
// switch (assertion on the "org off" rows), ignoring the project's (assertion
// on the "project off" rows), OR instead of AND (assertion on the mixed rows),
// and the default taken as always off or always on (assertion on the
// "no choice" rows of one kind).
func TestPersonalMCPSwitchMatrix(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		personal bool
		org, prj *bool
		want     bool
	}{
		{"team, no choice", false, nil, nil, false},
		{"personal, no choice", true, nil, nil, true},
		{"team, both on", false, boolPtr(true), boolPtr(true), true},
		{"team, org on, project default", false, boolPtr(true), nil, false},
		{"team, org default, project on", false, nil, boolPtr(true), false},
		{"team, org on, project off", false, boolPtr(true), boolPtr(false), false},
		{"team, org off, project on", false, boolPtr(false), boolPtr(true), false},
		{"personal, org off", true, boolPtr(false), nil, false},
		{"personal, project off", true, nil, boolPtr(false), false},
		{"personal, org off, project on", true, boolPtr(false), boolPtr(true), false},
		{"personal, org on, project off", true, boolPtr(true), boolPtr(false), false},
		{"personal, both on", true, boolPtr(true), boolPtr(true), true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newConvAPIRig(t, nil)
			project := mustUUID(t, "00000000-0000-4000-8000-0000000000b1")
			rig.db.personalSwitches = map[pgtype.UUID]sqlc.GetProjectPersonalMCPSwitchesRow{
				project: {IsPersonal: c.personal, OrganizationExplicit: tri(c.org), ProjectExplicit: tri(c.prj)},
			}
			if got := rig.api.personalMCPAllowed(t.Context(), project); got != c.want {
				t.Errorf("allowed = %v, want %v", got, c.want)
			}
			// The route's answer agrees with the launch's.
			if got := projectSwitchAnswer(rig.db.personalSwitches[project]).Body.Effective; got != c.want {
				t.Errorf("effective = %v, want %v", got, c.want)
			}
		})
	}
}

// TestPersonalMCPNamesHonoursTheSwitches: the launch attaches personal servers
// only when the switches allow, and says nothing when they do not. Kills:
// dropping the gate attaches in a team project (assertion), a failed read
// treated as a yes attaches (assertion), and the gate placed after the notice
// code leaves a "detached" notice behind (assertion on notices).
func TestPersonalMCPNamesHonoursTheSwitches(t *testing.T) {
	t.Parallel()
	project := mustUUID(t, "00000000-0000-4000-8000-0000000000b1")
	l := mcpLaunch{starter: alice}
	both := []string{"my_gmail", "my_notes"}
	for _, c := range []struct {
		name string
		row  sqlc.GetProjectPersonalMCPSwitchesRow
		fail bool
		want []string
	}{
		{"a team project, no choice", sqlc.GetProjectPersonalMCPSwitchesRow{}, false, nil},
		{"a personal project", sqlc.GetProjectPersonalMCPSwitchesRow{IsPersonal: true}, false, both},
		{"a team project both allow", sqlc.GetProjectPersonalMCPSwitchesRow{OrganizationExplicit: tri(boolPtr(true)), ProjectExplicit: tri(boolPtr(true))}, false, both},
		{"the project turned it off", sqlc.GetProjectPersonalMCPSwitchesRow{IsPersonal: true, ProjectExplicit: tri(boolPtr(false))}, false, nil},
		{"the organization turned it off", sqlc.GetProjectPersonalMCPSwitchesRow{IsPersonal: true, OrganizationExplicit: tri(boolPtr(false))}, false, nil},
		{"the read failed", sqlc.GetProjectPersonalMCPSwitchesRow{IsPersonal: true}, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newConvAPIRig(t, nil)
			withPersonal(rig.api, newPersonalSource())
			rig.db.personalSwitches = map[pgtype.UUID]sqlc.GetProjectPersonalMCPSwitchesRow{project: c.row}
			rig.db.failSwitches = c.fail
			got, ns := rig.api.personalMCPNames(t.Context(), project, l)
			if !slices.Equal(got, c.want) {
				t.Errorf("names = %v, want %v", got, c.want)
			}
			if c.want == nil && ns != nil {
				t.Errorf("notices = %q, want none: a switch that is off says nothing", notices(ns))
			}
			// The shared servers are the project's own and stay either way.
			all, _, _, err := rig.api.launchMCPNames(t.Context(), project, l)
			if err != nil || !slices.Equal(all, append([]string{"docs"}, c.want...)) {
				t.Errorf("launch names = %v, err = %v, want docs plus %v", all, err, c.want)
			}
		})
	}
}

// switchStore is the routes' store over maps.
type switchStore struct {
	exists            bool
	personal          bool
	org, prj          pgtype.Bool
	orgSet, prjSet    []sqlc.SetOrganizationPersonalMCPSwitchParams
	prjSets           []sqlc.SetProjectPersonalMCPSwitchParams
	readErr, writeErr error
	missing           bool
}

func (s *switchStore) GetOrganizationPersonalMCPSwitch(context.Context, pgtype.UUID) (sqlc.GetOrganizationPersonalMCPSwitchRow, error) {
	if s.readErr != nil {
		return sqlc.GetOrganizationPersonalMCPSwitchRow{}, s.readErr
	}
	if s.missing {
		return sqlc.GetOrganizationPersonalMCPSwitchRow{}, pgx.ErrNoRows
	}
	return sqlc.GetOrganizationPersonalMCPSwitchRow{IsPersonal: s.personal, Explicit: s.org}, nil
}

func (s *switchStore) GetProjectPersonalMCPSwitches(context.Context, pgtype.UUID) (sqlc.GetProjectPersonalMCPSwitchesRow, error) {
	if s.readErr != nil {
		return sqlc.GetProjectPersonalMCPSwitchesRow{}, s.readErr
	}
	if s.missing {
		return sqlc.GetProjectPersonalMCPSwitchesRow{}, pgx.ErrNoRows
	}
	return sqlc.GetProjectPersonalMCPSwitchesRow{IsPersonal: s.personal, OrganizationExplicit: s.org, ProjectExplicit: s.prj}, nil
}

func (s *switchStore) SetOrganizationPersonalMCPSwitch(_ context.Context, a sqlc.SetOrganizationPersonalMCPSwitchParams) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.orgSet = append(s.orgSet, a)
	return nil
}

func (s *switchStore) SetProjectPersonalMCPSwitch(_ context.Context, a sqlc.SetProjectPersonalMCPSwitchParams) error {
	if s.writeErr != nil {
		return s.writeErr
	}
	s.prjSets = append(s.prjSets, a)
	return nil
}

const switchOrg = "00000000-0000-4000-8000-0000000000c1"

func signedInSwitch(ctx context.Context) context.Context {
	return noteRequestSession(ctx, &Session{UserID: "alice"})
}

// TestPersonalMCPSwitchRoutes: the handlers' answers, refusals and writes.
// Kills: no signed-in check on either setter (assertion: a nil error), a write
// before the existence read (assertion on writes of a missing org), the answer
// not reflecting the write (assertion on Allow and Explicit), the actor not
// stored (assertion on UpdatedBy).
func TestPersonalMCPSwitchRoutes(t *testing.T) {
	t.Parallel()
	api := func(s *switchStore) *PersonalMCPSwitchAPI { return &PersonalMCPSwitchAPI{store: s, log: zap.NewNop()} }

	t.Run("organization read, team default", func(t *testing.T) {
		t.Parallel()
		out, err := api(&switchStore{}).GetOrganization(t.Context(), &OrganizationPersonalMCPInput{OrgID: switchOrg})
		if err != nil || out.Body.Allow || out.Body.Default || out.Body.Explicit {
			t.Errorf("out = %+v, err = %v, want off, default off, not explicit", out, err)
		}
	})
	t.Run("organization read, personal default", func(t *testing.T) {
		t.Parallel()
		out, err := api(&switchStore{personal: true}).GetOrganization(t.Context(), &OrganizationPersonalMCPInput{OrgID: switchOrg})
		if err != nil || !out.Body.Allow || !out.Body.Default || out.Body.Explicit {
			t.Errorf("out = %+v, err = %v, want on, default on, not explicit", out, err)
		}
	})
	t.Run("organization set", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{}
		in := &SetOrganizationPersonalMCPInput{OrgID: switchOrg}
		in.Body.Allow = true
		out, err := api(s).SetOrganization(signedInSwitch(t.Context()), in)
		if err != nil || !out.Body.Allow || !out.Body.Explicit || out.Body.Default {
			t.Errorf("out = %+v, err = %v", out, err)
		}
		if len(s.orgSet) != 1 || !s.orgSet[0].AllowPersonalMcp || s.orgSet[0].UpdatedBy != "alice" {
			t.Errorf("writes = %+v", s.orgSet)
		}
	})
	t.Run("organization set false in a personal one is explicit off", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{personal: true}
		in := &SetOrganizationPersonalMCPInput{OrgID: switchOrg}
		out, err := api(s).SetOrganization(signedInSwitch(t.Context()), in)
		if err != nil || out.Body.Allow || !out.Body.Explicit || !out.Body.Default {
			t.Errorf("out = %+v, err = %v", out, err)
		}
	})
	t.Run("project read and set", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{org: tri(boolPtr(true))}
		out, err := api(s).GetProject(t.Context(), &ProjectPersonalMCPInput{ProjectID: switchOrg})
		if err != nil || out.Body.Allow || !out.Body.OrganizationAllow || out.Body.Effective {
			t.Errorf("read = %+v, err = %v", out, err)
		}
		in := &SetProjectPersonalMCPInput{ProjectID: switchOrg}
		in.Body.Allow = true
		out, err = api(s).SetProject(signedInSwitch(t.Context()), in)
		if err != nil || !out.Body.Allow || !out.Body.Explicit || !out.Body.Effective {
			t.Errorf("set = %+v, err = %v", out, err)
		}
		if len(s.prjSets) != 1 || !s.prjSets[0].AllowPersonalMcp || s.prjSets[0].UpdatedBy != "alice" {
			t.Errorf("writes = %+v", s.prjSets)
		}
	})
	t.Run("the organization off keeps a project that is on ineffective", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{org: tri(boolPtr(false))}
		in := &SetProjectPersonalMCPInput{ProjectID: switchOrg}
		in.Body.Allow = true
		out, err := api(s).SetProject(signedInSwitch(t.Context()), in)
		if err != nil || !out.Body.Allow || out.Body.OrganizationAllow || out.Body.Effective {
			t.Errorf("out = %+v, err = %v", out, err)
		}
	})
	t.Run("not signed in", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{}
		if _, err := api(s).SetOrganization(t.Context(), &SetOrganizationPersonalMCPInput{OrgID: switchOrg}); err == nil {
			t.Error("organization set without a session succeeded")
		}
		if _, err := api(s).SetProject(t.Context(), &SetProjectPersonalMCPInput{ProjectID: switchOrg}); err == nil {
			t.Error("project set without a session succeeded")
		}
		if len(s.orgSet)+len(s.prjSets) != 0 {
			t.Errorf("writes = %+v %+v", s.orgSet, s.prjSets)
		}
	})
	t.Run("a bearer token is refused", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{}
		bearer := context.WithValue(signedInSwitch(t.Context()), bearerKey{}, true)
		in := &SetOrganizationPersonalMCPInput{OrgID: switchOrg}
		in.Body.Allow = true
		if _, err := api(s).SetOrganization(bearer, in); err == nil || !strings.Contains(err.Error(), "signed-in") {
			t.Errorf("organization set by a bearer caller err = %v, want the signed-in refusal", err)
		}
		pin := &SetProjectPersonalMCPInput{ProjectID: switchOrg}
		pin.Body.Allow = true
		if _, err := api(s).SetProject(bearer, pin); err == nil || !strings.Contains(err.Error(), "signed-in") {
			t.Errorf("project set by a bearer caller err = %v, want the signed-in refusal", err)
		}
		if len(s.orgSet)+len(s.prjSets) != 0 {
			t.Errorf("writes = %+v %+v", s.orgSet, s.prjSets)
		}
	})
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		s := &switchStore{missing: true}
		a := api(s)
		ctx := signedInSwitch(t.Context())
		if _, err := a.GetOrganization(ctx, &OrganizationPersonalMCPInput{OrgID: switchOrg}); err == nil {
			t.Error("get of a missing organization succeeded")
		}
		if _, err := a.SetOrganization(ctx, &SetOrganizationPersonalMCPInput{OrgID: switchOrg}); err == nil {
			t.Error("set of a missing organization succeeded")
		}
		if _, err := a.GetProject(ctx, &ProjectPersonalMCPInput{ProjectID: switchOrg}); err == nil {
			t.Error("get of a missing project succeeded")
		}
		if _, err := a.SetProject(ctx, &SetProjectPersonalMCPInput{ProjectID: switchOrg}); err == nil {
			t.Error("set of a missing project succeeded")
		}
		if len(s.orgSet)+len(s.prjSets) != 0 {
			t.Error("a write was made for a missing row")
		}
	})
	t.Run("bad ids", func(t *testing.T) {
		t.Parallel()
		a := api(&switchStore{})
		ctx := signedInSwitch(t.Context())
		if _, err := a.GetOrganization(ctx, &OrganizationPersonalMCPInput{OrgID: "not-an-id"}); err == nil {
			t.Error("bad org id accepted by get")
		}
		if _, err := a.SetOrganization(ctx, &SetOrganizationPersonalMCPInput{OrgID: "not-an-id"}); err == nil {
			t.Error("bad org id accepted by set")
		}
		if _, err := a.GetProject(ctx, &ProjectPersonalMCPInput{ProjectID: "x"}); err == nil {
			t.Error("bad project id accepted by get")
		}
		if _, err := a.SetProject(ctx, &SetProjectPersonalMCPInput{ProjectID: "x"}); err == nil {
			t.Error("bad project id accepted by set")
		}
	})
	t.Run("store failures are 500s", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("db down")
		ctx := signedInSwitch(t.Context())
		for _, s := range []*switchStore{{readErr: boom}, {writeErr: boom}} {
			a := api(s)
			if _, err := a.GetOrganization(ctx, &OrganizationPersonalMCPInput{OrgID: switchOrg}); s.readErr != nil && err == nil {
				t.Error("org get read failure hidden")
			}
			if _, err := a.SetOrganization(ctx, &SetOrganizationPersonalMCPInput{OrgID: switchOrg}); err == nil {
				t.Error("org set failure hidden")
			}
			if _, err := a.GetProject(ctx, &ProjectPersonalMCPInput{ProjectID: switchOrg}); s.readErr != nil && err == nil {
				t.Error("project get read failure hidden")
			}
			if _, err := a.SetProject(ctx, &SetProjectPersonalMCPInput{ProjectID: switchOrg}); err == nil {
				t.Error("project set failure hidden")
			}
		}
	})
}
