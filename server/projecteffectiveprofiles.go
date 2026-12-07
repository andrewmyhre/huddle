package server

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A project's effective profiles and its switch-off of an inherited one
// (IMM-2891, as projecteffectiveskills.go). Read is ProjectProfiles: Read (every
// member); switching a profile off or on is ProjectProfiles: Patch (a Project
// Manager).

const (
	// ProjectEffectiveProfilesPath lists (GET) a project's effective profiles.
	ProjectEffectiveProfilesPath = ProjectPath + "/effective-profiles"
	// ProjectProfileOverridePath is PUT (switch the inherited profile off for
	// the project) and DELETE (switch it back on).
	ProjectProfileOverridePath = ProjectEffectiveProfilesPath + "/{profileID}/override"
)

// EffectiveProfile is one profile of a project's effective set.
type EffectiveProfile struct {
	Profile
	SwitchedOff bool `json:"switched_off" doc:"The project switched this inherited profile off. Always false for the project's own profiles. A switched-off profile still holds its name: it does not uncover a profile of the same name at a wider tier."`
}

func effectiveProfileOut(e sqlc.ListEffectiveProfilesRow) EffectiveProfile {
	return EffectiveProfile{
		Profile: Profile{
			ID: uuidString(e.ID), Name: e.Name, Description: e.Description, Tier: e.Tier,
			ProviderID: optUUID(e.ProviderID), Model: optText(e.Model), AllowedTools: optTools(e.AllowedTools), SystemPrompt: e.SystemPrompt,
			MemoryLimit: e.MemoryLimit.String, MemoryRequest: e.MemoryRequest.String, CPULimit: e.CpuLimit.String,
			CreatedBy: e.CreatedBy, UpdatedBy: e.UpdatedBy, CreatedAt: e.CreatedAt.Time, UpdatedAt: e.UpdatedAt.Time,
		},
		SwitchedOff: e.SwitchedOff,
	}
}

// ProjectEffectiveProfilesOutput is the answer of GET .../effective-profiles.
type ProjectEffectiveProfilesOutput struct {
	Body struct {
		Profiles []EffectiveProfile `json:"profiles" nullable:"false" doc:"The project's effective profiles by name: its own, its organization's and the install's, one per name, switched-off ones included and flagged."`
	}
}

// ProjectProfileOverrideOutput is the profile as the effective list now shows it.
type ProjectProfileOverrideOutput struct {
	Body struct {
		Profile EffectiveProfile `json:"profile"`
	}
}

// ListEffective is GET /api/v1/projects/{projectID}/effective-profiles.
func (a *ProfileAPI) ListEffective(ctx context.Context, in *ProjectProfilesInput) (*ProjectEffectiveProfilesOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	eff, err := a.store.Effective(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list the project's profiles", err)
	}
	out := &ProjectEffectiveProfilesOutput{}
	out.Body.Profiles = make([]EffectiveProfile, 0, len(eff))
	for _, e := range eff {
		out.Body.Profiles = append(out.Body.Profiles, effectiveProfileOut(e))
	}
	return out, nil
}

// PutOverride is PUT .../effective-profiles/{profileID}/override: switch the
// inherited profile off for the project. Idempotent.
func (a *ProfileAPI) PutOverride(ctx context.Context, in *ProjectProfileInput) (*ProjectProfileOverrideOutput, error) {
	return a.setOverride(ctx, in, true)
}

// DeleteOverride is DELETE .../override: switch it back on. Idempotent.
func (a *ProfileAPI) DeleteOverride(ctx context.Context, in *ProjectProfileInput) (*ProjectProfileOverrideOutput, error) {
	return a.setOverride(ctx, in, false)
}

func (a *ProfileAPI) setOverride(ctx context.Context, in *ProjectProfileInput, off bool) (*ProjectProfileOverrideOutput, error) {
	actor, err := profileActor(ctx, "change a project's profiles")
	if err != nil {
		return nil, err
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var profile pgtype.UUID
	if err := profile.Scan(in.ProfileID); err != nil || !profile.Valid {
		return nil, errNoSuchProfile()
	}
	if off {
		err = a.store.SwitchOff(ctx, project, profile, actor)
	} else {
		err = a.store.SwitchOn(ctx, project, profile, actor)
	}
	if errors.Is(err, errProfileNotInherited) {
		return nil, errNoSuchProfile()
	}
	if err != nil {
		return nil, a.internal(ctx, "change the project's profile switch", err)
	}
	eff, err := a.store.Effective(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "read the project's profiles", err)
	}
	for _, e := range eff {
		if e.ID == profile {
			out := &ProjectProfileOverrideOutput{}
			out.Body.Profile = effectiveProfileOut(e)
			return out, nil
		}
	}
	return nil, errNoSuchProfile()
}
