package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Rotation of install tokens (IMM-2842) over the real router, guard and role
// definitions: who may rotate, the old token's grace as a real credential,
// the 365 day cap on the replacement, and the audit event.

type rotatedInstall struct {
	Token    InstallToken `json:"token"`
	Secret   string       `json:"secret"`
	Previous InstallToken `json:"previous"`
}

func (rig *itRig) rotate(t *testing.T, sub, id string) (int, rotatedInstall) {
	t.Helper()
	rec := rig.as(sub, http.MethodPost, AdminTokensPath+"/"+id+"/rotate", "")
	var out rotatedInstall
	if rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, out
}

// seedInstall stores an install token with a real secret.
func (rig *itRig) seedInstall(name string, perms []string, created, expires time.Time) (string, sqlc.ProjectToken) {
	secret, row := seedToken(db.TokenScopeInstall, pgtype.UUID{}, pgtype.UUID{}, name, db.CustomTokenRole, perms, created, expires)
	rig.store.put(row)
	return secret, row
}

func (rig *itRig) row(id pgtype.UUID) sqlc.ProjectToken {
	for _, r := range rig.store.installRows() {
		if r.ID == id {
			return r
		}
	}
	return sqlc.ProjectToken{}
}

// Only the Admin rotates install tokens (what creates them); an Organization
// Owner or Admin, a Contributor, a user with no binding and anyone anonymous
// are refused, and a refusal changes nothing.
func TestInstallTokenRotateIsAdminOnly(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("ops", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	id := uuidString(old.ID)
	for name, sub := range map[string]string{"owner": itOwner, "org admin": itOrgAdmin, "contributor": itContrib, "no binding": itPlain, "anonymous": ""} {
		code, _ := rig.rotate(t, sub, id)
		want := http.StatusForbidden
		if sub == "" {
			want = http.StatusUnauthorized
		}
		if code != want {
			t.Errorf("%s: rotate = %d, want %d", name, code, want)
		}
	}
	if rig.store.count() != 1 || len(rig.audit.events) != 0 || rig.row(old.ID).ExpiresAt.Time.Equal(rig.now.Add(24*time.Hour)) {
		t.Error("a refused rotation changed the store")
	}
	if code, _ := rig.rotate(t, itAdmin, id); code != http.StatusCreated {
		t.Errorf("Admin rotate = %d, want 201", code)
	}
}

// No token of any scope rotates an install token.
func TestNoTokenRotatesInstallTokens(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, victim := rig.seedInstall("victim", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	mint := func(target db.TokenTarget, name, role string, perms []string, expires time.Time) string {
		s, _, err := db.MintTokenWith(t.Context(), rig.store, target, name, role, perms, itAdmin, expires, rig.now)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	secrets := map[string]string{
		"project":      mint(db.ProjectTokenTarget(mustUUID(t, itProject)), "pt", db.ProjectAgentClientRole, nil, time.Time{}),
		"organization": mint(db.OrganizationTokenTarget(mustUUID(t, itOrg)), "ot", "", []string{"Projects: Read"}, time.Time{}),
		"install":      mint(db.InstallTokenTarget(), "it", "", itAllReads, rig.now.Add(time.Hour)),
	}
	before := rig.store.count()
	for name, secret := range secrets {
		if rec := rig.bearer(secret, http.MethodPost, AdminTokensPath+"/"+uuidString(victim.ID)+"/rotate", ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s token: rotate = %d, want 403: %s", name, rec.Code, rec.Body)
		}
	}
	if rig.store.count() != before || rig.row(victim.ID).ExpiresAt.Time.Before(rig.now.Add(30*time.Minute)) {
		t.Error("a token changed an install token")
	}
	// The handler itself needs a session even where the route would let a
	// token by.
	if _, err := rig.api.Rotate(t.Context(), &RotateInstallTokenInput{TokenID: uuidString(victim.ID)}); err == nil || !strings.Contains(err.Error(), "signed-in") {
		t.Errorf("Rotate with no session = %v, want the signed-in user refusal", err)
	}
}

// The old secret works until the grace ends and the replacement works from
// the first answer, for exactly the same set.
func TestInstallTokenRotateGraceAndReplacement(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	secret, old := rig.seedInstall("ops", itRead, rig.now.Add(-time.Hour), rig.now.Add(30*24*time.Hour))
	code, out := rig.rotate(t, itAdmin, uuidString(old.ID))
	if code != http.StatusCreated {
		t.Fatalf("rotate = %d", code)
	}
	if out.Token.Name != "ops-2" || out.Token.Role != db.CustomTokenRole || len(out.Token.Permissions) != 1 || out.Token.Permissions[0] != "Organizations: Read" {
		t.Errorf("replacement = %+v", out.Token)
	}
	deadline := rig.now.Add(24 * time.Hour)
	if prev := out.Previous; prev.RotatedAt == nil || out.Token.RotatedAt != nil {
		t.Errorf("rotated_at: previous %v, replacement %v", prev.RotatedAt, out.Token.RotatedAt)
	}
	stored := rig.row(old.ID)
	if !stored.ExpiresAt.Time.Equal(deadline) || !out.Previous.ExpiresAt.Equal(deadline) {
		t.Errorf("old expires %v (answer %v), want %v", stored.ExpiresAt.Time, out.Previous.ExpiresAt, deadline)
	}
	// Works during the grace.
	for who, s := range map[string]string{"old": secret, "replacement": out.Secret} {
		if rec := rig.bearer(s, http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusOK {
			t.Errorf("%s secret during the grace = %d, want 200: %s", who, rec.Code, rec.Body)
		}
		if rec := rig.bearer(s, http.MethodDelete, itProbeDel, ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s secret on a route outside its set = %d, want 403", who, rec.Code)
		}
	}
	// The deadline is the first instant the guard's own test refuses it.
	if ok, _ := db.ProjectTokenUsable(stored, deadline.Add(-time.Second)); !ok {
		t.Error("the old token is refused before the grace ends")
	}
	if ok, why := db.ProjectTokenUsable(stored, deadline); ok || why != "expired" {
		t.Errorf("at the deadline: usable %v %q, want expired", ok, why)
	}
	// And once the stored expiry has passed, the guard answers 401.
	past := stored
	past.ExpiresAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Minute), Valid: true}
	rig.store.put(past)
	if rec := rig.bearer(secret, http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("old secret after the grace = %d, want 401", rec.Code)
	}
	if rec := rig.bearer(out.Secret, http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusOK {
		t.Errorf("replacement after the old one's grace = %d, want 200", rec.Code)
	}
}

// A replacement still goes through the install mint rules: its expiry is the
// old lifetime, counted from now, and never more than 365 days, even when
// the old token's recorded lifetime is a moment over (clock skew). A grace
// never extends an install token's expiry either.
func TestInstallTokenRotateExpiry(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, week := rig.seedInstall("week", itRead, rig.now.Add(-time.Hour), rig.now.Add(-time.Hour).Add(7*24*time.Hour))
	_, year := rig.seedInstall("year", itRead, rig.now.Add(-time.Hour), rig.now.Add(-time.Hour).Add(db.InstallTokenMaxLifetime))
	_, skew := rig.seedInstall("skew", itRead, rig.now.Add(-time.Hour), rig.now.Add(-time.Hour).Add(db.InstallTokenMaxLifetime+time.Hour))
	_, soon := rig.seedInstall("soon", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	for name, c := range map[string]struct {
		id        pgtype.UUID
		wantNew   time.Time
		wantOldTo time.Time
	}{
		"week": {week.ID, rig.now.Add(7 * 24 * time.Hour), rig.now.Add(24 * time.Hour)},
		"year": {year.ID, rig.now.Add(db.InstallTokenMaxLifetime), rig.now.Add(24 * time.Hour)},
		"skew": {skew.ID, rig.now.Add(db.InstallTokenMaxLifetime), rig.now.Add(24 * time.Hour)},
		"soon": {soon.ID, rig.now.Add(2 * time.Hour), rig.now.Add(time.Hour)},
	} {
		code, out := rig.rotate(t, itAdmin, uuidString(c.id))
		if code != http.StatusCreated {
			t.Errorf("%s: rotate = %d, want 201", name, code)
			continue
		}
		if !out.Token.ExpiresAt.Equal(c.wantNew) {
			t.Errorf("%s: replacement expires %v, want %v", name, out.Token.ExpiresAt, c.wantNew)
		}
		if got := rig.row(c.id).ExpiresAt.Time; !got.Equal(c.wantOldTo) {
			t.Errorf("%s: old expires %v, want %v", name, got, c.wantOldTo)
		}
	}
}

// Revoked: 409. Tokens of other scopes, and missing ones: 404. Nothing
// changes.
func TestInstallTokenRotateRefusals(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("gone", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	rev := old
	rev.RevokedAt = pgtype.Timestamptz{Time: rig.now, Valid: true}
	rig.store.put(rev)
	_, org := seedToken(db.TokenScopeOrganization, pgtype.UUID{}, mustUUID(t, itOrg), "org", db.AgentClientRole, nil, rig.now, time.Time{})
	_, proj := seedToken(db.TokenScopeProject, mustUUID(t, itProject), pgtype.UUID{}, "proj", db.AgentClientRole, nil, rig.now, time.Time{})
	rig.store.put(org)
	rig.store.put(proj)
	before := rig.store.count()
	for name, c := range map[string]struct {
		id   string
		want int
	}{
		"revoked": {uuidString(old.ID), http.StatusConflict},
		"org":     {uuidString(org.ID), http.StatusNotFound},
		"project": {uuidString(proj.ID), http.StatusNotFound},
		"missing": {scopeNone, http.StatusNotFound},
	} {
		if code, _ := rig.rotate(t, itAdmin, c.id); code != c.want {
			t.Errorf("%s: rotate = %d, want %d", name, code, c.want)
		}
	}
	if rig.store.count() != before || len(rig.audit.events) != 0 {
		t.Error("a refused rotation stored or audited something")
	}
}

// The ceiling is checked against the rotating user, failing closed without an
// authorizer.
func TestInstallTokenRotateCeiling(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("ops", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	closed := NewInstallTokenAPI(rig.store, nil)
	closed.now = func() time.Time { return rig.now }
	if _, err := closed.Rotate(noteRequestSession(t.Context(), &Session{UserID: itAdmin}), &RotateInstallTokenInput{TokenID: uuidString(old.ID)}); itStatus(err) != http.StatusForbidden {
		t.Errorf("no authorizer = %v, want 403", err)
	}
	if rig.store.count() != 1 {
		t.Error("a refused ceiling stored a token")
	}
}

// The audit event names the old token and its role; a failing auditor does
// not lose the secret.
func TestInstallTokenRotateAudit(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("ops", itAllReads, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	rig.rotate(t, itAdmin, uuidString(old.ID))
	rig.rotate(t, itAdmin, scopeNone)
	want := InstallTokenAuditEvent{Action: "rotate", Actor: itAdmin, Name: "ops", Role: db.CustomTokenRole, NewName: "ops-2"}
	if len(rig.audit.events) != 1 || rig.audit.events[0] != want {
		t.Errorf("audit events = %+v, want [%+v]", rig.audit.events, want)
	}
	rig.audit.err = errStoreDown
	_, again := rig.seedInstall("again", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	code, out := rig.rotate(t, itAdmin, uuidString(again.ID))
	if code != http.StatusCreated || out.Secret == "" {
		t.Errorf("rotate with a failing auditor = %d, want 201 with the secret", code)
	}
}

// A rotation whose old token's expiry could not be written is an error, never
// a second, unlimited credential beside it: the handler answers 500 and
// carries no secret.
func TestInstallTokenRotateFailsWhenTheGraceIsNotWritten(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("ops", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	rig.store.shortenNone = true
	rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath+"/"+uuidString(old.ID)+"/rotate", "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "hgo_") {
		t.Errorf("rotate = %d: %s, want 500 with no secret", rec.Code, rec.Body)
	}
	if len(rig.audit.events) != 0 {
		t.Error("a failed rotation was audited")
	}
}

// Rotating mints one token and ends another, so the handler needs both
// InstallTokens: Create and InstallTokens: Delete, whatever the route asked.
func TestInstallTokenRotateNeedsCreateAndDelete(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("ops", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	ctx := noteRequestSession(t.Context(), &Session{UserID: itAdmin})
	for name, held := range map[string]rotAuthz{
		"create only": {"InstallTokens|Create": true, "Organizations|Read": true},
		"delete only": {"InstallTokens|Delete": true, "Organizations|Read": true},
		"neither":     {"Organizations|Read": true},
	} {
		api := NewInstallTokenAPI(rig.store, nil).WithAuthorizer(held)
		api.now = func() time.Time { return rig.now }
		if _, err := api.Rotate(ctx, &RotateInstallTokenInput{TokenID: uuidString(old.ID)}); itStatus(err) != http.StatusForbidden {
			t.Errorf("%s: rotate = %v, want 403", name, err)
		}
	}
	if rig.store.count() != 1 || rig.row(old.ID).RotatedAt.Valid {
		t.Error("a refused rotation changed the store")
	}
	both := NewInstallTokenAPI(rig.store, nil).WithAuthorizer(rotAuthz{"InstallTokens|Create": true, "InstallTokens|Delete": true, "Organizations|Read": true})
	both.now = func() time.Time { return rig.now }
	if _, err := both.Rotate(ctx, &RotateInstallTokenInput{TokenID: uuidString(old.ID)}); err != nil {
		t.Errorf("with both: %v", err)
	}
}

func TestInstallTokenRotateTwiceAndNameRace(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	_, old := rig.seedInstall("ops", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	if code, _ := rig.rotate(t, itAdmin, uuidString(old.ID)); code != http.StatusCreated {
		t.Fatal(code)
	}
	n, events := rig.store.count(), len(rig.audit.events)
	if code, _ := rig.rotate(t, itAdmin, uuidString(old.ID)); code != http.StatusConflict {
		t.Errorf("second rotation = %d, want 409", code)
	}
	if rig.store.count() != n || len(rig.audit.events) != events {
		t.Error("a refused second rotation stored or audited something")
	}
	_, other := rig.seedInstall("other", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	rig.seedInstall("other-2", itRead, rig.now.Add(-time.Hour), rig.now.Add(time.Hour))
	rig.store.hideNames = true
	n = rig.store.count()
	if code, _ := rig.rotate(t, itAdmin, uuidString(other.ID)); code != http.StatusConflict {
		t.Errorf("name race = %d, want 409", code)
	}
	if rig.store.count() != n {
		t.Error("a lost name race left a row")
	}
}
