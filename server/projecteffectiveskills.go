package server

import (
	"context"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/skills"
)

// A project's effective skills and its switch-off of an inherited one
// (IMM-2878, epic IMM-2875; docs/skills.md, Inheritance). This file holds only
// these routes, apart from the routes that upload and manage a tier's own
// skills (IMM-2877), so the two can merge without touching each other.
//
// Read is ProjectSkills: Read in the project (every member). Switching a skill off or
// on is ProjectSkills: Patch in the project (a Project Manager), like enabling an MCP
// server's project override: it changes what every member's sessions get. No
// route here returns a bundle.

const (
	// ProjectEffectiveSkillsPath lists (GET) a project's effective skills.
	ProjectEffectiveSkillsPath = ProjectPath + "/effective-skills"
	// ProjectSkillOverridePath is PUT (switch the inherited skill off for the
	// project) and DELETE (switch it back on).
	// ProjectEffectiveSkillBundlePath is GET: the bundle of one skill of the
	// project's effective set, whatever its tier.
	ProjectEffectiveSkillBundlePath = ProjectEffectiveSkillsPath + "/{skillID}/bundle"
	ProjectSkillOverridePath        = ProjectEffectiveSkillsPath + "/{skillID}/override"
)

// EffectiveSkills is what the routes need of the resolver (skills.Resolver).
type EffectiveSkills interface {
	Effective(ctx context.Context, project pgtype.UUID) ([]skills.Effective, error)
	SwitchOff(ctx context.Context, project, skill pgtype.UUID, by string) error
	SwitchOn(ctx context.Context, project, skill pgtype.UUID, by string) error
	BundleFor(ctx context.Context, project, skill pgtype.UUID) (string, skills.Fetched, error)
}

// ProjectEffectiveSkillAPI serves the routes.
type ProjectEffectiveSkillAPI struct {
	res EffectiveSkills
	log *zap.Logger
}

// NewProjectEffectiveSkillAPI returns the handlers over res.
func NewProjectEffectiveSkillAPI(res EffectiveSkills, log *zap.Logger) *ProjectEffectiveSkillAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &ProjectEffectiveSkillAPI{res: res, log: log.With(zap.String("scope", logging.ScopeAPI))}
}

// EffectiveSkill is one skill of a project's effective set.
type EffectiveSkill struct {
	ID          string    `json:"id" format:"uuid" doc:"The skill's id."`
	Name        string    `json:"name" doc:"The skill's name, from its SKILL.md. Unique in the effective set: the narrowest tier wins a name."`
	Description string    `json:"description" doc:"From its SKILL.md."`
	Tier        string    `json:"tier" enum:"project,organization,install" doc:"Where the skill lives. A project's sessions get the project's own skill over the organization's, and the organization's over the install's, of one name."`
	FileCount   int32     `json:"file_count" doc:"Files in the bundle."`
	SizeBytes   int64     `json:"size_bytes" doc:"Total uncompressed bytes of the files."`
	SHA256      string    `json:"sha256" doc:"Lower-case hex digest of the bundle's content: the digest a session's launch lists, so a client can tell whether a session has the current bundle."`
	UpdatedAt   time.Time `json:"updated_at" doc:"When the bundle was last uploaded."`
	SwitchedOff bool      `json:"switched_off" doc:"The project switched this inherited skill off: sessions launched from now on do not get it. Always false for the project's own skills. A switched-off skill still holds its name: it does not uncover a skill of the same name at a wider tier."`
}

// ProjectEffectiveSkillsInput is the request of GET .../effective-skills.
type ProjectEffectiveSkillsInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// ProjectEffectiveSkillsOutput is its answer.
type ProjectEffectiveSkillsOutput struct {
	Body struct {
		Skills []EffectiveSkill `json:"skills" nullable:"false" doc:"The project's effective skills by name: its own, its organization's and the install's, one per name, switched-off ones included and flagged."`
	}
}

// ProjectSkillOverrideInput is the request of PUT and DELETE .../override.
type ProjectSkillOverrideInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SkillID   string `path:"skillID" format:"uuid" doc:"The skill's id."`
}

// ProjectSkillOverrideOutput is their answer: the skill as the effective list
// now shows it.
type ProjectSkillOverrideOutput struct {
	Body struct {
		Skill EffectiveSkill `json:"skill"`
	}
}

func effectiveSkillOut(e skills.Effective) EffectiveSkill {
	return EffectiveSkill{
		ID: uuidString(e.ID), Name: e.Name, Description: e.Description, Tier: e.Tier, FileCount: e.FileCount,
		SizeBytes: e.SizeBytes, SHA256: hex.EncodeToString(e.SHA256), UpdatedAt: e.UpdatedAt.Time, SwitchedOff: e.SwitchedOff,
	}
}

func (a *ProjectEffectiveSkillAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the skill store failed; try again")
}

// List is GET /api/v1/projects/{projectID}/effective-skills.
func (a *ProjectEffectiveSkillAPI) List(ctx context.Context, in *ProjectEffectiveSkillsInput) (*ProjectEffectiveSkillsOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	eff, err := a.res.Effective(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list the project's skills", err)
	}
	out := &ProjectEffectiveSkillsOutput{}
	out.Body.Skills = make([]EffectiveSkill, 0, len(eff))
	for _, e := range eff {
		out.Body.Skills = append(out.Body.Skills, effectiveSkillOut(e))
	}
	return out, nil
}

// PutOverride is PUT .../effective-skills/{skillID}/override: switch the
// inherited skill off for the project. Idempotent.
func (a *ProjectEffectiveSkillAPI) PutOverride(ctx context.Context, in *ProjectSkillOverrideInput) (*ProjectSkillOverrideOutput, error) {
	return a.set(ctx, in, true)
}

// DeleteOverride is DELETE .../override: switch it back on. Idempotent.
func (a *ProjectEffectiveSkillAPI) DeleteOverride(ctx context.Context, in *ProjectSkillOverrideInput) (*ProjectSkillOverrideOutput, error) {
	return a.set(ctx, in, false)
}

func (a *ProjectEffectiveSkillAPI) set(ctx context.Context, in *ProjectSkillOverrideInput, off bool) (*ProjectSkillOverrideOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, huma.Error403Forbidden("only a signed-in user can change a project's skills")
	}
	return a.setBy(ctx, in, off, s.UserID)
}

// setBy is set for the signed-in user by.
func (a *ProjectEffectiveSkillAPI) setBy(ctx context.Context, in *ProjectSkillOverrideInput, off bool, by string) (*ProjectSkillOverrideOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var skill pgtype.UUID
	if err := skill.Scan(in.SkillID); err != nil || !skill.Valid {
		return nil, errNoSuchSkill()
	}
	if off {
		err = a.res.SwitchOff(ctx, project, skill, by)
	} else {
		err = a.res.SwitchOn(ctx, project, skill, by)
	}
	if errors.Is(err, skills.ErrNotInherited) {
		return nil, errNoSuchSkill()
	}
	if err != nil {
		return nil, a.internal(ctx, "change the project's skill switch", err)
	}
	eff, err := a.res.Effective(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "read the project's skills", err)
	}
	for _, e := range eff {
		if e.ID == skill {
			out := &ProjectSkillOverrideOutput{}
			out.Body.Skill = effectiveSkillOut(e)
			return out, nil
		}
	}
	return nil, errNoSuchSkill()
}

// ProjectEffectiveSkillBundleInput is the request of GET .../bundle.
type ProjectEffectiveSkillBundleInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	SkillID   string `path:"skillID" format:"uuid" doc:"The skill's id."`
}

// ProjectEffectiveSkillBundleOutput is the zip, as an attachment that a
// browser must not sniff into anything else.
type ProjectEffectiveSkillBundleOutput struct {
	ContentType         string `header:"Content-Type"`
	ContentDisposition  string `header:"Content-Disposition"`
	ContentLength       string `header:"Content-Length"`
	XContentTypeOptions string `header:"X-Content-Type-Options"`
	Body                []byte
}

// Bundle is GET .../effective-skills/{skillID}/bundle. A member cannot reach
// the organization's or the install's own download routes, so this is how one
// reads what the project's sessions get. Only a skill of the effective set,
// not switched off: any other id is 404, whatever tier it is at.
func (a *ProjectEffectiveSkillAPI) Bundle(ctx context.Context, in *ProjectEffectiveSkillBundleInput) (*ProjectEffectiveSkillBundleOutput, error) {
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var skill pgtype.UUID
	if err := skill.Scan(in.SkillID); err != nil || !skill.Valid {
		return nil, errNoSuchSkill()
	}
	name, f, err := a.res.BundleFor(ctx, project, skill)
	if errors.Is(err, skills.ErrNotFound) {
		return nil, errNoSuchSkill()
	}
	if err != nil {
		return nil, a.internal(ctx, "read the skill bundle", err)
	}
	return &ProjectEffectiveSkillBundleOutput{ContentType: "application/zip", ContentDisposition: `attachment; filename="` + name + `.zip"`,
		ContentLength: strconv.Itoa(len(f.Bundle)), XContentTypeOptions: "nosniff", Body: f.Bundle}, nil
}
