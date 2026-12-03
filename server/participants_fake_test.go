package server

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The participants store (IMM-2606) over maps, as db/query/participants.sql
// and migration 000028 define it: the same state changes, the same "no rows"
// answers, the audit row written with the change, and the owner row the
// sessions trigger inserts. The SQL itself is exercised against
// Postgres in db/participants_test.go, which CI runs.

// participantAudit is one project_audit_events row of kind participant.
type participantAudit struct{ Actor, Action, Subject string }

// ownerLocked is the trigger conversations_add_owner: a session a
// person starts gets its owner row. m.mu must be held.
func (m *memConvDB) ownerLocked(c sqlc.Session) {
	if c.CreatedBy == "" || strings.HasPrefix(c.CreatedBy, "token:") {
		return
	}
	if m.participants == nil {
		m.participants = map[readKey]sqlc.SessionParticipant{}
	}
	m.participants[readKey{c.CreatedBy, c.ID}] = sqlc.SessionParticipant{
		SessionID: c.ID, UserID: c.CreatedBy, Role: ParticipantOwner, State: ParticipantJoined,
		InvitedAt: c.CreatedAt, JoinedAt: c.CreatedAt,
	}
}

// joinedLocked is the SQL's mine test: a row in state joined (an owner row
// is one). m.mu must be held.
func (m *memConvDB) joinedLocked(user string, id pgtype.UUID) bool {
	return m.participants[readKey{user, id}].State == ParticipantJoined
}

// participantCountLocked is the SQL's participant_count (IMM-2713): the
// session's participant rows in state invited or joined. m.mu must be held.
func (m *memConvDB) participantCountLocked(id pgtype.UUID) int32 {
	var n int32
	for k, p := range m.participants {
		if k.id == id && (p.State == ParticipantInvited || p.State == ParticipantJoined) {
			n++
		}
	}
	// A session with no owner row was started by a project token, which is
	// counted as its starter (the SQL's CASE).
	hasOwner := false
	for k, p := range m.participants {
		if k.id == id && p.Role == ParticipantOwner {
			hasOwner = true
		}
	}
	if !hasOwner {
		n++
	}
	return n
}

// setParticipant writes a participant row straight to the store, as the
// migration's backfill or another server would.
func (m *memConvDB) setParticipant(p sqlc.SessionParticipant) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.participants == nil {
		m.participants = map[readKey]sqlc.SessionParticipant{}
	}
	m.participants[readKey{p.UserID, p.SessionID}] = p
}

func (m *memConvDB) auditLocked(actor, action string, p sqlc.SessionParticipant) {
	m.participantAudits = append(m.participantAudits, participantAudit{Actor: actor, Action: action,
		Subject: fmt.Sprintf("conversation %s: %s", uuidString(p.SessionID), p.UserID)})
}

func (m *memConvDB) GetSessionParticipant(_ context.Context, a sqlc.GetSessionParticipantParams) (sqlc.SessionParticipant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.participants[readKey{a.UserID, a.SessionID}]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

func (m *memConvDB) ListSessionParticipants(_ context.Context, id pgtype.UUID) ([]sqlc.SessionParticipant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.SessionParticipant
	for k, p := range m.participants {
		if k.id == id && (p.State == ParticipantJoined || p.State == ParticipantInvited) {
			out = append(out, p)
		}
	}
	at := func(p sqlc.SessionParticipant) int64 {
		if p.JoinedAt.Valid {
			return p.JoinedAt.Time.UnixNano()
		}
		return p.InvitedAt.Time.UnixNano()
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Role == ParticipantOwner) != (b.Role == ParticipantOwner) {
			return a.Role == ParticipantOwner
		}
		if (a.State == ParticipantJoined) != (b.State == ParticipantJoined) {
			return a.State == ParticipantJoined
		}
		if at(a) != at(b) {
			return at(a) < at(b)
		}
		return a.UserID < b.UserID
	})
	return out, nil
}

func (m *memConvDB) InviteSessionParticipant(_ context.Context, a sqlc.InviteSessionParticipantParams) (sqlc.InviteSessionParticipantRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.participants == nil {
		m.participants = map[readKey]sqlc.SessionParticipant{}
	}
	k := readKey{a.UserID, a.SessionID}
	if _, ok := m.convs[a.SessionID]; !ok {
		return sqlc.InviteSessionParticipantRow{}, fmt.Errorf("foreign key: no conversation %s", uuidString(a.SessionID))
	}
	if cur, ok := m.participants[k]; ok && cur.State != ParticipantLeft && cur.State != ParticipantDismissed {
		return sqlc.InviteSessionParticipantRow{}, pgx.ErrNoRows
	}
	p := sqlc.SessionParticipant{
		SessionID: a.SessionID, UserID: a.UserID, Role: ParticipantRoleMember, State: ParticipantInvited,
		InvitedBy: a.InvitedBy, InvitedAt: m.tickLocked(), InviteMessageN: a.InviteMessageN,
	}
	m.participants[k] = p
	m.auditLocked(a.InvitedBy, "invite", p)
	return sqlc.InviteSessionParticipantRow(p), nil
}

// moveLocked is the UPDATE of join, dismiss and leave: it applies change to
// the row when ok holds, audits it, and answers no rows otherwise.
func (m *memConvDB) moveLocked(id pgtype.UUID, user, action string, ok func(sqlc.SessionParticipant) bool, change func(*sqlc.SessionParticipant)) (sqlc.SessionParticipant, error) {
	k := readKey{user, id}
	p, found := m.participants[k]
	if !found || !ok(p) {
		return sqlc.SessionParticipant{}, pgx.ErrNoRows
	}
	change(&p)
	m.participants[k] = p
	m.auditLocked(user, action, p)
	return p, nil
}

func (m *memConvDB) JoinSession(_ context.Context, a sqlc.JoinSessionParams) (sqlc.JoinSessionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.tickLocked()
	p, err := m.moveLocked(a.SessionID, a.UserID, "join",
		func(p sqlc.SessionParticipant) bool { return p.State == ParticipantInvited },
		func(p *sqlc.SessionParticipant) {
			p.State, p.JoinedAt, p.LeftAt = ParticipantJoined, now, pgtype.Timestamptz{}
		})
	return sqlc.JoinSessionRow(p), err
}

func (m *memConvDB) DismissSessionInvitation(_ context.Context, a sqlc.DismissSessionInvitationParams) (sqlc.DismissSessionInvitationRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, err := m.moveLocked(a.SessionID, a.UserID, "dismiss",
		func(p sqlc.SessionParticipant) bool { return p.State == ParticipantInvited },
		func(p *sqlc.SessionParticipant) { p.State = ParticipantDismissed })
	return sqlc.DismissSessionInvitationRow(p), err
}

func (m *memConvDB) LeaveSession(_ context.Context, a sqlc.LeaveSessionParams) (sqlc.LeaveSessionRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.tickLocked()
	p, err := m.moveLocked(a.SessionID, a.UserID, "leave",
		func(p sqlc.SessionParticipant) bool {
			return p.Role == ParticipantRoleMember && p.State == ParticipantJoined
		},
		func(p *sqlc.SessionParticipant) { p.State, p.LeftAt = ParticipantLeft, now })
	return sqlc.LeaveSessionRow(p), err
}

func (m *memConvDB) RemoveSessionParticipant(_ context.Context, a sqlc.RemoveSessionParticipantParams) (sqlc.RemoveSessionParticipantRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := readKey{a.UserID, a.SessionID}
	p, ok := m.participants[k]
	if !ok || p.Role != ParticipantRoleMember {
		return sqlc.RemoveSessionParticipantRow{}, pgx.ErrNoRows
	}
	delete(m.participants, k)
	m.auditLocked(a.Actor, "remove", p)
	return sqlc.RemoveSessionParticipantRow(p), nil
}

func (m *memConvDB) InsertSessionMentions(_ context.Context, a sqlc.InsertSessionMentionsParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, u := range a.UserIds {
		row := sqlc.SessionMessageMention{SessionID: a.SessionID, N: a.N, UserID: u}
		if !slices.Contains(m.mentions, row) {
			m.mentions = append(m.mentions, row)
		}
	}
	return nil
}

func (m *memConvDB) ListSessionMentions(_ context.Context, id pgtype.UUID) ([]sqlc.SessionMessageMention, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.SessionMessageMention
	for _, r := range m.mentions {
		if r.SessionID == id {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].N != out[j].N {
			return out[i].N < out[j].N
		}
		return out[i].UserID < out[j].UserID
	})
	return out, nil
}

func (m *memConvDB) ListSessionInvitations(_ context.Context, a sqlc.ListSessionInvitationsParams) ([]sqlc.ListSessionInvitationsRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListSessionInvitationsRow
	var at []int64
	for k, p := range m.participants {
		if k.user != a.UserID || p.State != ParticipantInvited {
			continue
		}
		c := m.convs[p.SessionID]
		pr := m.projects[c.ProjectID]
		if !a.AllProjects && !slices.Contains(a.ReadableOrganizationIds, pr.OrganizationID) && !slices.Contains(a.ReadableProjectIds, c.ProjectID) {
			continue
		}
		o := m.orgs[pr.OrganizationID]
		msg := ""
		if p.InviteMessageN.Valid {
			for _, ms := range m.messages[p.SessionID] {
				if int32(ms.N) == p.InviteMessageN.Int32 {
					msg = ms.Prompt
				}
			}
		}
		out = append(out, sqlc.ListSessionInvitationsRow{
			SessionID: c.ID, ProjectID: c.ProjectID, Title: c.Title, Status: c.Status,
			ProjectSlug: pr.Slug, ProjectName: pr.Name, OrganizationID: o.ID, OrganizationSlug: o.Slug, OrganizationName: o.Name,
			InvitedBy: p.InvitedBy, InvitedAt: p.InvitedAt, Message: msg,
			ParticipantCount: m.participantCountLocked(p.SessionID),
		})
		at = append(at, p.InvitedAt.Time.UnixNano())
	}
	idx := make([]int, len(out))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(i, j int) bool { return at[idx[i]] > at[idx[j]] })
	sorted := make([]sqlc.ListSessionInvitationsRow, len(out))
	for i, j := range idx {
		sorted[i] = out[j]
	}
	if int(a.RowLimit) < len(sorted) {
		sorted = sorted[:a.RowLimit]
	}
	return sorted, nil
}
