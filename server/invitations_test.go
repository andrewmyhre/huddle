package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// Invitations by email (IMM-2248) against the real test Postgres and the real
// enforcer, through the project rig, which also serves the invitation
// routes. The sign-in gate's order is pinned on fakes in
// signin_gate_test.go; here the gate runs over the real stores.

const (
	// subInvAdmin is bound Organization Admin in acme by invitationRig.
	subInvAdmin = subReaderA
	// subInvitee is who the invitations are for.
	subInvitee  = "300000000000000000001"
	inviteeMail = "invitee@example.com"
)

// invitationRig is the project rig with an organization acme (subAdmin is
// its Owner, subInvAdmin an Organization Admin) and a clock the tests move.
type invitationRig struct {
	*projectRig
	acme  string
	clock *fakeClock
	authz CasbinAuthorizer
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newInvitationRig(t *testing.T) *invitationRig {
	t.Helper()
	rig := &invitationRig{projectRig: newProjectRig(t), clock: &fakeClock{t: time.Now()}}
	rig.authz = CasbinAuthorizer{Enforcer: rig.enforcer, Personal: db.NoPersonalDomains{}}
	rig.invitations.now = rig.clock.Now
	rig.acme = rig.createOrg(t, "acme")
	if _, err := rig.enforcer.AddGroupingPolicy(subInvAdmin, db.OrganizationAdminRole, orgDomain(t, rig.acme)); err != nil {
		t.Fatal(err)
	}
	return rig
}

func (rig *invitationRig) converter() Invitations {
	return Invitations{Store: sqlc.New(rig.pool), Bindings: rig.authz, Now: rig.clock.Now}
}

// gate runs the sign-in gate for sub with a verified email (or "") in mode,
// over the real bindings and invitations.
func (rig *invitationRig) gate(mode, sub, email string) int {
	g := NewSignInGate(rig.authz, nil).WithSignup(mode).WithInvitations(rig.converter())
	return gateStatus(g, sub, email)
}

func (rig *invitationRig) invite(t *testing.T, as, org, body string, want int) Invitation {
	t.Helper()
	rec := rig.do(t, as, http.MethodPost, OrganizationsPath+"/"+org+"/invitations", body)
	if rec.Code != want {
		t.Fatalf("POST invitation %s as %s = %d %s, want %d", body, as, rec.Code, rec.Body, want)
	}
	var inv Invitation
	if want == http.StatusCreated {
		if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
			t.Fatal(err)
		}
	}
	return inv
}

func (rig *invitationRig) pending(t *testing.T, as string) []Invitation {
	t.Helper()
	rec := rig.do(t, as, http.MethodGet, OrganizationsPath+"/acme/invitations", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET invitations as %s = %d %s", as, rec.Code, rec.Body)
	}
	var out struct {
		Invitations []Invitation `json:"invitations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Invitations
}

// holds reports whether sub is bound to role in domain.
func (rig *invitationRig) holds(t *testing.T, sub, role, domain string) bool {
	t.Helper()
	ok, err := rig.enforcer.HasGroupingPolicy(sub, role, domain)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func (rig *invitationRig) pendingRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM organization_invitations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNormalizeEmail(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"Person@Example.COM":               "person@example.com",
		"  person@example.com\t":           "person@example.com",
		"first.last+tag@x.io":              "first.last+tag@x.io",
		"":                                 "",
		"   ":                              "",
		"nobody":                           "",
		"@example.com":                     "",
		"Person <p@example.com>":           "",
		"a@b.com, c@d.com":                 "",
		"a@b.com\nBcc: c@d.com":            "",
		strings.Repeat("a", 250) + "@b.co": "",
	} {
		if got := NormalizeEmail(in); got != want {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestInvitationRoutesAuthorization: who may create, list and revoke. The
// Owner invites to any organization role; an Organization Admin only to a
// role it holds every permission of (CanGrant); an Organization Manager
// holds no RoleBindings: Create; someone not in the organization is 403.
func TestInvitationRoutesAuthorization(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	if _, err := rig.enforcer.AddGroupingPolicy(subOrgManager, db.OrganizationManagerRole, orgDomain(t, rig.acme)); err != nil {
		t.Fatal(err)
	}
	owner := `{"email":"o@example.com","role":"` + db.OrganizationOwnerRole + `"}`
	admin := `{"email":"a@example.com","role":"` + db.OrganizationAdminRole + `"}`
	for _, c := range []struct {
		name, as, body string
		want           int
	}{
		{"owner invites an Owner", subAdmin, owner, http.StatusCreated},
		{"owner invites an Admin", subAdmin, admin, http.StatusCreated},
		{"admin invites an Admin", subInvAdmin, `{"email":"a2@example.com","role":"` + db.OrganizationAdminRole + `"}`, http.StatusCreated},
		{"admin cannot invite an Owner", subInvAdmin, `{"email":"o2@example.com","role":"` + db.OrganizationOwnerRole + `"}`, http.StatusForbidden},
		{"admin cannot invite a Provider Manager", subInvAdmin, `{"email":"p@example.com","role":"` + db.ProviderManagerRole + `"}`, http.StatusForbidden},
		{"manager holds no RoleBindings: Create", subOrgManager, `{"email":"m@example.com","role":"Contributor"}`, http.StatusForbidden},
		{"outsider", subNobody, `{"email":"n@example.com","role":"Contributor"}`, http.StatusForbidden},
		{"a global role is not grantable here", subAdmin, `{"email":"g@example.com","role":"` + db.AdminRole + `"}`, http.StatusUnprocessableEntity},
		{"an unknown role", subAdmin, `{"email":"u@example.com","role":"Wizard"}`, http.StatusUnprocessableEntity},
		{"not an email", subAdmin, `{"email":"nobody","role":"Contributor"}`, http.StatusUnprocessableEntity},
		{"an address with a display name", subAdmin, `{"email":"X <x@example.com>","role":"Contributor"}`, http.StatusUnprocessableEntity},
		{"a project that does not exist", subAdmin, `{"email":"q@example.com","role":"Contributor","project":"nope"}`, http.StatusNotFound},
	} {
		rec := rig.do(t, c.as, http.MethodPost, OrganizationsPath+"/acme/invitations", c.body)
		if rec.Code != c.want {
			t.Errorf("%s: POST = %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/nope/invitations", admin); rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
		t.Errorf("POST to an organization that does not exist = %d, want 403 or 404", rec.Code)
	}
	if got := len(rig.pending(t, subAdmin)); got != 3 {
		t.Errorf("%d invitations pending, want the 3 that were created", got)
	}
	for as, want := range map[string]int{subAdmin: 200, subInvAdmin: 200, subOrgManager: 403, subNobody: 403} {
		if rec := rig.do(t, as, http.MethodGet, OrganizationsPath+"/acme/invitations", ""); rec.Code != want {
			t.Errorf("GET invitations as %s = %d, want %d", as, rec.Code, want)
		}
	}
	// Revoking needs CanGrant on the role as well as RoleBindings: Delete.
	var ownerInv Invitation
	for _, inv := range rig.pending(t, subAdmin) {
		if inv.Role == db.OrganizationOwnerRole {
			ownerInv = inv
		}
	}
	path := OrganizationsPath + "/acme/invitations/" + ownerInv.ID
	for _, c := range []struct {
		as   string
		want int
	}{{subInvAdmin, 403}, {subOrgManager, 403}, {subNobody, 403}} {
		if rec := rig.do(t, c.as, http.MethodDelete, path, ""); rec.Code != c.want {
			t.Errorf("DELETE an Owner invitation as %s = %d, want %d", c.as, rec.Code, c.want)
		}
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Errorf("DELETE as the Owner = %d %s, want 204", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, path, ""); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE again = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/acme/invitations/not-a-uuid", ""); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE a malformed id = %d, want 404", rec.Code)
	}
}

// TestInvitationRevokeIsScopedToTheOrganization: an invitation of one
// organization is 404 under another's path, even for someone who owns both.
func TestInvitationRevokeIsScopedToTheOrganization(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	other := rig.createOrg(t, "other")
	inv := rig.invite(t, subAdmin, "acme", `{"email":"a@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/"+other+"/invitations/"+inv.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("DELETE under another organization = %d, want 404", rec.Code)
	}
	if rig.pendingRows(t) != 1 {
		t.Fatal("an invitation was deleted through another organization's path")
	}
}

// TestInvitationCreateRules: the email is stored lower-cased, a second
// invitation for the same place, email (in any case) and role is 409, a
// different role, place or email is not, and an expired one does not block
// a new one. The list shows pending ones only.
func TestInvitationCreateRules(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	proj := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"web","name":"Web"}`)
	if proj.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", proj.Code, proj.Body)
	}
	p := decodeProject(t, proj)
	first := rig.invite(t, subAdmin, "acme", `{"email":"  Invitee@Example.COM ","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if first.Email != inviteeMail || first.InvitedBy != subAdmin || first.ProjectID != nil {
		t.Fatalf("invitation = %+v, want email %s invited by %s with no project", first, inviteeMail, subAdmin)
	}
	if d := first.ExpiresAt.Sub(first.CreatedAt); d != 14*24*time.Hour {
		t.Fatalf("expires %v after creation, want 14 days", d)
	}
	rig.invite(t, subAdmin, "acme", `{"email":"INVITEE@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusConflict)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"Contributor","project":"`+p.ID+`"}`, http.StatusCreated)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"Contributor","project":"web"}`, http.StatusConflict)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.ProviderManagerRole+`"}`, http.StatusCreated)
	rig.invite(t, subAdmin, "acme", `{"email":"other@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if got := len(rig.pending(t, subAdmin)); got != 4 {
		t.Fatalf("%d pending, want 4", got)
	}
	// Another organization lists none of acme's.
	other := rig.createOrg(t, "other")
	rec := rig.do(t, subAdmin, http.MethodGet, OrganizationsPath+"/"+other+"/invitations", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"invitations":[]`) {
		t.Fatalf("GET another organization's invitations = %d %s, want an empty list", rec.Code, rec.Body)
	}

	// Past its expiry an invitation is not listed and does not block a new
	// one for the same key.
	rig.clock.add(InvitationTTL + time.Hour)
	if got := len(rig.pending(t, subAdmin)); got != 0 {
		t.Fatalf("%d pending after expiry, want 0", got)
	}
	again := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if again.ID == first.ID {
		t.Fatal("re-inviting after expiry kept the expired row")
	}
	if got := len(rig.pending(t, subAdmin)); got != 1 {
		t.Fatalf("%d pending after re-invite, want 1", got)
	}
}

// TestInvitationConvertsAtSignIn: a verified email matching in any case
// gets the binding and the invitation is gone, in invite-only and in open
// mode, for an organization role and for a project role; and it is one use
// only: the binding removed afterwards is not made again.
func TestInvitationConvertsAtSignIn(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		t.Run(mode, func(t *testing.T) {
			rig := newInvitationRig(t)
			proj := decodeProject(t, rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"web","name":"Web"}`))
			rig.invite(t, subAdmin, "acme", `{"email":"Invitee@Example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
			rig.invite(t, subInvAdmin, "acme", `{"email":"invitee@example.com","role":"Contributor","project":"web"}`, http.StatusCreated)
			rig.invite(t, subAdmin, "acme", `{"email":"someone-else@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)

			if got := rig.gate(mode, subInvitee, "INVITEE@example.COM"); got != 0 {
				t.Fatalf("gate = %d, want 0", got)
			}
			if !rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) {
				t.Error("the organization invitation made no binding")
			}
			if !rig.holds(t, subInvitee, "Contributor", proj.ID) {
				t.Error("the project invitation made no binding in the project's domain")
			}
			if rig.holds(t, subInvitee, "Contributor", orgDomain(t, rig.acme)) {
				t.Error("the project invitation was bound in the whole organization")
			}
			left := rig.pending(t, subAdmin)
			if len(left) != 1 || left[0].Email != "someone-else@example.com" {
				t.Fatalf("pending after conversion = %+v, want only the other email's", left)
			}
			// One use: remove the binding, sign in again, and it stays removed.
			if _, err := rig.enforcer.RemoveGroupingPolicy(subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)); err != nil {
				t.Fatal(err)
			}
			rig.gate(mode, subInvitee, inviteeMail)
			if rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) {
				t.Error("a used invitation bound the user a second time")
			}
		})
	}
}

// TestInvitationForABoundUser: someone who already holds a binding
// elsewhere gets the new one at their next sign-in, and a failure to read
// invitations does not refuse them (they are in already).
func TestInvitationForABoundUser(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	if _, err := rig.enforcer.AddGroupingPolicy(subInvitee, "Contributor", "11111111-1111-4111-8111-111111111111"); err != nil {
		t.Fatal(err)
	}
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if got := rig.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != 0 {
		t.Fatalf("gate = %d, want 0", got)
	}
	if !rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) {
		t.Error("a bound user was not given the invited role at sign-in")
	}
}

// TestInvitationDoesNotMatchAnUnverifiedEmail: with no verified email the
// invitation is neither converted nor consumed, in either mode: the user
// is refused in invite-only and let in without a binding in open.
func TestInvitationDoesNotMatchAnUnverifiedEmail(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if got := rig.gate(settings.SignupInviteOnly, subInvitee, ""); got != http.StatusForbidden {
		t.Fatalf("invite-only gate with no verified email = %d, want 403", got)
	}
	if got := rig.gate(settings.SignupOpen, subInvitee, ""); got != 0 {
		t.Fatalf("open gate with no verified email = %d, want 0", got)
	}
	if rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) || rig.pendingRows(t) != 1 {
		t.Fatalf("an unverified sign-in changed state: %d invitations left", rig.pendingRows(t))
	}
	// The converter itself refuses an empty email and an empty subject.
	for _, c := range [][2]string{{subInvitee, ""}, {subInvitee, "   "}, {"", inviteeMail}} {
		if n, err := rig.converter().ConvertInvitations(context.Background(), c[0], c[1]); n != 0 || err != nil {
			t.Errorf("ConvertInvitations(%q, %q) = %d, %v, want 0, nil", c[0], c[1], n, err)
		}
	}
	if rig.pendingRows(t) != 1 {
		t.Fatal("a refused conversion consumed the invitation")
	}
}

// TestInvitationVoidWhenTheInviterCanNoLongerGrant: the inviter's CanGrant
// is asked again at sign-in. An Organization Admin who was removed, or who
// was left with less than the role asks for, makes the invitation void: it
// is dropped, the user is not let in through it (invite-only), and a second
// invitation from someone who still can is still honoured in the same
// sign-in.
func TestInvitationVoidWhenTheInviterCanNoLongerGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		demote func(*testing.T, *invitationRig)
	}{
		{"removed", func(t *testing.T, rig *invitationRig) {
			if _, err := rig.enforcer.RemoveGroupingPolicy(subInvAdmin, db.OrganizationAdminRole, orgDomain(t, rig.acme)); err != nil {
				t.Fatal(err)
			}
		}},
		{"demoted to a role that cannot grant", func(t *testing.T, rig *invitationRig) {
			dom := orgDomain(t, rig.acme)
			if _, err := rig.enforcer.RemoveGroupingPolicy(subInvAdmin, db.OrganizationAdminRole, dom); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.enforcer.AddGroupingPolicy(subInvAdmin, db.OrganizationManagerRole, dom); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newInvitationRig(t)
			rig.invite(t, subInvAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
			tc.demote(t, rig)
			if got := rig.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != http.StatusForbidden {
				t.Fatalf("gate = %d, want 403: the invitation is void", got)
			}
			if rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) {
				t.Fatal("a void invitation made a binding")
			}
			if rig.pendingRows(t) != 0 {
				t.Fatal("a void invitation was kept; the design drops it")
			}
		})
	}

	// A void invitation does not stop a valid one for the same email.
	rig := newInvitationRig(t)
	rig.invite(t, subInvAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.ProviderManagerRole+`"}`, http.StatusCreated)
	if _, err := rig.enforcer.RemoveGroupingPolicy(subInvAdmin, db.OrganizationAdminRole, orgDomain(t, rig.acme)); err != nil {
		t.Fatal(err)
	}
	if got := rig.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != 0 {
		t.Fatalf("gate = %d, want 0 through the Owner's invitation", got)
	}
	if rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) || !rig.holds(t, subInvitee, db.ProviderManagerRole, orgDomain(t, rig.acme)) {
		t.Fatal("want the Owner's invitation honoured and the removed Admin's void")
	}
}

// TestConvertInvitationsCount: the count is of bindings made, so a void
// invitation is consumed but not counted, and the gate re-reads the
// bindings only for a count above zero.
func TestConvertInvitationsCount(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	rig.invite(t, subInvAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.ProviderManagerRole+`"}`, http.StatusCreated)
	if _, err := rig.enforcer.RemoveGroupingPolicy(subInvAdmin, db.OrganizationAdminRole, orgDomain(t, rig.acme)); err != nil {
		t.Fatal(err)
	}
	n, err := rig.converter().ConvertInvitations(context.Background(), subInvitee, inviteeMail)
	if err != nil || n != 1 {
		t.Fatalf("ConvertInvitations = %d, %v, want 1 (one bound, one void)", n, err)
	}
	if rig.pendingRows(t) != 0 {
		t.Fatal("an invitation survived")
	}
}

// TestExpiredAndRevokedInvitationsGrantNothing.
func TestExpiredAndRevokedInvitationsGrantNothing(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	expired := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	revoked := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.ProviderManagerRole+`"}`, http.StatusCreated)
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/acme/invitations/"+revoked.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatal(rec.Code, rec.Body)
	}
	// One second short of the expiry it still converts; past it, nothing.
	rig.clock.add(InvitationTTL + time.Second)
	if got := rig.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != http.StatusForbidden {
		t.Fatalf("gate = %d, want 403: expired and revoked grant nothing", got)
	}
	if rig.holds(t, subInvitee, db.OrganizationAdminRole, orgDomain(t, rig.acme)) || rig.holds(t, subInvitee, db.ProviderManagerRole, orgDomain(t, rig.acme)) {
		t.Fatal("an expired or revoked invitation made a binding")
	}
	_ = expired

	fresh := newInvitationRig(t)
	fresh.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	fresh.clock.add(InvitationTTL - time.Second)
	if got := fresh.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != 0 {
		t.Fatalf("gate = %d, want 0 one second before the expiry", got)
	}
}

// TestInvitationRace: many sign-ins for one invitation make one binding and
// exactly one of them consumes it.
func TestInvitationRace(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	const n = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	total := 0
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			c, err := rig.converter().ConvertInvitations(context.Background(), subInvitee, inviteeMail)
			if err != nil {
				t.Errorf("ConvertInvitations: %v", err)
			}
			mu.Lock()
			total += c
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if total != 1 {
		t.Errorf("%d sign-ins converted the invitation, want exactly 1", total)
	}
	rules, err := rig.enforcer.GetFilteredGroupingPolicy(0, subInvitee)
	if err != nil || len(rules) != 1 {
		t.Errorf("bindings of the invitee = %v (%v), want one", rules, err)
	}
	if rig.pendingRows(t) != 0 {
		t.Error("the invitation survived its conversion")
	}
}

// TestInvitationsGoWithTheirOrganizationAndProject: deleting a project
// takes its invitations, deleting the organization takes the rest.
func TestInvitationsGoWithTheirOrganizationAndProject(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	proj := decodeProject(t, rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"web","name":"Web"}`))
	rig.invite(t, subAdmin, "acme", `{"email":"a@example.com","role":"Contributor","project":"web"}`, http.StatusCreated)
	rig.invite(t, subAdmin, "acme", `{"email":"b@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if rec := rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+proj.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete project = %d %s", rec.Code, rec.Body)
	}
	if rig.pendingRows(t) != 1 {
		t.Fatalf("%d invitations after deleting the project, want 1", rig.pendingRows(t))
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/acme", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete organization = %d %s", rec.Code, rec.Body)
	}
	if rig.pendingRows(t) != 0 {
		t.Fatalf("%d invitations after deleting the organization, want 0", rig.pendingRows(t))
	}
}

// failingBind is bindings whose policy write fails, as when the store is
// down.
type failingBind struct{ CasbinAuthorizer }

func (failingBind) Bind(string, db.Scope, string, string) (bool, error) {
	return false, fmt.Errorf("%w: the store is down", db.ErrPolicyWrite)
}

// TestInvitationSurvivesAFailedPolicyWrite: a fault, unlike a void
// invitation, leaves the invitation pending so a later sign-in retries it,
// and the failure is returned (the gate answers 503).
func TestInvitationSurvivesAFailedPolicyWrite(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	c := Invitations{Store: sqlc.New(rig.pool), Bindings: failingBind{rig.authz}, Now: rig.clock.Now}
	n, err := c.ConvertInvitations(context.Background(), subInvitee, inviteeMail)
	if !errors.Is(err, db.ErrPolicyWrite) || n != 0 {
		t.Fatalf("ConvertInvitations = %d, %v, want 0 and a policy write error", n, err)
	}
	if rig.pendingRows(t) != 1 {
		t.Fatal("a failed policy write consumed the invitation")
	}
	if got := rig.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != 0 {
		t.Fatalf("the retry at the next sign-in = %d, want 0", got)
	}
}

// countingLock counts how often the binding lock is taken.
type countingLock struct {
	CasbinAuthorizer
	locks int
}

func (c *countingLock) Atomically(fn func() error) error {
	c.locks++
	return c.CasbinAuthorizer.Atomically(fn)
}

// TestSignInWithoutAnInvitationNeverTakesTheLock: the common path reads
// without the binding lock; one with an invitation takes it.
func TestSignInWithoutAnInvitationNeverTakesTheLock(t *testing.T) {
	t.Parallel()
	rig := newInvitationRig(t)
	l := &countingLock{CasbinAuthorizer: rig.authz}
	c := Invitations{Store: sqlc.New(rig.pool), Bindings: l, Now: rig.clock.Now}
	if n, err := c.ConvertInvitations(context.Background(), subInvitee, inviteeMail); n != 0 || err != nil || l.locks != 0 {
		t.Fatalf("no invitation: %d, %v, %d locks, want 0, nil, 0", n, err, l.locks)
	}
	rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	// A different email's invitation does not take it either.
	if _, err := c.ConvertInvitations(context.Background(), subInvitee, "someone-else@example.com"); err != nil || l.locks != 0 {
		t.Fatalf("other email: %v, %d locks, want none", err, l.locks)
	}
	if n, err := c.ConvertInvitations(context.Background(), subInvitee, inviteeMail); n != 1 || err != nil || l.locks != 1 {
		t.Fatalf("with an invitation: %d, %v, %d locks, want 1, nil, 1", n, err, l.locks)
	}
}
