package skills

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// ErrNotFound means no skill of that id exists in the realm.
var ErrNotFound = errors.New("skill not found")

// ErrNameChanged means the bundle's SKILL.md names a different skill than the
// one being replaced, and the caller did not allow a rename.
var ErrNameChanged = errors.New("the bundle's name differs from the skill's name")

// ErrNameTaken means another skill of the realm already has the bundle's name.
var ErrNameTaken = errors.New("a skill with that name already exists")

// Realm is the owner of a skill: a project (the project tier), an
// organization (the organization tier), or neither (the install tier). Set at
// most one; both set is refused, so a bug cannot reach a wider tier.
type Realm struct {
	ProjectID      pgtype.UUID
	OrganizationID pgtype.UUID
}

func (r Realm) check() error {
	if r.ProjectID.Valid && r.OrganizationID.Valid {
		return errors.New("skills: a realm is a project or an organization, not both")
	}
	return nil
}

// Store keeps skills and their bundles.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store over pool.
func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) tx(ctx context.Context, fn func(q *sqlc.Queries) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if err := fn(sqlc.New(tx)); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// Create stores a new skill in the realm. ErrNameTaken if the realm has one
// of that name.
func (s *Store) Create(ctx context.Context, realm Realm, id pgtype.UUID, b *Bundle, actor string) (sqlc.Skill, error) {
	if err := realm.check(); err != nil {
		return sqlc.Skill{}, err
	}
	var out sqlc.Skill
	err := s.tx(ctx, func(q *sqlc.Queries) error {
		var err error
		out, err = q.InsertSkill(ctx, sqlc.InsertSkillParams{
			ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID,
			Name: b.Name, Description: b.Description, FileCount: int32(b.FileCount), SizeBytes: b.Size,
			Sha256: b.SHA256[:], CreatedBy: actor,
		})
		if err != nil {
			if isUnique(err) {
				return ErrNameTaken
			}
			return err
		}
		return q.PutSkillBundle(ctx, sqlc.PutSkillBundleParams{SkillID: id, Bundle: b.Zip})
	})
	return out, err
}

// Replace swaps the skill's bundle for b (a re-upload; there is no version
// history). SKILL.md is the only source of the name and description, so they
// follow the new bundle. A bundle whose name differs from the stored one is
// refused with ErrNameChanged unless allowRename is set, which renames the
// skill (ErrNameTaken if the realm has that name already). ErrNotFound if the
// skill is not in the realm.
func (s *Store) Replace(ctx context.Context, realm Realm, id pgtype.UUID, b *Bundle, actor string, allowRename bool) (sqlc.Skill, error) {
	if err := realm.check(); err != nil {
		return sqlc.Skill{}, err
	}
	var out sqlc.Skill
	err := s.tx(ctx, func(q *sqlc.Queries) error {
		cur, err := q.LockSkillInRealm(ctx, sqlc.LockSkillInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
		if err != nil {
			return mapNoRows(err)
		}
		if cur.Name != b.Name && !allowRename {
			return ErrNameChanged
		}
		out, err = q.ReplaceSkill(ctx, sqlc.ReplaceSkillParams{
			ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID,
			Name: b.Name, Description: b.Description, FileCount: int32(b.FileCount), SizeBytes: b.Size,
			Sha256: b.SHA256[:], UpdatedBy: actor,
		})
		if err != nil {
			if isUnique(err) {
				return ErrNameTaken
			}
			return mapNoRows(err)
		}
		return q.PutSkillBundle(ctx, sqlc.PutSkillBundleParams{SkillID: id, Bundle: b.Zip})
	})
	return out, err
}

// Get returns the skill's row (never its bundle).
func (s *Store) Get(ctx context.Context, realm Realm, id pgtype.UUID) (sqlc.Skill, error) {
	if err := realm.check(); err != nil {
		return sqlc.Skill{}, err
	}
	sk, err := sqlc.New(s.pool).GetSkillInRealm(ctx, sqlc.GetSkillInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
	return sk, mapNoRows(err)
}

// List returns the realm's own skills by name (never their bundles).
func (s *Store) List(ctx context.Context, realm Realm) ([]sqlc.Skill, error) {
	if err := realm.check(); err != nil {
		return nil, err
	}
	return sqlc.New(s.pool).ListSkillsInRealm(ctx, sqlc.ListSkillsInRealmParams{ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
}

// Bundle returns the stored zip of the skill.
func (s *Store) Bundle(ctx context.Context, realm Realm, id pgtype.UUID) ([]byte, error) {
	if err := realm.check(); err != nil {
		return nil, err
	}
	b, err := sqlc.New(s.pool).GetSkillBundleInRealm(ctx, sqlc.GetSkillBundleInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
	return b, mapNoRows(err)
}

// Delete removes the skill and its bundle.
func (s *Store) Delete(ctx context.Context, realm Realm, id pgtype.UUID) error {
	if err := realm.check(); err != nil {
		return err
	}
	_, err := sqlc.New(s.pool).DeleteSkillInRealm(ctx, sqlc.DeleteSkillInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
	return mapNoRows(err)
}

func mapNoRows(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}
