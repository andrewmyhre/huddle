package server

import (
	"context"
	"errors"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The step editor's name lists (IMM-3107). A Workflow Manager writes steps
// that name a skill or a profile but holds neither OrganizationSkills: Read
// nor OrganizationProfiles: Read, so the editor could not offer the names.
// This is a names-only read for the roles that write workflow steps. It
// returns nothing but the names: no id, description, bundle, model or tool.

// stepOptionStore reads the names a step may use: the organization's own and
// the install's, which apply in every organization.
type stepOptionStore interface {
	SkillNames(ctx context.Context, org pgtype.UUID) ([]string, error)
	ProfileNames(ctx context.Context, org pgtype.UUID) ([]string, error)
}

type pgStepOptionStore struct{ *sqlc.Queries }

func (s pgStepOptionStore) SkillNames(ctx context.Context, org pgtype.UUID) ([]string, error) {
	var names []string
	for _, o := range []pgtype.UUID{org, {}} { // the organization, then the install
		rows, err := s.Queries.ListSkillsInRealm(ctx, sqlc.ListSkillsInRealmParams{OrganizationID: o})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			names = append(names, r.Name)
		}
	}
	return names, nil
}

func (s pgStepOptionStore) ProfileNames(ctx context.Context, org pgtype.UUID) ([]string, error) {
	var names []string
	for _, o := range []pgtype.UUID{org, {}} {
		rows, err := s.Queries.ListProfilesInRealm(ctx, sqlc.ListProfilesInRealmParams{OrganizationID: o})
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			names = append(names, r.Name)
		}
	}
	return names, nil
}

// StepOptionsInput is the path of GET .../workflow-step-options.
type StepOptionsInput struct {
	OrgID string `path:"orgID" doc:"The organization's id."`
}

// StepOptionName is one name and nothing else.
type StepOptionName struct {
	Name string `json:"name" doc:"The skill's or profile's name."`
}

// StepOptionsOutput is the names a step's Skill and Profile fields offer.
type StepOptionsOutput struct {
	Body struct {
		Skills   []StepOptionName `json:"skills" doc:"The names of the organization's skills and the install's, sorted, each once."`
		Profiles []StepOptionName `json:"profiles" doc:"The names of the organization's profiles and the install's, sorted, each once."`
	}
}

// Options is GET /orgs/{orgID}/workflow-step-options.
func (a *WorkflowStepAPI) Options(ctx context.Context, in *StepOptionsInput) (*StepOptionsOutput, error) {
	if err := refuseToken(ctx, "read workflow step options"); err != nil {
		return nil, err
	}
	org, err := parseUUID(in.OrgID)
	if err != nil || !org.Valid || uuidString(org) == db.InstallOrganizationID {
		return nil, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, org); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchOrganization()
	} else if err != nil {
		return nil, a.internal(ctx, "read organization", err)
	}
	skills, err := a.options.SkillNames(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list skill names", err)
	}
	profiles, err := a.options.ProfileNames(ctx, org)
	if err != nil {
		return nil, a.internal(ctx, "list profile names", err)
	}
	out := &StepOptionsOutput{}
	out.Body.Skills, out.Body.Profiles = optionNames(skills), optionNames(profiles)
	return out, nil
}

// optionNames sorts and de-duplicates the names.
func optionNames(in []string) []StepOptionName {
	sort.Strings(in)
	out := make([]StepOptionName, 0, len(in))
	for i, n := range in {
		if i > 0 && n == in[i-1] {
			continue
		}
		out = append(out, StepOptionName{Name: n})
	}
	return out
}
