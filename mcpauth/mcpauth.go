// Package mcpauth is a generic OAuth 2.1 client for remote MCP servers,
// following the MCP authorization specification: discovery from the 401
// WWW-Authenticate resource_metadata (RFC 9728), authorization server
// metadata (RFC 8414), dynamic client registration (RFC 7591) with a manual
// client as the fallback, PKCE S256, resource indicators (RFC 8707), code
// exchange, refresh under a per-server lock, and revocation (RFC 7009).
//
// It has no database or vendor dependency. The caller supplies a Store that
// holds one State per MCP server id (the client registration, the discovered
// endpoints and the tokens) and a per-server lock. Nothing in this package
// logs, and no error it returns carries a token, a client secret, an
// authorization code or a request or response body.
//
// SSRF: every URL the package fetches, including each redirect hop, goes
// through Options.CheckURL. The caller wires its URL validator there. The
// check is by URL, so it cannot see what a name resolves to at dial time;
// a deployment that needs that must also give Options.HTTP a transport whose
// dialer refuses private addresses.
package mcpauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Limits. They bound every network call.
const (
	// RequestTimeout bounds one HTTP round trip.
	RequestTimeout = 15 * time.Second
	// MaxBody bounds every response body read, in bytes.
	MaxBody = 1 << 20
	// MaxRedirects bounds the redirects one request follows.
	MaxRedirects = 3
	// DefaultRefreshSkew is how long before expiry a token counts as stale.
	DefaultRefreshSkew = 60 * time.Second
)

var (
	// ErrNeedsAuth means the stored authorization is unusable and the user
	// must connect again: nothing is stored, there is no refresh token, or
	// the authorization server refused the refresh (4xx).
	ErrNeedsAuth = errors.New("mcpauth: needs authorization")
	// ErrRefreshUnavailable means a refresh could not be tried or finished
	// for a transient reason (timeout, connection error, 5xx). The stored
	// grant may still be good, so the caller should not mark the server as
	// needing sign-in.
	ErrRefreshUnavailable = errors.New("mcpauth: refresh temporarily unavailable")
	// ErrNotFound is what a Store returns when it holds nothing for the id.
	ErrNotFound = errors.New("mcpauth: not found")
	// ErrNeedsManualClient means the authorization server offers no dynamic
	// registration, so the caller must supply a client id and secret.
	ErrNeedsManualClient = errors.New("mcpauth: authorization server has no dynamic registration, a manual client is required")
	// ErrStateMismatch means the state returned to the callback is not the
	// one the flow issued.
	ErrStateMismatch = errors.New("mcpauth: state mismatch")
	// ErrRedirectChanged means the stored registration no longer has the
	// redirect URI the sign-in was started with: the sign-in must be started again.
	ErrRedirectChanged = errors.New("mcpauth: the registration changed since the sign-in began")
	// ErrBlockedURL means Options.CheckURL or the scheme rule refused a URL.
	ErrBlockedURL = errors.New("mcpauth: url refused")
)

// State is everything stored per MCP server id. Phase 2 seals it as one blob.
//
// It holds secrets. String, GoString and LogValue redact them, so %v, %+v, %#v
// and a slog attribute are safe. json.Marshal is NOT redacted: it is the
// storage encoding (to be sealed), so never hand a marshalled State to a log.
type State struct {
	Resource              string `json:"resource"`
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint,omitempty"`
	RedirectURI           string `json:"redirect_uri"`
	Scope                 string `json:"scope,omitempty"`
	// ScopesSupported is what the server's metadata offered, for a caller that
	// picks a narrower Scope.
	ScopesSupported []string `json:"scopes_supported,omitempty"`

	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	// AuthMethod is none, client_secret_post or client_secret_basic.
	AuthMethod string `json:"auth_method"`
	// Dynamic is true when the client came from RFC 7591 registration.
	Dynamic bool `json:"dynamic"`

	AccessToken  string    `json:"access_token,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
}

// Connected reports whether any token is stored.
func (s *State) Connected() bool { return s.AccessToken != "" || s.RefreshToken != "" }

// Store holds State per MCP server id.
type Store interface {
	// Load returns ErrNotFound when nothing is stored.
	Load(ctx context.Context, serverID string) (*State, error)
	Save(ctx context.Context, serverID string, st *State) error
	Delete(ctx context.Context, serverID string) error
	// Lock serialises refreshes of one server across API pods. The returned
	// func releases it.
	Lock(ctx context.Context, serverID string) (unlock func(), err error)
}

// Options configure a Client. Only Store is required.
type Options struct {
	Store Store
	// HTTP is copied, so its CheckRedirect is replaced by the package's.
	HTTP *http.Client
	// CheckURL vets every URL before it is fetched (SSRF hook). Nil allows all.
	CheckURL func(*url.URL) error
	// AllowHTTP permits http:// URLs. Tests only.
	AllowHTTP bool
	// ClientName is sent at dynamic registration.
	ClientName  string
	RefreshSkew time.Duration
	Now         func() time.Time
}

// Client does the OAuth work. It is safe for concurrent use.
type Client struct {
	store      Store
	http       *http.Client
	checkURL   func(*url.URL) error
	allowHTTP  bool
	clientName string
	skew       time.Duration
	now        func() time.Time
}

// New builds a Client.
func New(o Options) (*Client, error) {
	if o.Store == nil {
		return nil, errors.New("mcpauth: Store is required")
	}
	c := &Client{store: o.Store, checkURL: o.CheckURL, allowHTTP: o.AllowHTTP,
		clientName: o.ClientName, skew: o.RefreshSkew, now: o.Now}
	if c.clientName == "" {
		c.clientName = "Huddle"
	}
	if c.skew <= 0 {
		c.skew = DefaultRefreshSkew
	}
	if c.now == nil {
		c.now = time.Now
	}
	hc := &http.Client{}
	if o.HTTP != nil {
		cp := *o.HTTP
		hc = &cp
	}
	hc.Timeout = RequestTimeout
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		// Go re-sends the body of a POST on a 307 or 308, which would forward
		// a client secret, refresh token or PKCE verifier to another host. No
		// request that carries a body follows a redirect.
		if via[0].Method != http.MethodGet {
			return fmt.Errorf("mcpauth: %s request redirected, refused", via[0].Method)
		}
		if len(via) > MaxRedirects {
			return fmt.Errorf("mcpauth: more than %d redirects", MaxRedirects)
		}
		return c.vet(req.URL)
	}
	c.http = hc
	return c, nil
}

// vet applies the scheme rule and the SSRF hook to one URL.
func (c *Client) vet(u *url.URL) error {
	if u == nil || u.Host == "" {
		return fmt.Errorf("%w: no host", ErrBlockedURL)
	}
	if u.User != nil {
		return fmt.Errorf("%w: userinfo", ErrBlockedURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !c.allowHTTP {
			return fmt.Errorf("%w: http scheme", ErrBlockedURL)
		}
	default:
		return fmt.Errorf("%w: scheme %q", ErrBlockedURL, u.Scheme)
	}
	if c.checkURL != nil {
		if err := c.checkURL(u); err != nil {
			return fmt.Errorf("%w: %v", ErrBlockedURL, err)
		}
	}
	return nil
}

// transportError marks a failure that may pass by itself: a timeout, a refused
// connection, a broken read. Anything else from a request (a blocked URL, an
// oversized body, a refused redirect) is permanent until configuration changes.
type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

type response struct {
	status int
	header http.Header
	body   []byte
}

// do sends one bounded request. The URL in any error is reduced to scheme and
// host, because a query string can carry a code.
func (c *Client) do(ctx context.Context, method, rawURL string, hdr http.Header, body io.Reader) (*response, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("%w: unparseable url", ErrBlockedURL)
	}
	if err := c.vet(u); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("mcpauth: build request to %s", u.Host)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, &transportError{fmt.Errorf("mcpauth: request to %s: %w", u.Host, err)}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody+1))
	if err != nil {
		return nil, &transportError{fmt.Errorf("mcpauth: read response from %s: %w", u.Host, err)}
	}
	if len(data) > MaxBody {
		return nil, fmt.Errorf("mcpauth: response from %s over %d bytes", u.Host, MaxBody)
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: data}, nil
}
