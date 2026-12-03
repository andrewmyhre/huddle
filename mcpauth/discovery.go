package mcpauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Discovery is what probing an MCP server URL found.
type Discovery struct {
	// Resource is the canonical resource identifier, sent as resource=.
	Resource                string
	Issuer                  string
	AuthorizationEndpoint   string
	TokenEndpoint           string
	RegistrationEndpoint    string
	RevocationEndpoint      string
	ScopesSupported         []string
	TokenAuthMethodsOffered []string
}

type protectedResourceMeta struct {
	Resource             string   `json:"resource"`
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
}

type authServerMeta struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	RegistrationEndpoint  string   `json:"registration_endpoint"`
	RevocationEndpoint    string   `json:"revocation_endpoint"`
	CodeChallengeMethods  []string `json:"code_challenge_methods_supported"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
	ScopesSupported       []string `json:"scopes_supported"`
}

// canonical lowercases scheme and host, drops the fragment and any trailing
// slash, so two spellings of one resource compare equal.
func canonical(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("mcpauth: bad url")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Fragment = ""
	u.RawFragment = ""
	if u.Path == "/" {
		u.Path = ""
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u.String(), nil
}

// Discover probes serverURL and walks the MCP authorization discovery chain:
// 401 WWW-Authenticate resource_metadata, else the RFC 9728 well-known URLs,
// then the authorization server metadata at the RFC 8414 and OpenID well-known
// locations. When the server publishes no protected-resource metadata at all,
// its own origin is tried as the authorization server (the older MCP spec).
func (c *Client) Discover(ctx context.Context, serverURL string) (*Discovery, error) {
	res, err := canonical(serverURL)
	if err != nil {
		return nil, err
	}
	ru, _ := url.Parse(res)
	if err := c.vet(ru); err != nil {
		return nil, err
	}

	var metaURLs []string
	probe, err := c.do(ctx, http.MethodGet, res, http.Header{"Accept": {"application/json, text/event-stream"}}, nil)
	if err != nil {
		return nil, err
	}
	if probe.status == http.StatusUnauthorized {
		if m := bearerParam(probe.header.Values("WWW-Authenticate"), "resource_metadata"); m != "" {
			metaURLs = append(metaURLs, m)
		}
	}
	origin := ru.Scheme + "://" + ru.Host
	if ru.Path != "" {
		metaURLs = append(metaURLs, origin+"/.well-known/oauth-protected-resource"+ru.Path)
	}
	metaURLs = append(metaURLs, origin+"/.well-known/oauth-protected-resource")

	var prm *protectedResourceMeta
	for _, mu := range metaURLs {
		var m protectedResourceMeta
		ok, err := c.getJSON(ctx, mu, &m)
		if err != nil {
			if errors.Is(err, ErrBlockedURL) {
				return nil, err
			}
			continue
		}
		if !ok {
			continue
		}
		// RFC 9728 section 3.3: the resource must be the one we asked about,
		// or a hostile server could vouch for someone else's resource.
		// The field is required (section 2); only the no-metadata fallback may skip it.
		got, err := canonical(m.Resource)
		if m.Resource == "" || err != nil || got != res {
			return nil, errors.New("mcpauth: protected resource metadata names a different resource")
		}
		prm = &m
		break
	}

	issuers := []string{origin}
	var scopes []string
	if prm != nil {
		scopes = prm.ScopesSupported
		if len(prm.AuthorizationServers) > 0 {
			issuers = prm.AuthorizationServers
		}
	}
	var lastErr error = errors.New("mcpauth: no authorization server metadata found")
	for _, iss := range issuers {
		asm, err := c.fetchASMeta(ctx, iss)
		if err != nil {
			// A blocked or broken server does not stop the next one being tried;
			// if none works the last error (still ErrBlockedURL if it was) is returned.
			lastErr = err
			continue
		}
		d := &Discovery{
			Resource: res, Issuer: asm.Issuer,
			AuthorizationEndpoint: asm.AuthorizationEndpoint, TokenEndpoint: asm.TokenEndpoint,
			RegistrationEndpoint: asm.RegistrationEndpoint, RevocationEndpoint: asm.RevocationEndpoint,
			ScopesSupported: scopes, TokenAuthMethodsOffered: asm.TokenAuthMethods,
		}
		if len(d.ScopesSupported) == 0 {
			d.ScopesSupported = asm.ScopesSupported
		}
		return d, nil
	}
	return nil, lastErr
}

// fetchASMeta fetches and validates authorization server metadata for issuer.
func (c *Client) fetchASMeta(ctx context.Context, issuer string) (*authServerMeta, error) {
	iss, err := canonical(issuer)
	if err != nil {
		return nil, err
	}
	iu, _ := url.Parse(iss)
	origin := iu.Scheme + "://" + iu.Host
	var cands []string
	if iu.Path == "" {
		cands = []string{origin + "/.well-known/oauth-authorization-server", origin + "/.well-known/openid-configuration"}
	} else {
		cands = []string{
			origin + "/.well-known/oauth-authorization-server" + iu.Path,
			origin + "/.well-known/openid-configuration" + iu.Path,
			iss + "/.well-known/openid-configuration",
		}
	}
	for _, cu := range cands {
		var m authServerMeta
		ok, err := c.getJSON(ctx, cu, &m)
		if err != nil {
			if errors.Is(err, ErrBlockedURL) {
				return nil, err
			}
			continue
		}
		if !ok {
			continue
		}
		got, err := canonical(m.Issuer)
		if err != nil || got != iss {
			return nil, errors.New("mcpauth: authorization server metadata issuer does not match")
		}
		if m.AuthorizationEndpoint == "" || m.TokenEndpoint == "" {
			return nil, errors.New("mcpauth: authorization server metadata lacks an endpoint")
		}
		// The MCP spec requires refusing a server that does not advertise PKCE.
		if !slices.Contains(m.CodeChallengeMethods, "S256") {
			return nil, errors.New("mcpauth: authorization server does not advertise PKCE S256")
		}
		for _, e := range []string{m.AuthorizationEndpoint, m.TokenEndpoint, m.RegistrationEndpoint, m.RevocationEndpoint} {
			if e == "" {
				continue
			}
			eu, err := url.Parse(e)
			if err != nil {
				return nil, errors.New("mcpauth: authorization server metadata has a bad endpoint")
			}
			if err := c.vet(eu); err != nil {
				return nil, err
			}
		}
		return &m, nil
	}
	return nil, errors.New("mcpauth: no authorization server metadata found")
}

// getJSON GETs u and decodes a 200 JSON body into v. A non-200 is (false, nil).
func (c *Client) getJSON(ctx context.Context, u string, v any) (bool, error) {
	r, err := c.do(ctx, http.MethodGet, u, http.Header{"Accept": {"application/json"}}, nil)
	if err != nil {
		return false, err
	}
	if r.status != http.StatusOK {
		return false, nil
	}
	if err := json.Unmarshal(r.body, v); err != nil {
		return false, errors.New("mcpauth: metadata is not valid JSON")
	}
	return true, nil
}

// bearerParam returns the value of a named auth-param of the Bearer challenge
// in the WWW-Authenticate header values, or "".
func bearerParam(values []string, name string) string {
	for _, v := range values {
		s := strings.TrimSpace(v)
		if len(s) < 6 || !strings.EqualFold(s[:6], "bearer") {
			continue
		}
		s = s[6:]
		for {
			s = strings.TrimLeft(s, " ,\t")
			eq := strings.IndexByte(s, '=')
			if eq <= 0 {
				break
			}
			key := strings.TrimSpace(s[:eq])
			s = s[eq+1:]
			var val string
			if strings.HasPrefix(s, `"`) {
				var b strings.Builder
				i := 1
				for ; i < len(s) && s[i] != '"'; i++ {
					if s[i] == '\\' && i+1 < len(s) {
						i++
					}
					b.WriteByte(s[i])
				}
				val = b.String()
				if i < len(s) {
					i++
				}
				s = s[i:]
			} else {
				end := strings.IndexAny(s, ", \t")
				if end < 0 {
					end = len(s)
				}
				val, s = s[:end], s[end:]
			}
			if strings.EqualFold(key, name) {
				return val
			}
		}
	}
	return ""
}
