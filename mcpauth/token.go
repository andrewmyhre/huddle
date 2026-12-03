package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Scope        string `json:"scope"`
}

// OAuthError is an authorization server's refusal: the HTTP status and the
// RFC 6749 / RFC 7591 error body fields. Error() carries only the status and
// the short error code, never the description, so wrapping it into a log line
// or another error cannot spread a remote host's free text. Description is for
// the caller that shows it as plain text (already capped and stripped of
// control characters by parseOAuthError).
type OAuthError struct {
	Status      int
	Code        string // the "error" field, restricted to token characters
	Description string // the "error_description" field, sanitised and capped
}

func (e *OAuthError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("mcpauth: authorization server refused (%d %s)", e.Status, safeCode(e.Code))
	}
	return fmt.Sprintf("mcpauth: authorization server refused (%d)", e.Status)
}

// MaxErrorDescription is the most characters of error_description kept.
const MaxErrorDescription = 500

// oauthErrorBody is the part of a refusal the package reads.
type oauthErrorBody struct {
	Error       any `json:"error"`
	Description any `json:"error_description"`
}

// parseOAuthError reads a refusal body defensively: it is untrusted, so
// non-JSON or odd types give empty fields, the code must look like a code, and
// the description is stripped of control characters and cut to
// MaxErrorDescription characters.
func parseOAuthError(status int, body []byte) *OAuthError {
	e := &OAuthError{Status: status}
	var b oauthErrorBody
	if json.Unmarshal(body, &b) != nil {
		return e
	}
	if code, ok := b.Error.(string); ok && code != "" && safeCode(code) == code {
		e.Code = code
	}
	if d, ok := b.Description.(string); ok {
		e.Description = cleanText(d, MaxErrorDescription)
	}
	return e
}

// cleanText drops control and unprintable characters, collapses whitespace
// runs to one space, trims, and keeps at most max characters.
func cleanText(s string, max int) string {
	var sb strings.Builder
	n := 0
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = n > 0
			continue
		}
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			continue
		}
		if n >= max {
			break
		}
		if space {
			sb.WriteByte(' ')
			n++
			space = false
			if n >= max {
				break
			}
		}
		sb.WriteRune(r)
		n++
	}
	return sb.String()
}

func safeCode(s string) string {
	if len(s) > 40 {
		s = s[:40]
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return "invalid"
		}
	}
	return s
}

// tokenRequest posts form to the token endpoint with the client's credentials.
func (c *Client) tokenRequest(ctx context.Context, st *State, form url.Values) (*tokenResponse, error) {
	hdr := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}, "Accept": {"application/json"}}
	c.clientAuth(st, form, hdr)
	r, err := c.do(ctx, http.MethodPost, st.TokenEndpoint, hdr, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	if r.status != http.StatusOK {
		return nil, parseOAuthError(r.status, r.body)
	}
	var tr tokenResponse
	_ = json.Unmarshal(r.body, &tr)
	if tr.AccessToken == "" {
		return nil, errors.New("mcpauth: token endpoint returned no access_token")
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "bearer") {
		return nil, errors.New("mcpauth: token endpoint returned a non-bearer token")
	}
	return &tr, nil
}

func (c *Client) clientAuth(st *State, form url.Values, hdr http.Header) {
	switch st.AuthMethod {
	case "client_secret_basic":
		req := &http.Request{Header: http.Header{}}
		req.SetBasicAuth(url.QueryEscape(st.ClientID), url.QueryEscape(st.ClientSecret))
		hdr.Set("Authorization", req.Header.Get("Authorization"))
	case "client_secret_post":
		form.Set("client_id", st.ClientID)
		form.Set("client_secret", st.ClientSecret)
	default:
		form.Set("client_id", st.ClientID)
	}
}

// apply stores a token response in st. A refresh response without a new
// refresh token keeps the old one.
func (c *Client) apply(st *State, tr *tokenResponse) {
	st.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" {
		st.RefreshToken = tr.RefreshToken
	}
	st.Expiry = time.Time{}
	if tr.ExpiresIn > 0 {
		st.Expiry = c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
	}
}

func (c *Client) fresh(st *State) bool {
	if st.AccessToken == "" {
		return false
	}
	return st.Expiry.IsZero() || c.now().Add(c.skew).Before(st.Expiry)
}

// AccessToken returns a usable access token for serverID, refreshing it first
// when it expires within the skew. A failed refresh returns ErrNeedsAuth (the
// grant is dead) or ErrRefreshUnavailable (try again later).
func (c *Client) AccessToken(ctx context.Context, serverID string) (string, error) {
	st, err := c.store.Load(ctx, serverID)
	if errors.Is(err, ErrNotFound) {
		return "", fmt.Errorf("%w: not connected", ErrNeedsAuth)
	}
	if err != nil {
		return "", err
	}
	if c.fresh(st) {
		return st.AccessToken, nil
	}
	return c.Refresh(ctx, serverID, st.AccessToken)
}

// transient reports whether err may pass by itself: a transport failure, a
// 408 or 429, or a 5xx.
func transient(err error) bool {
	var tp *transportError
	if errors.As(err, &tp) {
		return true
	}
	var te *OAuthError
	if errors.As(err, &te) {
		return te.Status == http.StatusRequestTimeout || te.Status == http.StatusTooManyRequests || te.Status >= 500
	}
	return false
}

// Refresh refreshes under the per-server lock. rejected is the access token the
// caller just saw refused (a 401), or "" for an early refresh: if another
// caller already replaced it, that newer token is returned without a second
// round trip to the authorization server. A caller that gets a 401 from the MCP
// server MUST pass the access token it just used as rejected: with "" a token
// that is fresh by the clock is returned unchanged and the 401 repeats.
//
// Rotation: when the server rotates refresh tokens, the old one dies at the
// first successful refresh. The lock serialises refreshes across pods, and a
// failed save is retried once (see below), but a crash between the response
// and the save still loses the grant; ErrNeedsAuth on the next call is how
// that shows up.
func (c *Client) Refresh(ctx context.Context, serverID, rejected string) (string, error) {
	unlock, err := c.store.Lock(ctx, serverID)
	if err != nil {
		return "", err
	}
	defer unlock()
	st, err := c.store.Load(ctx, serverID)
	if errors.Is(err, ErrNotFound) {
		return "", fmt.Errorf("%w: not connected", ErrNeedsAuth)
	}
	if err != nil {
		return "", err
	}
	if c.fresh(st) && st.AccessToken != rejected {
		return st.AccessToken, nil
	}
	if st.RefreshToken == "" {
		return "", fmt.Errorf("%w: no refresh token", ErrNeedsAuth)
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {st.RefreshToken}, "resource": {st.Resource}}
	tr, err := c.tokenRequest(ctx, st, form)
	if err != nil {
		if transient(err) {
			return "", fmt.Errorf("%w: %w", ErrRefreshUnavailable, err)
		}
		// Everything else will not pass by retrying, and the remedy is to
		// connect again (or fix the server's configuration): a refusal
		// (400, 401, 403, 404, any other 4xx), a 200 with no access token or a
		// non-bearer one, a blocked URL. The cause stays identifiable with
		// errors.Is (ErrBlockedURL) and errors.As (OAuthError).
		return "", fmt.Errorf("%w: %w", ErrNeedsAuth, err)
	}
	c.apply(st, tr)
	// The authorization server may have rotated the refresh token, so the old
	// one can already be dead. If it cannot be saved the grant is lost; retry
	// once before saying so.
	if err := c.store.Save(ctx, serverID, st); err != nil {
		if err2 := c.store.Save(ctx, serverID, st); err2 != nil {
			return "", fmt.Errorf("mcpauth: saving the refreshed tokens failed twice, the refresh token may be lost and the server may need to be reconnected: %w", err2)
		}
	}
	return st.AccessToken, nil
}

// Revoke asks the authorization server to revoke the stored tokens (RFC 7009).
// It does not delete the State: the caller does, whether or not this fails. A
// server with no revocation endpoint, or nothing stored, is not an error.
func (c *Client) Revoke(ctx context.Context, serverID string) error {
	st, err := c.store.Load(ctx, serverID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if st.RevocationEndpoint == "" {
		return nil
	}
	var firstErr error
	for _, t := range []struct{ tok, hint string }{{st.RefreshToken, "refresh_token"}, {st.AccessToken, "access_token"}} {
		if t.tok == "" {
			continue
		}
		form := url.Values{"token": {t.tok}, "token_type_hint": {t.hint}}
		hdr := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}
		c.clientAuth(st, form, hdr)
		r, err := c.do(ctx, http.MethodPost, st.RevocationEndpoint, hdr, strings.NewReader(form.Encode()))
		if err == nil && r.status != http.StatusOK {
			err = fmt.Errorf("mcpauth: revocation endpoint refused (%d)", r.status)
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
