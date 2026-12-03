package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"
	"time"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
)

// What core's sign-in keeps unexported, as the tests here read it. These are
// the wire values of core v0.5.0 (the store record fields and the attempt
// record), so a core change that moves one fails a sign-in test below
// rather than passing quietly.
const (
	stateTTL        = 10 * time.Minute
	attemptVerifier = "verifier"
	attemptNonce    = "nonce"
	sessionSub      = "sub"
	sessionName     = "name"
	sessionEmail    = "email"
	sessionAvatar   = "avatar"
)

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// validID reports whether id has the shape of a redis.Store id: 64
// lowercase hex characters.
func validID(id string) bool {
	if len(id) != 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// sessionData is the store record of s, the fields core reads back.
func sessionData(s *Session) map[string]string {
	return map[string]string{
		sessionSub:    s.UserID,
		sessionName:   s.Name,
		sessionEmail:  s.Email,
		sessionAvatar: s.Avatar,
	}
}

// TestCookieNamesAreCores pins the cookie names huddle-go has always used to
// the names core derives from the cookie prefix "huddle", so a session cookie
// minted before the move still names the same cookie, and the router reads
// the cookie sign-in writes.
func TestCookieNamesAreCores(t *testing.T) {
	t.Parallel()
	n := coreserver.NewNames("huddle", "huddle")
	if n.SessionCookie != SessionCookie || n.StateCookie != StateCookie {
		t.Fatalf("core names = %q and %q, want %q and %q", n.SessionCookie, n.StateCookie, SessionCookie, StateCookie)
	}
	if n.App != "huddle" {
		t.Fatalf("core names the app %q, want huddle", n.App)
	}
}

// gateStatus runs the sign-in gate for sub with a verified email (or "") and
// returns the status core answers with: 0 admitted, 403 refused, 503 when
// the gate could not decide.
func gateStatus(g *SignInGate, sub, email string) int {
	err := g.SignIn(context.Background(), Identity{Sub: sub, Email: email})
	switch {
	case err == nil:
		return 0
	case errors.Is(err, ErrSignInRefused):
		return http.StatusForbidden
	default:
		return http.StatusServiceUnavailable
	}
}
