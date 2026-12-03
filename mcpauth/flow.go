package mcpauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/url"
)

// Pending is what the caller keeps between StartAuth and Complete (Redis, bound
// to user, project and server, single use, 10 minutes). The Verifier is a
// secret.
type Pending struct {
	ServerID string
	State    string
	Verifier string
	// RedirectURI, when set, is the redirect URI the sign-in was started with.
	// Complete refuses (ErrRedirectChanged) if the registration it loads under
	// the lock has another, so a registration replaced since is never used to
	// exchange a code issued for the old redirect URI.
	RedirectURI string
}

func randomString(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Challenge is the PKCE S256 challenge of a verifier.
func Challenge(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// NewVerifier returns a fresh PKCE verifier.
func NewVerifier() (string, error) { return randomString(48) }

// StartAuth builds the authorization URL for a server set up with Setup. It
// uses PKCE S256, the RFC 8707 resource parameter and the stored scope, with
// a state and verifier of its own making.
func (c *Client) StartAuth(ctx context.Context, serverID string) (string, Pending, error) {
	verifier, err := NewVerifier()
	if err != nil {
		return "", Pending{}, err
	}
	state, err := randomString(24)
	if err != nil {
		return "", Pending{}, err
	}
	u, err := c.BuildAuthURL(ctx, serverID, state, verifier)
	if err != nil {
		return "", Pending{}, err
	}
	return u, Pending{ServerID: serverID, State: state, Verifier: verifier}, nil
}

// BuildAuthURL is StartAuth with the caller's state and verifier, for a
// caller that keeps them under a state it chose (the state must be
// unguessable: it is the key of the caller's single-use record).
func (c *Client) BuildAuthURL(ctx context.Context, serverID, state, verifier string) (string, error) {
	st, err := c.store.Load(ctx, serverID)
	if err != nil {
		return "", err
	}
	if st.ClientID == "" || st.AuthorizationEndpoint == "" {
		return "", errors.New("mcpauth: server is not set up")
	}
	if state == "" || verifier == "" {
		return "", errors.New("mcpauth: state and verifier are required")
	}
	u, err := url.Parse(st.AuthorizationEndpoint)
	if err != nil {
		return "", errors.New("mcpauth: bad authorization endpoint")
	}
	if err := c.vet(u); err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", st.ClientID)
	q.Set("redirect_uri", st.RedirectURI)
	q.Set("code_challenge", Challenge(verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("resource", st.Resource)
	if st.Scope != "" {
		q.Set("scope", st.Scope)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Complete finishes the flow: it refuses a returned state that is not
// p.State, then exchanges the code (with the PKCE verifier and the resource)
// and stores the tokens. The caller must have consumed p from its single-use
// store already.
func (c *Client) Complete(ctx context.Context, p Pending, gotState, code string) error {
	if p.State == "" || subtle.ConstantTimeCompare([]byte(p.State), []byte(gotState)) != 1 {
		return ErrStateMismatch
	}
	if code == "" {
		return errors.New("mcpauth: no authorization code")
	}
	// Hold the lock so a refresh cannot interleave with the exchange's save.
	unlock, err := c.store.Lock(ctx, p.ServerID)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := c.store.Load(ctx, p.ServerID)
	if err != nil {
		return err
	}
	if p.RedirectURI != "" && st.RedirectURI != p.RedirectURI {
		return ErrRedirectChanged
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {code},
		"redirect_uri": {st.RedirectURI}, "code_verifier": {p.Verifier},
		"resource": {st.Resource},
	}
	tr, err := c.tokenRequest(ctx, st, form)
	if err != nil {
		return err
	}
	c.apply(st, tr)
	return c.store.Save(ctx, p.ServerID, st)
}
