package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// AppConfig is the deployment's GitHub App. Key is the private key and is
// never printed: %v, %+v and %#v of an AppConfig show it as redacted.
type AppConfig struct {
	AppID         string
	Slug          string
	APIBase       string
	Key           *rsa.PrivateKey
	WebhookSecret string
	// WebBase, ClientID and ClientSecret are the App's OAuth side, used only to
	// check that the person finishing an install can see the installation
	// (IMM-2981). ClientID and ClientSecret are empty together when the
	// operator has not set them.
	WebBase      string
	ClientID     string
	ClientSecret string
}

// OAuthConfigured reports whether the ownership check can run.
func (a AppConfig) OAuthConfigured() bool { return a.ClientID != "" && a.ClientSecret != "" }

// String and GoString keep the key and secret out of any formatted value.
func (a AppConfig) String() string   { return "github.AppConfig{app " + a.AppID + ", [redacted]}" }
func (a AppConfig) GoString() string { return a.String() }

func parsePrivateKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, errors.New("private_key is not a PEM block")
	}
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return k, nil
	}
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
	}
	return nil, errors.New("private_key is not an RSA private key")
}

// Client talks to GitHub as the App. It holds no installation token: each
// token is minted on demand and handed to the caller, never stored.
type Client struct {
	app  AppConfig
	http *http.Client
	now  func() time.Time
}

// NewClient returns a client; a nil hc refuses every request rather than
// reaching GitHub by an unchecked route.
func NewClient(app AppConfig, hc *http.Client) *Client {
	return &Client{app: app, http: hc, now: time.Now}
}

// WithClock sets the clock, for tests.
func (c *Client) WithClock(now func() time.Time) *Client { c.now = now; return c }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// AppJWT builds the App's own JWT: RS256, iss the App id, iat 60 seconds in
// the past for clock skew and exp nine minutes after now (GitHub allows ten).
func (c *Client) AppJWT() (string, error) {
	if c.app.Key == nil {
		return "", errors.New("github: no private key")
	}
	now := c.now()
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	claims, _ := json.Marshal(map[string]any{"iss": c.app.AppID, "iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix()})
	signing := b64(header) + "." + b64(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.app.Key, crypto.SHA256, sum[:])
	if err != nil {
		return "", errors.New("github: cannot sign the App JWT")
	}
	return signing + "." + b64(sig), nil
}

// Installation is what GitHub says about an installation.
type Installation struct {
	ID           int64
	AccountLogin string
	AccountType  string
	Permissions  map[string]string
	Suspended    bool
}

// Token is an installation access token. It is for the caller's use and is
// never written anywhere: String, GoString and MarshalJSON redact it, and
// only Reveal returns the value.
type Token struct {
	value     string
	ExpiresAt time.Time
}

func (t Token) Reveal() string             { return t.value }
func (Token) String() string               { return "[redacted installation token]" }
func (Token) GoString() string             { return "github.Token{[redacted]}" }
func (Token) MarshalJSON() ([]byte, error) { return []byte(`"[redacted]"`), nil }

// TokenOptions narrows a token: repositories (names) and permissions
// (permission to "read" or "write"). Empty means the installation's own.
type TokenOptions struct {
	Repositories []string
	// RepositoryIDs narrows by GitHub's numeric repository id, which survives
	// a rename; it is sent as repository_ids (IMM-3004).
	RepositoryIDs []int64
	Permissions   map[string]string
}

// APIError is a non-2xx answer from GitHub. Message is already shortened and
// has the App JWT removed.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("github: %d %s", e.Status, e.Message) }

// maxResponse bounds how much of a GitHub answer is read.
const maxResponse = 1 << 20

// cutUTF8 shortens s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	if c.http == nil {
		return errors.New("github: no HTTP client")
	}
	jwt, err := c.AppJWT()
	if err != nil {
		return err
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.app.APIBase+path, rd)
	if err != nil {
		return errors.New("github: bad request")
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "huddle-go")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The transport error echoes the URL; say only that the call failed.
		return errors.New("github: request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if len(raw) > maxResponse {
		return errors.New("github: response too large")
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e)
		msg := strings.ReplaceAll(e.Message, jwt, "[redacted]")
		msg = cutUTF8(msg, 200)
		return &APIError{Status: resp.StatusCode, Message: msg}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("github: unreadable answer")
	}
	return nil
}

// Installation reads GET /app/installations/{id}.
func (c *Client) Installation(ctx context.Context, id int64) (Installation, error) {
	var r struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
		Permissions map[string]string `json:"permissions"`
		SuspendedAt *time.Time        `json:"suspended_at"`
	}
	if err := c.do(ctx, http.MethodGet, "/app/installations/"+strconv.FormatInt(id, 10), nil, &r); err != nil {
		return Installation{}, err
	}
	return Installation{ID: r.ID, AccountLogin: r.Account.Login, AccountType: r.Account.Type, Permissions: r.Permissions, Suspended: r.SuspendedAt != nil}, nil
}

// InstallationToken mints POST /app/installations/{id}/access_tokens.
func (c *Client) InstallationToken(ctx context.Context, id int64, opts TokenOptions) (Token, error) {
	body := map[string]any{}
	if len(opts.Repositories) > 0 {
		body["repositories"] = opts.Repositories
	}
	if len(opts.RepositoryIDs) > 0 {
		body["repository_ids"] = opts.RepositoryIDs
	}
	if len(opts.Permissions) > 0 {
		body["permissions"] = opts.Permissions
	}
	var r struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := c.do(ctx, http.MethodPost, "/app/installations/"+strconv.FormatInt(id, 10)+"/access_tokens", body, &r); err != nil {
		return Token{}, err
	}
	if r.Token == "" {
		return Token{}, errors.New("github: no token in the answer")
	}
	return Token{value: r.Token, ExpiresAt: r.ExpiresAt}, nil
}
