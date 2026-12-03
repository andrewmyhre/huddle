package server

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// Sign-in, sessions and logout are go-web-base core's (IMM-2283): the
// Google OIDC flow with its state cookie, PKCE, nonce and ID-token
// verification, session-id rotation, the session store and the logout
// operation. What stays here is huddle-go's policy, as the two hooks core
// takes in Auth.WithSignIn: SignInGate.SignIn decides who may sign in, and
// SignInGate.OnSignedIn writes the user directory for those who did.
// GET /api/v1/me stays in me.go (its body has multiple_organizations,
// which core's does not), so the router serves core's logout and this
// package's /me under the same wire paths as before.

// Auth is core's sign-in flow.
type Auth = coreserver.Auth

// Google is core's Google OIDC client; NewGoogle and GoogleConfig build it.
type (
	Google       = coreserver.Google
	GoogleConfig = coreserver.GoogleConfig
	// Identity is what a verified ID token says about the user.
	Identity = coreserver.Identity
)

// NewGoogle builds the Google sign-in client.
var NewGoogle = coreserver.NewGoogle

const (
	// AuthStartPath is where a browser goes to begin Google sign-in.
	AuthStartPath = coreserver.AuthStartPath
	// AuthCallbackPath is where Google sends the browser back. Its absolute
	// form must be a redirect URI registered with the Google OAuth client.
	AuthCallbackPath = coreserver.AuthCallbackPath
	// AfterSignInPath is where the browser lands once signed in.
	AfterSignInPath = coreserver.AfterSignInPath
	// LogoutPath ends the session. It is an XHR call through the generated
	// client, not a browser redirect, so it is under the API prefix (core's
	// path with APIPrefix in front, as app.Options.APIPrefix does).
	LogoutPath = APIPrefix + coreserver.LogoutPath

	// SessionCookie is the name of the cookie that carries the session id,
	// and StateCookie of the one that binds a sign-in attempt to its
	// browser. They are what coreserver.NewNames("huddle", "huddle") gives,
	// the names huddle-go has always used (signin_names_test.go).
	SessionCookie = "huddle_session"
	StateCookie   = "huddle_oauth_state"

	// SessionTTL is how long a session lasts, fixed from sign-in.
	SessionTTL = coreserver.SessionTTL

	// signInObject and signInDomain are the object and domain of the rbac
	// line core logs for each sign-in decision.
	signInObject = "sign-in"
	signInDomain = "*"

	// blockedTimeout bounds the blocked read at sign-in.
	blockedTimeout = 3 * time.Second
)

// SessionStore keeps server-side records under opaque random ids. It is
// core's: core's session middleware resolves the huddle_session cookie
// against it for every request, and core's sign-in writes the records.
// *redis.Store implements it.
type SessionStore = coreserver.SessionStore

// Session is the signed-in user for the duration of one request: core's.
type Session = coreserver.Session

// LogoutInput, LogoutOutput are core's logout operation's types.
type (
	LogoutInput  = coreserver.LogoutInput
	LogoutOutput = coreserver.LogoutOutput
)

// ErrSignInRefused is what SignIn returns to refuse a subject: core answers
// 403 with a page that gives no reason. Any other error is 503.
var ErrSignInRefused = coreserver.ErrSignInRefused

// NewAuth builds core's sign-in flow with huddle-go's gate and directory
// write. sessions holds the signed-in sessions and attempts the one-shot
// sign-in attempts. clientSecret is redacted from any error logged.
func NewAuth(google *Google, sessions, attempts SessionStore, gate *SignInGate, log *zap.Logger, clientSecret string) *Auth {
	return coreserver.NewAuth(google, sessions, attempts, gate.bindings, log, clientSecret,
		coreserver.NewNames("huddle", "huddle")).WithSignIn(gate.SignIn, gate.OnSignedIn)
}

// FirstAdminClaimer is the one-time first-sign-in Admin (IMM-2246).
// ClaimFirstAdmin binds sub as the global Admin if the instance has never
// had one, and reports whether it did; once it has reported true, no later
// call does, whatever happens to the Admin binding (db.Bootstrap).
type FirstAdminClaimer interface {
	ClaimFirstAdmin(ctx context.Context, sub string) (bool, error)
}

// InvitationConverter turns the pending invitations for a verified email
// into bindings for sub (IMM-2248). It reports how many it consumed.
type InvitationConverter interface {
	ConvertInvitations(ctx context.Context, sub, email string) (int, error)
}

// SignInGate is huddle-go's sign-in policy, handed to core as its SignIn and
// OnSignedIn hooks (NewAuth). Build it with NewSignInGate and the With*
// methods; each may be left out, and a missing one switches that step off.
type SignInGate struct {
	bindings RoleBindings
	// users is the user directory OnSignedIn records into; nil records
	// nothing.
	users UserRecorder
	// bootstrap makes the first sign-in on a never-bootstrapped instance
	// the global Admin; nil disables that step.
	bootstrap FirstAdminClaimer
	// bootstrapped is set once a claim has succeeded or lost, and never
	// reset: the instance cannot become un-bootstrapped.
	bootstrapped atomic.Bool
	// invitations converts pending invitations at sign-in; nil disables
	// step 3 of the gate.
	invitations InvitationConverter
	// signup is the sign-up switch: settings.SignupOpen, or anything else for
	// invite-only, the fail-closed reading.
	signup string
	// blocklist is asked first at sign-in; nil refuses nobody for being
	// blocked.
	blocklist SignInBlocklist
	log       *zap.Logger
}

// NewSignInGate returns the gate. bindings says who holds a role binding;
// a nil bindings refuses everyone (fail closed, 503). log may be nil.
func NewSignInGate(bindings RoleBindings, log *zap.Logger) *SignInGate {
	if log == nil {
		log = zap.NewNop()
	}
	return &SignInGate{bindings: bindings, log: log}
}

// WithBootstrap enables the bootstrap step. Without it no sign-in is ever
// made Admin; HUDDLE_ADMIN_SUB still binds at startup.
func (g *SignInGate) WithBootstrap(c FirstAdminClaimer) *SignInGate {
	g.bootstrap = c
	return g
}

// WithInvitations enables the invitations step.
func (g *SignInGate) WithInvitations(c InvitationConverter) *SignInGate {
	g.invitations = c
	return g
}

// WithSignup sets the sign-up switch: settings.SignupOpen or
// settings.SignupInviteOnly. Any other value reads as invite-only.
func (g *SignInGate) WithSignup(mode string) *SignInGate {
	g.signup = mode
	return g
}

// WithBlocked makes the gate refuse a blocked subject, 403, before
// anything else (step 1 of docs/self-service-organizations.md 2.3). A
// failed read is 503: fail closed. Without it nobody is refused for being
// blocked.
func (g *SignInGate) WithBlocked(b SignInBlocklist) *SignInGate {
	g.blocklist = b
	return g
}

// WithUsers makes OnSignedIn record the user's claims in users (the user
// directory, IMM-2202). Without it nothing is recorded.
func (g *SignInGate) WithUsers(users UserRecorder) *SignInGate {
	g.users = users
	return g
}

// errGateUnavailable is returned when the gate cannot decide; core answers
// 503, so the user can try again.
var errGateUnavailable = errors.New("sign-in gate cannot decide")

// SignIn decides whether id may sign in at all, in the order of
// docs/self-service-organizations.md 2.3. It is core's SignIn hook.
//
//  0. a subject holding a binding is let in, except that a binding in a
//     personal organization does not count (IMM-2735). A global binding
//     is answered from memory alone, so a database failure cannot refuse
//     an Admin; any other binding costs one read of which domains are
//     personal (a failed read is 503). The database is otherwise not
//     touched for them, except to convert an invitation for their
//     verified email, step 3; the steps below are for the rest.
//  1. blocked: a blocked subject is refused, in both modes, before
//     anything else (IMM-2256). A failed read is 503.
//  2. bootstrap: on an instance that has never had a global Admin, sub is
//     bound Admin and let in. The fact is recorded once and never cleared.
//  3. invitations: every pending invitation for sub's verified email
//     becomes a binding, bound as its inviter, who must still be able to
//     grant it (in open mode a failed read is logged and treated as no
//     invitation; in invite-only it is 503). The email is empty unless
//     Google verified it, and then matches nothing. A subject that is
//     already bound is converted too (an invitation to a second
//     organization), but a failure there is logged and does not refuse
//     them.
//  4. open: everyone else is let in, bound or not.
//  5. invite-only: only a subject that holds a binding (after step 3).
//
// Step 1 runs before step 0's binding read, so a block holds for a bound
// subject too. It returns nil to let the user in, ErrSignInRefused for a
// refusal and another error when the bindings or the bootstrap record
// cannot be read (fail closed). Core logs the one rbac line.
func (g *SignInGate) SignIn(ctx context.Context, id Identity) error {
	sub, email := id.Sub, id.Email
	rid := RequestIDFromContext(ctx)
	if g.bindings == nil {
		g.log.Error("sign-in has no role bindings to check; refusing everyone", zap.String("request_id", rid))
		return errGateUnavailable
	}

	// 1. Blocked, first of all: before the bindings, the bootstrap and the
	// invitations, in both modes. It reads the database, not the guard's
	// cached set, so a block holds on the very next sign-in on any replica.
	if g.blocklist != nil {
		bctx, cancel := context.WithTimeout(ctx, blockedTimeout)
		blocked, err := g.blocklist.IsSubjectBlocked(bctx, sub)
		cancel()
		if err != nil {
			g.log.Warn("read whether the subject is blocked", zap.String("request_id", rid), zap.Error(err))
			return errGateUnavailable
		}
		if blocked {
			g.log.Info("blocked user refused at sign-in", zap.String("user_sub", sub), zap.String("request_id", rid))
			return ErrSignInRefused
		}
	}

	// A subject that holds a binding is let in under every mode, so this
	// is read first: sign-in for a bound user never touches the bootstrap
	// table. A global binding is read from memory alone, so a database
	// blip cannot refuse an existing Admin; a binding elsewhere also asks
	// which domains are personal, and those do not count (IMM-2735). A
	// bound subject cannot be the first Admin either, since the instance
	// has a binding already.
	bound, err := g.bindings.HasRoleBinding(sub)
	if err != nil {
		g.log.Warn("read role bindings", zap.String("request_id", rid), zap.Error(err))
		return errGateUnavailable
	}
	if bound {
		// Already in, so a failure here is logged, never a refusal.
		if _, err := g.convertInvitations(ctx, sub, email); err != nil {
			g.log.Warn("convert invitations for a bound subject", zap.String("request_id", rid), zap.Error(err))
		}
		return nil
	}

	// 2. Bootstrap, for an unbound subject. Once this process has seen the
	// instance bootstrapped (a claim won or lost, never an error) the flag
	// stays set and the table is not touched again.
	if g.bootstrap != nil && !g.bootstrapped.Load() {
		won, err := g.bootstrap.ClaimFirstAdmin(ctx, sub)
		if err != nil {
			g.log.Warn("claim first admin", zap.String("request_id", rid), zap.Error(err))
			return errGateUnavailable
		}
		g.bootstrapped.Store(true)
		if won {
			g.log.Info("first sign-in bound as the global Admin", zap.String("user_sub", sub), zap.String("request_id", rid))
			return nil
		}
	}

	// 3. Invitations, in both modes. A failure fails closed: the subject
	// may hold a binding the failure kept from being written.
	n, err := g.convertInvitations(ctx, sub, email)
	if err != nil {
		g.log.Warn("convert invitations", zap.String("request_id", rid), zap.Error(err))
		if g.signup != settings.SignupOpen {
			return errGateUnavailable
		}
		// Open mode lets an unbound user in anyway, so a failed read is
		// treated as no invitation; it converts at the next sign-in.
		n = 0
	}
	if n > 0 {
		bound, err = g.bindings.HasRoleBinding(sub)
		if err != nil {
			g.log.Warn("read role bindings after invitations", zap.String("request_id", rid), zap.Error(err))
			return errGateUnavailable
		}
		if bound {
			g.log.Info("signed in through an invitation", zap.String("user_sub", sub), zap.Int("invitations", n), zap.String("request_id", rid))
			return nil
		}
	}

	// 4. Open.
	if g.signup == settings.SignupOpen {
		return nil
	}

	// 5. Invite-only: the subject holds no binding, so refuse.
	return ErrSignInRefused
}

// convertInvitations runs step 3 of the gate. email is the verified email
// or "": an empty one matches nothing.
func (g *SignInGate) convertInvitations(ctx context.Context, sub, email string) (int, error) {
	if g.invitations == nil || email == "" {
		return 0, nil
	}
	return g.invitations.ConvertInvitations(ctx, sub, email)
}

// OnSignedIn is core's OnSignedIn hook: it writes a signed-in user's claims
// to the directory. Only someone let in is recorded: the directory names
// people who have signed in, never a refused account. It cannot refuse the
// sign-in (core's hook has no error return) and core logs nothing for it,
// so it logs its own failure: the directory is for showing names, and a
// failure leaves the last row (or the raw subject) shown until the next
// sign-in.
func (g *SignInGate) OnSignedIn(ctx context.Context, id Identity) {
	if g.users == nil {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	name := firstRunes(id.Name, MaxNameLength)
	if err := g.users.UpsertUser(wctx, sqlc.UpsertUserParams{Subject: id.Sub, Name: name, Email: id.Email, Picture: id.Picture}); err != nil {
		g.log.Warn("record user in the directory", zap.String("user_sub", id.Sub), zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	}
}
