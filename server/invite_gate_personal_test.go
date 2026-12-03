package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/settings"
)

// IMM-2735: in invite-only mode a binding in a personal organization (or a
// project in one) is not an invitation. Every site that counts bindings for
// the gate goes through CasbinAuthorizer.HasInvitedBinding: SignInGate.SignIn
// steps 1 and 3 (HasRoleBinding) and OrganizationAPI.Create (HasBinding).
// GET /me and the guard read bindings to list or authorize and do not gate.

const (
	pgPersonalOrg  = "ee000000-0000-4000-8000-0000000000e1"
	pgPersonalProj = "ee000000-0000-4000-8000-0000000000e2"
	pgTeamOrg      = "ee000000-0000-4000-8000-0000000000e3"
	pgTeamProj     = "ee000000-0000-4000-8000-0000000000e4"
	pgOnlyPersonal = "200000000000000000001"
	pgOnlyPProject = "200000000000000000002"
	pgInvitedOrg   = "200000000000000000003"
	pgInvitedProj  = "200000000000000000004"
	pgBoth         = "200000000000000000005"
)

// fakePersonal is a PersonalDomainFinder over a fixed set of personal domains.
type fakePersonal struct {
	set   map[string]bool
	err   error
	calls int
}

func (f *fakePersonal) PersonalDomains(_ context.Context, domains []string) ([]string, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	var out []string
	for _, d := range domains {
		if f.set[d] {
			out = append(out, d)
		}
	}
	return out, nil
}

func inviteGateRig(t *testing.T) (CasbinAuthorizer, *fakePersonal) {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	personal := orgDomain(t, pgPersonalOrg)
	for _, g := range [][3]string{
		{pgOnlyPersonal, db.OrganizationOwnerRole, personal},
		{pgOnlyPProject, "Contributor", pgPersonalProj},
		{pgInvitedOrg, db.OrganizationManagerRole, orgDomain(t, pgTeamOrg)},
		{pgInvitedProj, "Contributor", pgTeamProj},
		{pgBoth, db.OrganizationOwnerRole, personal},
		{pgBoth, db.OrganizationManagerRole, orgDomain(t, pgTeamOrg)},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakePersonal{set: map[string]bool{personal: true, pgPersonalProj: true}}
	return CasbinAuthorizer{Enforcer: e, Personal: f}, f
}

// TestInviteOnlySignInIgnoresPersonalBindings (gate step 1): only a personal
// binding is refused in invite-only mode, and still let in in open mode; an
// invited one, or one with an invited binding beside the personal one, is let in.
func TestInviteOnlySignInIgnoresPersonalBindings(t *testing.T) {
	t.Parallel()
	authz, _ := inviteGateRig(t)
	for sub, want := range map[string]int{
		pgOnlyPersonal: http.StatusForbidden,
		pgOnlyPProject: http.StatusForbidden,
		pgInvitedOrg:   0,
		pgInvitedProj:  0,
		pgBoth:         0,
	} {
		g := NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly)
		if got := gateStatus(g, sub, ""); got != want {
			t.Errorf("invite-only sign-in of %s = %d, want %d", sub, got, want)
		}
	}
	open := NewSignInGate(authz, nil).WithSignup(settings.SignupOpen)
	if got := gateStatus(open, pgOnlyPersonal, ""); got != 0 {
		t.Errorf("open sign-in of a personal-only user = %d, want 0", got)
	}
}

// TestInviteOnlySignInAfterInvitationsIgnoresPersonal (gate step 3): a
// conversion that reports one invitation does not let a personal-only
// subject in unless a binding the invitation made counts.
func TestInviteOnlySignInAfterInvitationsIgnoresPersonal(t *testing.T) {
	t.Parallel()
	authz, _ := inviteGateRig(t)
	c := &fakeConverter{n: 1}
	g := NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly).WithInvitations(c)
	if got := gateStatus(g, pgOnlyPersonal, "a@example.com"); got != http.StatusForbidden {
		t.Errorf("personal-only sign-in after an invitation that bound nothing = %d, want 403", got)
	}
	if len(c.calls) != 1 {
		t.Fatalf("converter calls %v, want 1 (step 3 must have run)", c.calls)
	}
	// The converter then binds the subject in a team organization, as a real
	// conversion does.
	bind := &bindingConverter{authz: authz, sub: pgOnlyPersonal, domain: orgDomain(t, pgTeamOrg)}
	g = NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly).WithInvitations(bind)
	if got := gateStatus(g, pgOnlyPersonal, "a@example.com"); got != 0 {
		t.Errorf("sign-in after an invitation that bound a team organization = %d, want 0", got)
	}
}

type bindingConverter struct {
	authz  CasbinAuthorizer
	sub    string
	domain string
}

func (b *bindingConverter) ConvertInvitations(context.Context, string, string) (int, error) {
	_, err := b.authz.Enforcer.AddGroupingPolicy(b.sub, db.OrganizationManagerRole, b.domain)
	return 1, err
}

// TestInviteOnlySignInFailsClosedOnPersonalReadError: when the personal
// domains cannot be read the gate does not let the subject in.
func TestInviteOnlySignInFailsClosedOnPersonalReadError(t *testing.T) {
	t.Parallel()
	authz, f := inviteGateRig(t)
	f.err = errors.New("database down")
	g := NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly)
	if got := gateStatus(g, pgInvitedOrg, ""); got != http.StatusServiceUnavailable {
		t.Errorf("sign-in with the personal read failing = %d, want 503", got)
	}
}

// TestInviteOnlyCreateOrganizationIgnoresPersonalBindings (POST /orgs): the
// same rule at the second site, and the helper the ensure route calls.
func TestInviteOnlyCreateOrganizationIgnoresPersonalBindings(t *testing.T) {
	t.Parallel()
	authz, _ := inviteGateRig(t)
	for sub, want := range map[string]bool{
		pgOnlyPersonal: false, pgOnlyPProject: false,
		pgInvitedOrg: true, pgInvitedProj: true, pgBoth: true,
	} {
		if got, err := authz.HasBinding(sub); err != nil || got != want {
			t.Errorf("HasBinding(%s) = %v, %v; want %v", sub, got, err, want)
		}
		api := NewOrganizationAPI(newMemOrgs(), authz, authz, nil).WithSignup(settings.SignupInviteOnly)
		ctx := noteRequestSession(context.Background(), &Session{UserID: sub})
		_, err := api.Create(ctx, &CreateOrganizationInput{})
		var se huma.StatusError
		refused := errors.As(err, &se) && se.GetStatus() == http.StatusForbidden
		if refused == want {
			t.Errorf("invite-only Create as %s: err %v, refused %v, want refused %v", sub, err, refused, !want)
		}
	}
}

// TestHasInvitedBindingRefusesWithoutFinder: db.HasInvitedBinding with no
// finder refuses rather than counting everything.
func TestHasInvitedBindingRefusesWithoutFinder(t *testing.T) {
	t.Parallel()
	authz, _ := inviteGateRig(t)
	if ok, err := db.HasInvitedBinding(context.Background(), authz.Enforcer, nil, pgInvitedOrg); ok || !errors.Is(err, db.ErrNoPersonalDomains) {
		t.Errorf("no finder = %v, %v; want false, ErrNoPersonalDomains", ok, err)
	}
	for _, sub := range []string{"", db.AdminRole} {
		if ok, err := db.HasInvitedBinding(context.Background(), authz.Enforcer, authz.Personal, sub); ok || err == nil {
			t.Errorf("subject %q = %v, %v; want a refusal", sub, ok, err)
		}
	}
}

// TestGlobalBindingNeedsNoDatabase: a global Admin signs in even when the
// personal domains cannot be read, and the finder is never asked for them.
func TestGlobalBindingNeedsNoDatabase(t *testing.T) {
	t.Parallel()
	authz, f := inviteGateRig(t)
	const admin = "200000000000000000009"
	if _, err := authz.Enforcer.AddGroupingPolicy(admin, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	f.err = errors.New("database down")
	g := NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly)
	if got := gateStatus(g, admin, ""); got != 0 {
		t.Errorf("global Admin sign-in with the personal read failing = %d, want 0", got)
	}
	if f.calls != 0 {
		t.Errorf("finder asked %d times for a global binding, want 0", f.calls)
	}
}

// TestNilPersonalFinderRefuses: a CasbinAuthorizer built without a finder
// refuses every gate read rather than counting every binding.
func TestNilPersonalFinderRefuses(t *testing.T) {
	t.Parallel()
	authz, _ := inviteGateRig(t)
	authz.Personal = nil
	if ok, err := authz.HasInvitedBinding(pgInvitedOrg); ok || !errors.Is(err, db.ErrNoPersonalDomains) {
		t.Errorf("nil Personal = %v, %v; want false, ErrNoPersonalDomains", ok, err)
	}
	g := NewSignInGate(authz, nil).WithSignup(settings.SignupInviteOnly)
	if got := gateStatus(g, pgInvitedOrg, ""); got != http.StatusServiceUnavailable {
		t.Errorf("sign-in with a nil finder = %d, want 503", got)
	}
}
