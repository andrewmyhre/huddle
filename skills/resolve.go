package skills

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Inheritance and the project's switch-off (IMM-2878).
//
// A project's effective skills are its own, its organization's and the
// install's. When two tiers hold a skill of one name, the narrowest tier
// wins: project, then organization, then install. A project may switch off a
// skill it inherits (never its own: it deletes that one).
//
// The rule for a switch-off that meets a name clash, chosen and tested here:
// the winner is picked first and the switch-offs are applied to the winner
// afterwards. So switching off the organization's "pdf" leaves the project
// with NO "pdf", and does not uncover the install's "pdf" beneath it. The
// alternative (filter, then pick) would let a switch-off silently change which
// skill a name means, and a project that switched a skill off meant that
// name, not "give me the next tier's". To use the install's one the project
// can add its own skill of the name, or the organization can delete theirs.
// A skill that is shadowed by a nearer tier cannot be switched off (it is not
// in the effective set), and a switch-off stored for a skill that later
// becomes shadowed simply waits: it applies again if the shadow goes.

// Tiers of a skill, narrowest first.
const (
	TierProject      = "project"
	TierOrganization = "organization"
	TierInstall      = "install"
)

// ErrNotInherited means the skill is not one the project inherits: it does
// not exist, belongs to another organization, is the project's own, or is
// shadowed by a nearer tier of the same name.
var ErrNotInherited = errors.New("the project does not inherit that skill")

// Effective is one skill of a project's effective set.
type Effective struct {
	ID          pgtype.UUID
	Name        string
	Description string
	Tier        string
	FileCount   int32
	SizeBytes   int64
	SHA256      []byte
	UpdatedAt   pgtype.Timestamptz
	// SwitchedOff is true when the project switched this inherited skill off;
	// it is then not launched.
	SwitchedOff bool
}

// Launched is one entry of the launch config's skill list (HUDDLE_SKILLS):
// what the harness needs to ask for a bundle and to tell whether the one it
// has is the one listed. Never the bytes.
type Launched struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// EnvValue is the HUDDLE_SKILLS value: a JSON array of Launched, "" for none
// (the variable is then not set).
func EnvValue(set []Launched) string {
	if len(set) == 0 {
		return ""
	}
	b, err := json.Marshal(set)
	if err != nil {
		return ""
	}
	return string(b)
}

// Resolver resolves a project's effective skills.
type Resolver struct {
	pool *pgxpool.Pool
}

// NewResolver returns a Resolver over pool.
func NewResolver(pool *pgxpool.Pool) *Resolver { return &Resolver{pool: pool} }

// Effective is the project's effective skills by name, switched-off ones
// included and flagged. An unknown project has none.
func (r *Resolver) Effective(ctx context.Context, project pgtype.UUID) ([]Effective, error) {
	rows, err := sqlc.New(r.pool).ListEffectiveSkills(ctx, project)
	if err != nil {
		return nil, err
	}
	out := make([]Effective, 0, len(rows))
	for _, x := range rows {
		out = append(out, Effective{
			ID: x.ID, Name: x.Name, Description: x.Description, Tier: x.Tier, FileCount: x.FileCount,
			SizeBytes: x.SizeBytes, SHA256: x.Sha256, UpdatedAt: x.UpdatedAt, SwitchedOff: x.SwitchedOff,
		})
	}
	return out, nil
}

// Launch is the set a session of the project launches with: the effective
// skills the project has not switched off, by name.
func (r *Resolver) Launch(ctx context.Context, project pgtype.UUID) ([]Launched, error) {
	eff, err := r.Effective(ctx, project)
	if err != nil {
		return nil, err
	}
	return LaunchOf(eff), nil
}

// LaunchOf is the launch list of an effective set.
func LaunchOf(eff []Effective) []Launched {
	var out []Launched
	for _, e := range eff {
		if e.SwitchedOff {
			continue
		}
		out = append(out, Launched{ID: uuidString(e.ID), Name: e.Name, SHA256: hex.EncodeToString(e.SHA256)})
	}
	return out
}

// SwitchOff stores the project's choice not to use skill and, when that
// changed anything, writes the project audit event (kind skill, action
// disable, the skill's name as subject) in the same transaction. Idempotent.
// ErrNotInherited unless skill is in the project's effective set at the
// organization or install tier.
func (r *Resolver) SwitchOff(ctx context.Context, project, skill pgtype.UUID, by string) error {
	e, err := r.inherited(ctx, project, skill)
	if err != nil {
		return err
	}
	return r.change(ctx, project, e.Name, by, "disable", func(q *sqlc.Queries) (int64, error) {
		n, err := q.PutSkillOverride(ctx, sqlc.PutSkillOverrideParams{ProjectID: project, SkillID: skill, CreatedBy: by})
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23514" {
			return 0, ErrNotInherited
		}
		return n, err
	})
}

// SwitchOn removes the project's choice, audited as action enable when one
// was stored. Idempotent. ErrNotInherited under the same rule as SwitchOff.
func (r *Resolver) SwitchOn(ctx context.Context, project, skill pgtype.UUID, by string) error {
	e, err := r.inherited(ctx, project, skill)
	if err != nil {
		return err
	}
	return r.change(ctx, project, e.Name, by, "enable", func(q *sqlc.Queries) (int64, error) {
		return q.DeleteSkillOverride(ctx, sqlc.DeleteSkillOverrideParams{ProjectID: project, SkillID: skill})
	})
}

// change runs write and, if it changed a row, the audit event, in one
// transaction: a change that is not audited is rolled back.
func (r *Resolver) change(ctx context.Context, project pgtype.UUID, name, by, action string, write func(q *sqlc.Queries) (int64, error)) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	q := sqlc.New(tx)
	n, err := write(q)
	if err != nil {
		return err
	}
	if n > 0 {
		id, err := newID()
		if err != nil {
			return err
		}
		if err := q.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: by, Kind: "skill", Action: action, Subject: name}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func newID() (pgtype.UUID, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return pgtype.UUID{}, err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return pgtype.UUID{Bytes: b, Valid: true}, nil
}

func (r *Resolver) inherited(ctx context.Context, project, skill pgtype.UUID) (Effective, error) {
	eff, err := r.Effective(ctx, project)
	if err != nil {
		return Effective{}, err
	}
	for _, e := range eff {
		if e.ID == skill && e.Tier != TierProject {
			return e, nil
		}
	}
	return Effective{}, ErrNotInherited
}

// BundleFor is the current bundle of skill if it is in the project's
// effective set and not switched off: the project's own, or inherited from its
// organization or the install and not hidden by a nearer tier. ErrNotFound
// otherwise (another organization's, switched off, hidden, unknown), so a
// member can read exactly what the project's sessions get, whatever the tier
// routes' own permissions are.
func (r *Resolver) BundleFor(ctx context.Context, project, skill pgtype.UUID) (string, Fetched, error) {
	eff, err := r.Effective(ctx, project)
	if err != nil {
		return "", Fetched{}, err
	}
	for _, e := range eff {
		if e.ID == skill && !e.SwitchedOff {
			f, err := r.Fetch(ctx, skill)
			return e.Name, f, err
		}
	}
	return "", Fetched{}, ErrNotFound
}

// Fetched is a skill's current bundle for a session.
type Fetched struct {
	Bundle []byte
	SHA256 []byte
}

// Fetch reads one skill's current bundle by id. The caller has already
// checked the id against the session's resolved set; ErrNotFound if it was
// deleted since.
func (r *Resolver) Fetch(ctx context.Context, id pgtype.UUID) (Fetched, error) {
	row, err := sqlc.New(r.pool).GetSkillBundleByID(ctx, id)
	if err != nil {
		return Fetched{}, mapNoRows(err)
	}
	return Fetched{Bundle: row.Bundle, SHA256: row.Sha256}, nil
}

func uuidString(u pgtype.UUID) string {
	b := u.Bytes
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
