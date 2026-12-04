package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The user-to-server half of the install check (IMM-2981, ADR 0004 section
// 5.1). An installation id in a callback proves nothing: ids are small
// integers and the App's own key can read every installation. What binds the id
// to the person is that GitHub, asked with that person's own token, lists the
// installation among the ones they can access. The token is used for these two
// calls only; it is never stored, logged or returned.

// ErrOAuthRefused is a refusal by GitHub of the code or the token (a bad,
// expired or already used code), as opposed to GitHub being unreachable.
var ErrOAuthRefused = errors.New("github: the authorization code was refused")

// maxUserInstallationPages caps the pagination of /user/installations (100 per
// page), so a huge or looping answer cannot hold a request.
const maxUserInstallationPages = 10

// UserInstallation is one installation a user can access.
type UserInstallation struct {
	ID    int64
	AppID int64
}

// ExchangeCode trades the OAuth code GitHub appended to the Setup URL for the
// user's access token. The token is returned only as a Token, which redacts
// itself when printed.
func (c *Client) ExchangeCode(ctx context.Context, code string) (Token, error) {
	if c.http == nil {
		return Token{}, errors.New("github: no HTTP client")
	}
	if !c.app.OAuthConfigured() || code == "" {
		return Token{}, ErrOAuthRefused
	}
	form := url.Values{"client_id": {c.app.ClientID}, "client_secret": {c.app.ClientSecret}, "code": {code}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.app.WebBase+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return Token{}, errors.New("github: bad request")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "huddle-go")
	raw, status, err := c.send(req)
	if err != nil {
		return Token{}, err
	}
	var r struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return Token{}, errors.New("github: unreadable answer")
	}
	// GitHub answers a bad code with 200 and an error field.
	if r.AccessToken == "" {
		if r.Error != "" || status/100 == 4 {
			return Token{}, ErrOAuthRefused
		}
		return Token{}, errors.New("github: no token in the answer")
	}
	return Token{value: r.AccessToken}, nil
}

// UserInstallations lists the installations of any App the token's user can
// access (GET /user/installations), up to a page cap. The AppID of each is the
// App it belongs to, so the caller can tell ours from another App's.
func (c *Client) UserInstallations(ctx context.Context, tok Token) ([]UserInstallation, error) {
	if c.http == nil {
		return nil, errors.New("github: no HTTP client")
	}
	var out []UserInstallation
	for page := 1; page <= maxUserInstallationPages; page++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.app.APIBase+"/user/installations?per_page=100&page="+strconv.Itoa(page), nil)
		if err != nil {
			return nil, errors.New("github: bad request")
		}
		req.Header.Set("Authorization", "Bearer "+tok.Reveal())
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
		req.Header.Set("User-Agent", "huddle-go")
		raw, status, err := c.send(req)
		if err != nil {
			return nil, err
		}
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return nil, ErrOAuthRefused
		}
		if status/100 != 2 {
			return nil, &APIError{Status: status}
		}
		var r struct {
			Installations []struct {
				ID    int64 `json:"id"`
				AppID int64 `json:"app_id"`
			} `json:"installations"`
		}
		if json.Unmarshal(raw, &r) != nil {
			return nil, errors.New("github: unreadable answer")
		}
		for _, i := range r.Installations {
			out = append(out, UserInstallation{ID: i.ID, AppID: i.AppID})
		}
		if len(r.Installations) < 100 {
			break
		}
	}
	return out, nil
}

// AppIDNumber is the App's id as a number, for comparing with an installation's.
func (a AppConfig) AppIDNumber() (int64, bool) {
	n, err := strconv.ParseInt(a.AppID, 10, 64)
	return n, err == nil
}

// send does one request and reads a bounded body. A transport failure says only
// that the call failed (the error would echo the URL).
func (c *Client) send(req *http.Request) ([]byte, int, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, errors.New("github: request failed")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if len(raw) > maxResponse {
		return nil, 0, errors.New("github: response too large")
	}
	return raw, resp.StatusCode, nil
}
