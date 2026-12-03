package skills

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// AuditTx is what an audit function may write: the three audit tables a
// skill change is recorded in. *sqlc.Queries is one; a test supplies another.
type AuditTx interface {
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
}

// AuditFunc runs inside a write's transaction, after the write and before the
// commit, with the skill as it is after a create or a replace and as it was
// before a delete. An error rolls the write back, so a change is never stored
// without its audit event (IMM-2877).
type AuditFunc func(ctx context.Context, q AuditTx, sk, prev sqlc.Skill) error

// CreateAudited is Create with after run in the same transaction.
func (s *Store) CreateAudited(ctx context.Context, realm Realm, id pgtype.UUID, b *Bundle, actor string, after AuditFunc) (sqlc.Skill, error) {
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
		if err := q.PutSkillBundle(ctx, sqlc.PutSkillBundleParams{SkillID: id, Bundle: b.Zip}); err != nil {
			return err
		}
		return after(ctx, q, out, sqlc.Skill{})
	})
	return out, err
}

// ReplaceAudited is Replace with after run in the same transaction: a bundle
// whose name differs from the stored one is refused (ErrNameChanged) unless
// allowRename.
func (s *Store) ReplaceAudited(ctx context.Context, realm Realm, id pgtype.UUID, b *Bundle, actor string, allowRename bool, after AuditFunc) (sqlc.Skill, error) {
	if err := realm.check(); err != nil {
		return sqlc.Skill{}, err
	}
	var out sqlc.Skill
	err := s.tx(ctx, func(q *sqlc.Queries) error {
		cur, err := q.LockSkillInRealm(ctx, sqlc.LockSkillInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
		if err != nil {
			return mapNoRows(err)
		}
		if !allowRename && cur.Name != b.Name {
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
		if err := q.PutSkillBundle(ctx, sqlc.PutSkillBundleParams{SkillID: id, Bundle: b.Zip}); err != nil {
			return err
		}
		return after(ctx, q, out, cur)
	})
	return out, err
}

// DeleteAudited is Delete with after run in the same transaction, given the
// skill as it was.
func (s *Store) DeleteAudited(ctx context.Context, realm Realm, id pgtype.UUID, after AuditFunc) error {
	if err := realm.check(); err != nil {
		return err
	}
	return s.tx(ctx, func(q *sqlc.Queries) error {
		sk, err := q.LockSkillInRealm(ctx, sqlc.LockSkillInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID})
		if err != nil {
			return mapNoRows(err)
		}
		if _, err := q.DeleteSkillInRealm(ctx, sqlc.DeleteSkillInRealmParams{ID: id, ProjectID: realm.ProjectID, OrganizationID: realm.OrganizationID}); err != nil {
			return mapNoRows(err)
		}
		return after(ctx, q, sk, sk)
	})
}
