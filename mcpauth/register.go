package mcpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
)

// ManualClient is a client id and optional secret the user supplies when the
// authorization server has no dynamic registration.
type ManualClient struct {
	ClientID     string
	ClientSecret string
}

// Setup discovers serverURL's authorization server and stores a State holding
// the client registration, with no tokens. It writes without the lock: the
// caller must not run it for a server while a Refresh or Complete may be in
// flight for it (Phase 2 calls it from the connect route, which has no tokens
// to protect). It registers dynamically (RFC 7591)
// unless manual is set; with no registration endpoint and no manual client it
// returns ErrNeedsManualClient. It replaces any State stored for serverID.
func (c *Client) Setup(ctx context.Context, serverID, serverURL, redirectURI, scope string, manual *ManualClient) (*Discovery, error) {
	d, err := c.Discover(ctx, serverURL)
	if err != nil {
		return nil, err
	}
	st := &State{
		Resource: d.Resource, Issuer: d.Issuer,
		AuthorizationEndpoint: d.AuthorizationEndpoint, TokenEndpoint: d.TokenEndpoint,
		RevocationEndpoint: d.RevocationEndpoint, RedirectURI: redirectURI, Scope: scope,
		ScopesSupported: d.ScopesSupported,
	}
	switch {
	case manual != nil:
		if manual.ClientID == "" {
			return nil, errors.New("mcpauth: manual client id is empty")
		}
		st.ClientID, st.ClientSecret = manual.ClientID, manual.ClientSecret
		st.AuthMethod = manualAuthMethod(manual.ClientSecret, d.TokenAuthMethodsOffered)
	case d.RegistrationEndpoint == "":
		return d, ErrNeedsManualClient
	default:
		if err := c.register(ctx, d, st); err != nil {
			return nil, err
		}
	}
	if err := c.store.Save(ctx, serverID, st); err != nil {
		return nil, err
	}
	return d, nil
}

func manualAuthMethod(secret string, offered []string) string {
	if secret == "" {
		return "none"
	}
	if len(offered) == 0 || slices.Contains(offered, "client_secret_basic") {
		return "client_secret_basic"
	}
	return "client_secret_post"
}

type regRequest struct {
	RedirectURIs  []string `json:"redirect_uris"`
	ClientName    string   `json:"client_name"`
	GrantTypes    []string `json:"grant_types"`
	ResponseTypes []string `json:"response_types"`
	AuthMethod    string   `json:"token_endpoint_auth_method"`
	Scope         string   `json:"scope,omitempty"`
}

type regResponse struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	AuthMethod   string `json:"token_endpoint_auth_method"`
}

func (c *Client) register(ctx context.Context, d *Discovery, st *State) error {
	method := "none"
	if o := d.TokenAuthMethodsOffered; len(o) > 0 && !slices.Contains(o, "none") {
		method = "client_secret_post"
		if !slices.Contains(o, "client_secret_post") && slices.Contains(o, "client_secret_basic") {
			method = "client_secret_basic"
		}
	}
	body, _ := json.Marshal(regRequest{
		RedirectURIs: []string{st.RedirectURI}, ClientName: c.clientName,
		GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"},
		AuthMethod: method, Scope: registrationScope(st, d),
	})
	r, err := c.do(ctx, http.MethodPost, d.RegistrationEndpoint,
		http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if r.status != http.StatusCreated && r.status != http.StatusOK {
		return parseOAuthError(r.status, r.body)
	}
	var rr regResponse
	if err := json.Unmarshal(r.body, &rr); err != nil || rr.ClientID == "" {
		return errors.New("mcpauth: dynamic client registration returned no client_id")
	}
	st.ClientID, st.ClientSecret, st.Dynamic = rr.ClientID, rr.ClientSecret, true
	st.AuthMethod = rr.AuthMethod
	if st.AuthMethod == "" {
		st.AuthMethod = method
	}
	if rr.ClientSecret == "" && st.AuthMethod != "none" {
		st.AuthMethod = "none"
	}
	return nil
}

// registrationScope is the scope the client registers for: the scope asked
// for, or, when none, everything the server offers, so that a later
// authorization may ask for any of them. What a user is asked to grant is
// State.Scope, not this.
func registrationScope(st *State, d *Discovery) string {
	if st.Scope != "" {
		return st.Scope
	}
	return strings.Join(d.ScopesSupported, " ")
}
