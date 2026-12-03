package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Rotation of organization tokens (IMM-2842, tokenrotate.go), over the real
// router and guard with the in-memory store. The same core serves the project
// and install routes; their own files test what differs.

var rotNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func orgRotatePath(org, token string) string { return orgTokenPath(org, token) + "/rotate" }

type rotatedOrg struct {
	Token    OrganizationToken `json:"token"`
	Secret   string            `json:"secret"`
	Previous OrganizationToken `json:"previous"`
}

// seed stores an organization token of org A and returns its id.
func (rig *orgTokenRig) seed(name, role string, perms []string, created, expires time.Time) sqlc.ProjectToken {
	orgA, _ := parseUUID(scopeOrgA)
	_, row := seedToken(db.TokenScopeOrganization, pgtype.UUID{}, orgA, name, role, perms, created, expires)
	rig.store.rows = append(rig.store.rows, row)
	return row
}

func (rig *orgTokenRig) rotate(t *testing.T, org string, id pgtype.UUID) (*httptest.ResponseRecorder, rotatedOrg) {
	t.Helper()
	rec := rig.asUser(http.MethodPost, orgRotatePath(org, uuidString(id)), "")
	var out rotatedOrg
	if rec.Code == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return rec, out
}

func (rig *orgTokenRig) rowByID(id pgtype.UUID) sqlc.ProjectToken {
	for _, r := range rig.store.rows {
		if r.ID == id {
			return r
		}
	}
	return sqlc.ProjectToken{}
}

// A rotation answers 201 with a replacement that keeps the old token's role,
// scope and lifetime, under <name>-2, and the secret appears in that answer
// only. The old token's expiry becomes now plus 24 hours.
func TestRotateOrganizationToken(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	old := rig.seed("ci", db.ProjectAgentClientRole, nil, rotNow.Add(-time.Hour), rotNow.Add(-time.Hour).Add(90*24*time.Hour))
	rec, out := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("rotate = %d: %s", rec.Code, rec.Body)
	}
	if !db.ValidProjectTokenShape(out.Secret) {
		t.Errorf("secret %q is not an hgo_ secret", out.Secret)
	}
	if out.Token.Name != "ci-2" || out.Token.Role != db.ProjectAgentClientRole || out.Token.OrganizationID != scopeOrgA ||
		out.Token.Status != ProjectTokenActive || out.Token.ID == uuidString(old.ID) {
		t.Errorf("replacement = %+v", out.Token)
	}
	// 90 days from creation, counted from now.
	if want := rotNow.Add(90 * 24 * time.Hour); out.Token.ExpiresAt == nil || !out.Token.ExpiresAt.Equal(want) {
		t.Errorf("replacement expires %v, want %v", out.Token.ExpiresAt, want)
	}
	if want := rotNow.Add(24 * time.Hour); out.Previous.ExpiresAt == nil || !out.Previous.ExpiresAt.Equal(want) || out.Previous.ID != uuidString(old.ID) {
		t.Errorf("previous = %+v, want expiry %v", out.Previous, want)
	}
	stored := rig.rowByID(old.ID)
	if !stored.ExpiresAt.Time.Equal(rotNow.Add(24*time.Hour)) || stored.RevokedAt.Valid {
		t.Errorf("stored old row = %+v", stored)
	}
	// The stored replacement is an organization token carrying no project.
	var repl sqlc.ProjectToken
	for _, r := range rig.store.rows {
		if r.Name == "ci-2" {
			repl = r
		}
	}
	if repl.Scope != "organization" || repl.ProjectID.Valid || uuidString(repl.OrganizationID) != scopeOrgA || repl.CreatedBy != testSub {
		t.Errorf("stored replacement = %+v", repl)
	}
	list := rig.asUser(http.MethodGet, orgTokensPath(scopeOrgA), "")
	if strings.Contains(list.Body.String(), out.Secret) {
		t.Error("the list carries the replacement's secret")
	}
	// The list says which token was rotated, so a client can hide Rotate.
	for _, tok := range rig.list(t, scopeOrgA) {
		if rotated := tok.RotatedAt != nil; rotated != (tok.Name == "ci") {
			t.Errorf("token %s: rotated_at set = %v", tok.Name, rotated)
		}
	}
}

// The grace never extends an expiry: an old token that ends sooner keeps its
// own end, one that ends later or never gets now plus 24 hours, and one that
// has already expired is left expired.
func TestRotateGraceNeverExtends(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		expires time.Time
		want    time.Time
	}{
		"sooner":      {rotNow.Add(2 * time.Hour), rotNow.Add(2 * time.Hour)},
		"later":       {rotNow.Add(72 * time.Hour), rotNow.Add(24 * time.Hour)},
		"never":       {time.Time{}, rotNow.Add(24 * time.Hour)},
		"exactly 24h": {rotNow.Add(24 * time.Hour), rotNow.Add(24 * time.Hour)},
		"expired":     {rotNow.Add(-time.Minute), rotNow.Add(-time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newOrgTokenRig(t, organizationTokensPerm)
			rig.api.now = func() time.Time { return rotNow }
			old := rig.seed("ci", db.AgentClientRole, nil, rotNow.Add(-24*time.Hour), c.expires)
			rec, out := rig.rotate(t, scopeOrgA, old.ID)
			if rec.Code != http.StatusCreated {
				t.Fatalf("rotate = %d: %s", rec.Code, rec.Body)
			}
			if got := rig.rowByID(old.ID).ExpiresAt; !got.Valid || !got.Time.Equal(c.want) {
				t.Errorf("old expires %v, want %v", got, c.want)
			}
			if out.Previous.ExpiresAt == nil || !out.Previous.ExpiresAt.Equal(c.want) {
				t.Errorf("answer says old expires %v, want %v", out.Previous.ExpiresAt, c.want)
			}
			if c.expires.IsZero() && out.Token.ExpiresAt != nil {
				t.Errorf("a token that never expired got a replacement expiring %v", out.Token.ExpiresAt)
			}
		})
	}
}

// A revoked token cannot be rotated: 409, and nothing is stored or audited.
func TestRotateRevokedIs409(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	old := rig.seed("ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	rig.store.rows[0].RevokedAt = pgtype.Timestamptz{Time: rotNow.Add(-time.Minute), Valid: true}
	rec, _ := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("rotate a revoked token = %d, want 409: %s", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 1 || len(rig.store.audit) != 0 || rig.store.rows[0].ExpiresAt.Valid {
		t.Errorf("a refused rotation changed the store: %+v, %d audit rows", rig.store.rows, len(rig.store.audit))
	}
}

// Another organization's token, a project's token, an install token and a
// missing one are all 404 on an organization's rotate route, and so is an
// organization that does not exist; nothing changes.
func TestRotateCrossScopeIDsAre404(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	rig.grantIn(scopeOrgB, organizationsPatch)
	rig.grantIn(scopeOrgA, organizationsPatch)
	_, other := seedToken(db.TokenScopeOrganization, pgtype.UUID{}, mustUUID(t, scopeOrgB), "theirs", db.AgentClientRole, nil, rotNow, time.Time{})
	_, proj := seedToken(db.TokenScopeProject, mustUUID(t, scopeNone), pgtype.UUID{}, "proj", db.AgentClientRole, nil, rotNow, time.Time{})
	_, inst := seedToken(db.TokenScopeInstall, pgtype.UUID{}, pgtype.UUID{}, "inst", db.CustomTokenRole, []string{"Users: Read"}, rotNow, rotNow.Add(time.Hour))
	rig.store.rows = append(rig.store.rows, other, proj, inst)
	before := len(rig.store.rows)
	for name, id := range map[string]string{"other org": uuidString(other.ID), "project": uuidString(proj.ID), "install": uuidString(inst.ID), "missing": scopeNone} {
		if rec := rig.asUser(http.MethodPost, orgRotatePath(scopeOrgA, id), ""); rec.Code != http.StatusNotFound {
			t.Errorf("%s: rotate = %d, want 404: %s", name, rec.Code, rec.Body)
		}
	}
	rig.grantIn(scopeGhost, organizationsPatch)
	if rec := rig.asUser(http.MethodPost, orgRotatePath(scopeGhost, uuidString(other.ID)), ""); rec.Code != http.StatusNotFound {
		t.Errorf("missing organization: rotate = %d, want 404", rec.Code)
	}
	rig.grantIn(scopeOrgA, organizationsPatch)
	if rec := rig.asUser(http.MethodPost, orgTokenPath(scopeOrgA, "not-a-uuid")+"/rotate", ""); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusNotFound {
		t.Errorf("malformed id = %d", rec.Code)
	}
	if len(rig.store.rows) != before || len(rig.store.audit) != 0 {
		t.Errorf("a refused rotation changed the store: %d rows (was %d), %d audit rows", len(rig.store.rows), before, len(rig.store.audit))
	}
	for _, r := range rig.store.rows {
		if r.ExpiresAt.Valid && r.Name != "inst" {
			t.Errorf("token %s was given an expiry", r.Name)
		}
	}
}

// Rotating needs what revoking needs, Organizations: Patch in the
// organization, and a refusal changes nothing.
func TestRotateNeedsPatchInTheOrganization(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	old := rig.seed("ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	for name, grant := range map[string]func(){
		"Read only":              func() { rig.grantIn(scopeOrgA, organizationsRead) },
		"nothing":                func() { rig.grantIn(scopeOrgA) },
		"Projects: Create":       func() { rig.grantIn(scopeOrgA, Permission{Resource: Projects, Verb: Create}) },
		"Patch in the other org": func() { rig.grantIn(scopeOrgB, organizationsPatch) },
	} {
		grant()
		if rec := rig.asUser(http.MethodPost, orgRotatePath(scopeOrgA, uuidString(old.ID)), ""); rec.Code != http.StatusForbidden {
			t.Errorf("%s: rotate = %d, want 403", name, rec.Code)
		}
	}
	if len(rig.store.rows) != 1 || len(rig.store.audit) != 0 || rig.store.rows[0].ExpiresAt.Valid {
		t.Errorf("a refused rotation changed the store")
	}
	rig.grantIn(scopeOrgA, organizationsPatch)
	if rec := rig.asUser(http.MethodPost, orgRotatePath(scopeOrgA, uuidString(old.ID)), ""); rec.Code != http.StatusCreated {
		t.Errorf("with Patch: rotate = %d: %s", rec.Code, rec.Body)
	}
}

// No token of any kind rotates a token, even one whose route permission it
// holds: the handler itself needs a signed-in user.
func TestATokenCannotRotateTokens(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, InOrganization(Permission{Resource: Projects, Verb: Read}))
	rig.grantIn(scopeOrgA, Permission{Resource: Projects, Verb: Read})
	rig.api.now = func() time.Time { return rotNow }
	victim := rig.seed("victim", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	s, _, err := db.MintTokenWith(t.Context(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, scopeOrgA)), "reader", "", []string{"Projects: Read"}, testSub, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec := rig.asToken(s, http.MethodPost, orgRotatePath(scopeOrgA, uuidString(victim.ID)), "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "only a signed-in user") {
		t.Errorf("rotate by a token = %d: %s, want the handler's own 403", rec.Code, rec.Body)
	}
	if _, err := rig.api.Rotate(t.Context(), &RotateOrganizationTokenInput{OrgID: scopeOrgA, TokenID: uuidString(victim.ID)}); err == nil {
		t.Error("Rotate served a caller with no session")
	}
	if len(rig.store.rows) != 1 || len(rig.store.audit) != 0 || rig.store.rows[0].ExpiresAt.Valid {
		t.Error("a token changed the store")
	}
}

// A rotation writes exactly one audit row, kind token, action rotate, naming
// the old token and its role and never its set, in the change's transaction:
// a failing audit write rolls the replacement and the grace back.
func TestRotateAudit(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	rig.grantIn(scopeOrgA, organizationsPatch, Permission{Resource: ProjectFiles, Verb: Read}, Permission{Resource: Projects, Verb: Create})
	plain := rig.seed("ci", db.ProjectAgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	custom := rig.seed("maker", db.CustomTokenRole, []string{"ProjectFiles: Read", "Projects: Create"}, rotNow.Add(-time.Hour), time.Time{})
	for _, id := range []pgtype.UUID{plain.ID, custom.ID} {
		if rec, _ := rig.rotate(t, scopeOrgA, id); rec.Code != http.StatusCreated {
			t.Fatalf("rotate = %d: %s", rec.Code, rec.Body)
		}
	}
	// Refusals write nothing.
	rig.rotate(t, scopeOrgA, mustUUID(t, scopeNone))
	want := []string{
		scopeOrgA + "|" + testSub + "|token|rotate|ci (Project Agent Client) -> ci-2",
		scopeOrgA + "|" + testSub + "|token|rotate|maker (Custom) -> maker-2",
	}
	if got := rig.auditLines(); !reflect.DeepEqual(got, want) {
		t.Errorf("audit rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, e := range rig.store.audit {
		if strings.Contains(e.Subject, "Projects") || strings.Contains(e.Subject, "ProjectFiles") || e.Kind != "token" {
			t.Errorf("audit row %+v names a permission or the wrong kind", e)
		}
	}

	// A failing audit write rolls everything back.
	again := rig.seed("again", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	rows := len(rig.store.rows)
	rig.store.failAudit = true
	rec, _ := rig.rotate(t, scopeOrgA, again.ID)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "hgo_") {
		t.Errorf("rotate with a failing audit = %d: %s", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != rows || rig.rowByID(again.ID).ExpiresAt.Valid {
		t.Error("a failed audit write left a replacement or a shortened expiry")
	}
}

// A custom token keeps its exact set, and the rotator must hold every
// permission in it, like a mint: a rotator who lacks one gets 403 and nothing
// is stored.
func TestRotateCustomKeepsSetWithinTheRotatorsCeiling(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	set := []string{"ProjectFiles: Read", "Projects: Create"}
	old := rig.seed("maker", db.CustomTokenRole, set, rotNow.Add(-time.Hour), time.Time{})
	rig.grantIn(scopeOrgA, organizationsPatch, Permission{Resource: ProjectFiles, Verb: Read})
	rec, _ := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Projects: Create") {
		t.Fatalf("rotator without Projects: Create = %d: %s, want 403 naming it", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 1 || rig.store.rows[0].ExpiresAt.Valid || len(rig.store.audit) != 0 {
		t.Error("a refused ceiling changed the store")
	}
	rig.grantIn(scopeOrgA, organizationsPatch, Permission{Resource: ProjectFiles, Verb: Read}, Permission{Resource: Projects, Verb: Create})
	rec, out := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusCreated {
		t.Fatalf("rotate = %d: %s", rec.Code, rec.Body)
	}
	if out.Token.Role != db.CustomTokenRole || !reflect.DeepEqual(out.Token.Permissions, set) {
		t.Errorf("replacement = %+v, want Custom with %v", out.Token, set)
	}
}

// The replacement's name is <name>-2, or the first free <name>-N after it;
// a replacement's own name drops its -N first, so a-2 gives a-3 and a-9 gives
// a-10, while a name that merely ends in a number keeps it. Revoked names
// stay taken. With none free within the bound, 409; a name at the pattern's
// length is 422.
func TestRotateNames(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	chain := func(start sqlc.ProjectToken, want ...string) {
		t.Helper()
		id := start.ID
		for _, w := range want {
			rec, out := rig.rotate(t, scopeOrgA, id)
			if rec.Code != http.StatusCreated || out.Token.Name != w {
				t.Fatalf("rotate = %d name %q, want %q: %s", rec.Code, out.Token.Name, w, rec.Body)
			}
			id = mustUUID(t, out.Token.ID)
		}
	}
	a := rig.seed("a", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	chain(a, "a-2", "a-3", "a-4")
	build := rig.seed("build-2024", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	chain(build, "build-2024-2", "build-2024-3")
	// A replacement with a high suffix goes on from it.
	pre := rig.seed("z", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	nine := rig.seed("z-9", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	for i, r := range rig.store.rows {
		if r.ID == pre.ID {
			rig.store.rows[i].ReplacedBy, rig.store.rows[i].RotatedAt = nine.ID, pgtype.Timestamptz{Time: rotNow, Valid: true}
		}
	}
	chain(nine, "z-10")
	// A taken name (a revoked one counts) is skipped.
	rev := rig.seed("q-2", db.AgentClientRole, nil, rotNow, time.Time{})
	for i, r := range rig.store.rows {
		if r.ID == rev.ID {
			rig.store.rows[i].RevokedAt = pgtype.Timestamptz{Time: rotNow, Valid: true}
		}
	}
	q := rig.seed("q", db.AgentClientRole, nil, rotNow, time.Time{})
	chain(q, "q-3")
	// Exhaust the bound.
	full := rig.seed("full", db.AgentClientRole, nil, rotNow, time.Time{})
	for n := 2; n < 2+maxRotationNameTries; n++ {
		rig.seed("full-"+strconv.Itoa(n), db.AgentClientRole, nil, rotNow, time.Time{})
	}
	if rec, _ := rig.rotate(t, scopeOrgA, full.ID); rec.Code != http.StatusConflict {
		t.Errorf("no free name = %d, want 409: %s", rec.Code, rec.Body)
	}
	long := rig.seed(strings.Repeat("a", 63), db.AgentClientRole, nil, rotNow, time.Time{})
	if rec, _ := rig.rotate(t, scopeOrgA, long.ID); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a 63 character name = %d, want 422: %s", rec.Code, rec.Body)
	}
}

// A token is rotated once: the second rotation is 409 and changes nothing, the
// replacement can be rotated, and a revoked replacement's predecessor is
// still refused.
func TestRotateTwiceIs409(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	old := rig.seed("ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	rec, first := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusCreated {
		t.Fatal(rec.Code)
	}
	rows, audit := len(rig.store.rows), len(rig.store.audit)
	rec, _ = rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "rotate its replacement") {
		t.Errorf("second rotation = %d: %s, want 409 pointing at the replacement", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != rows || len(rig.store.audit) != audit {
		t.Error("the refused second rotation stored or audited something")
	}
	if got := rig.rowByID(old.ID); uuidString(got.ReplacedBy) != first.Token.ID || !got.RotatedAt.Valid {
		t.Errorf("old row = replaced_by %s rotated_at %v, want %s", uuidString(got.ReplacedBy), got.RotatedAt, first.Token.ID)
	}
	if rec, _ := rig.rotate(t, scopeOrgA, mustUUID(t, first.Token.ID)); rec.Code != http.StatusCreated {
		t.Errorf("rotating the replacement = %d, want 201", rec.Code)
	}
}

// A name taken between the check and the insert is a 409, not a 500, and
// nothing is left behind.
func TestRotateNameRaceIs409(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	old := rig.seed("ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	rig.seed("ci-2", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	rig.store.hideNames = true
	rec, _ := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "hgo_") {
		t.Errorf("rotate into a taken name = %d: %s, want 409", rec.Code, rec.Body)
	}
	if len(rig.store.rows) != 2 || rig.rowByID(old.ID).RotatedAt.Valid || len(rig.store.audit) != 0 {
		t.Error("a lost name race changed the store")
	}
}

// Revoking the rotated original ends only that row: the replacement it points
// at stays live. Revoking is how an operator cuts the grace short once the
// service has switched over, so it must not take the replacement with it.
func TestRevokingARotatedOriginalLeavesTheReplacementLive(t *testing.T) {
	t.Parallel()
	rig := newOrgTokenRig(t, organizationTokensPerm)
	rig.api.now = func() time.Time { return rotNow }
	old := rig.seed("ci", db.AgentClientRole, nil, rotNow.Add(-time.Hour), time.Time{})
	rec, rotated := rig.rotate(t, scopeOrgA, old.ID)
	if rec.Code != http.StatusCreated {
		t.Fatal(rec.Code)
	}
	rec = rig.asUser(http.MethodDelete, orgTokenPath(scopeOrgA, uuidString(old.ID)), "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("revoking the rotated original = %d: %s, want 204", rec.Code, rec.Body)
	}
	if got := rig.rowByID(old.ID); !got.RevokedAt.Valid {
		t.Error("the rotated original is not revoked")
	}
	repl := rig.rowByID(mustUUID(t, rotated.Token.ID))
	if repl.RevokedAt.Valid {
		t.Error("revoking the original revoked its replacement")
	}
	status := map[string]string{}
	for _, tok := range rig.list(t, scopeOrgA) {
		status[tok.Name] = tok.Status
	}
	if status["ci"] != ProjectTokenRevoked || status["ci-2"] != ProjectTokenActive {
		t.Errorf("statuses = %v, want ci revoked and ci-2 active", status)
	}
	// And the live replacement can still be rotated.
	if rec, _ := rig.rotate(t, scopeOrgA, repl.ID); rec.Code != http.StatusCreated {
		t.Errorf("rotating the live replacement = %d, want 201", rec.Code)
	}
}
