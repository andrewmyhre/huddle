package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
)

// Paste-back OAuth sign-in with a loopback redirect (IMM-2708, epic IMM-2672).
//
// Some providers refuse Huddle's own callback address as a redirect URI but
// accept a loopback one (RFC 8252, the native-app pattern). A server whose
// oauth_callback is loopback registers and authorizes with the fixed redirect
// URI http://127.0.0.1:33418/callback. After the person signs in, their browser
// is sent to that address, fails to load it (nothing listens there), and shows
// the address in its bar. They paste it into Huddle, and POST .../oauth/complete
// finishes the exchange exactly as the web callback does.
//
// The pasted text is as sensitive as the redirect it came from: it carries the
// authorization code and the state. Nothing in this file logs it, or any part
// of it, and an error answer never echoes it (only a provider's own error text
// is shown, cleaned, and that is not a secret).
//
// Guards, in the order they run: the address names only 127.0.0.1 or localhost,
// port 33418, path /callback (so a pasted web url, or any other address, is
// refused before anything is looked up); the state names a pending loopback
// sign-in of this server and project, started by this user, still within its
// ten minutes, and it is taken (single use) before anything else about it is
// judged, so a replay or the wrong user burns it.

const (
	// MCPLoopbackHost, MCPLoopbackPort and MCPLoopbackPath make the one fixed
	// loopback redirect URI.
	MCPLoopbackHost = "127.0.0.1"
	MCPLoopbackPort = 33418
	MCPLoopbackPath = "/callback"
	// MCPLoopbackRedirectURI is the redirect URI a loopback server registers
	// and authorizes with.
	MCPLoopbackRedirectURI = "http://" + MCPLoopbackHost + ":33418" + MCPLoopbackPath

	// ProjectMCPServerOAuthCompletePath is the paste-back route.
	ProjectMCPServerOAuthCompletePath = ProjectMCPServerPath + "/oauth/complete"

	// maxMCPPasteLen bounds what is pasted.
	maxMCPPasteLen = 8192
	// maxMCPProviderText bounds the provider's error text shown back.
	maxMCPProviderText = 300
)

// mcpRedirectFor is the redirect URI a server signs in with.
func (a *MCPOAuthAPI) mcpRedirectFor(callback string) string {
	if callback == MCPCallbackLoopback {
		return MCPLoopbackRedirectURI
	}
	return a.callbackURL
}

// errMCPPaste is why a pasted address is refused. Its text is fixed: it never
// carries any of the pasted text.
type errMCPPaste string

func (e errMCPPaste) Error() string { return string(e) }

// pastedCallback is what a pasted address holds.
type pastedCallback struct {
	code, state, errCode, errDescription string
}

// parsePastedCallback reads the address (or just its query) the person
// pasted. A full address must name the loopback redirect exactly: scheme http,
// host 127.0.0.1 or localhost, port 33418, path /callback, no user info. A
// bare query ("?code=...&state=...", or "code=...&state=...") is accepted as
// it stands, because it names no host to refuse. An address without a scheme
// that begins with the loopback host is read as an http address.
func parsePastedCallback(raw string) (pastedCallback, error) {
	var out pastedCallback
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return out, errMCPPaste("paste the address your browser shows after you sign in")
	}
	if len(raw) > maxMCPPasteLen {
		return out, errMCPPaste("that is too long to be the address of the sign-in page")
	}
	var q url.Values
	var err error
	switch {
	case strings.Contains(raw, "://") || strings.HasPrefix(strings.ToLower(raw), MCPLoopbackHost) || strings.HasPrefix(strings.ToLower(raw), "localhost"):
		if !strings.Contains(raw, "://") {
			raw = "http://" + raw
		}
		u, perr := url.Parse(raw)
		if perr != nil {
			return out, errMCPPaste("that is not an address")
		}
		if u.Scheme != "http" || u.User != nil {
			return out, errMCPPaste("that is not the sign-in page's address: it should start with http://127.0.0.1:33418/callback")
		}
		if h := strings.ToLower(u.Hostname()); h != MCPLoopbackHost && h != "localhost" {
			return out, errMCPPaste("that is not the sign-in page's address: it should start with http://127.0.0.1:33418/callback")
		}
		if u.Port() != strconv.Itoa(MCPLoopbackPort) {
			return out, errMCPPaste("that is not the sign-in page's address: it should use port 33418")
		}
		if u.Path != MCPLoopbackPath {
			return out, errMCPPaste("that is not the sign-in page's address: its path should be /callback")
		}
		q = u.Query()
	default:
		q, err = url.ParseQuery(strings.TrimPrefix(raw, "?"))
		if err != nil {
			return out, errMCPPaste("that is not the sign-in page's address or its query")
		}
	}
	out = pastedCallback{code: q.Get("code"), state: q.Get("state"), errCode: q.Get("error"), errDescription: q.Get("error_description")}
	if out.errCode == "" && out.code == "" {
		return out, errMCPPaste("that address has no code in it: copy the whole address of the page that could not be reached")
	}
	return out, nil
}

// cleanProviderText makes a provider's error text safe to show: printable
// characters only, bounded.
func cleanProviderText(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			r = ' '
		}
		if n >= maxMCPProviderText {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

// CompleteMCPOAuthInput is the request of POST .../oauth/complete.
type CompleteMCPOAuthInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	ServerID  string `path:"serverID" format:"uuid" doc:"The server's id."`
	Body      struct {
		URL string `json:"url" doc:"The address the browser showed after signing in (http://127.0.0.1:33418/callback?code=...&state=...), or just its query (?code=...&state=...)."`
	}
}

// errMCPLoopback builds the refusals of the complete route: fixed texts, with a
// code the UI may branch on.
func errMCPLoopback(status int, code, detail string) error {
	return mcpCodedError{Status: status, Title: http.StatusText(status), Detail: detail, Code: code}
}

const (
	errTextLoopbackExpired = "this sign-in has expired or was already used: start it again with Connect"
	errTextLoopbackNotUser = "this sign-in was started by someone else"
)

// Complete is POST .../mcp-servers/{serverID}/oauth/complete: the second half
// of a loopback sign-in.
func (a *MCPOAuthAPI) Complete(ctx context.Context, in *CompleteMCPOAuthInput) (*ProjectMCPServerOutput, error) {
	realm, err := projectRealmOf(in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.complete(ctx, realm, in.ServerID, in.Body.URL)
}

// complete is Complete for any realm.
func (a *MCPOAuthAPI) complete(ctx context.Context, realm mcpRealm, rawServer, pasted string) (*ProjectMCPServerOutput, error) {
	s, ok := SessionFromContext(ctx)
	if !ok {
		return nil, errMCPCaller()
	}
	if a == nil || a.states == nil || a.box == nil {
		return nil, errMCPOAuthOff()
	}
	srv, row, err := a.oauthServer(ctx, realm, rawServer)
	if err != nil {
		return nil, err
	}
	if mcpCallbackOf(row.OauthCallback) != MCPCallbackLoopback {
		return nil, huma.Error422UnprocessableEntity("this server signs in with Huddle's own callback, not a pasted address")
	}
	return a.finishLoopback(ctx, s, realm, srv, pasted)
}

// finishLoopback is complete after the server is found.
func (a *MCPOAuthAPI) finishLoopback(ctx context.Context, s *Session, realm mcpRealm, srv pgtype.UUID, pasted string) (*ProjectMCPServerOutput, error) {
	project := realm.owner()
	// Host, port and path first: nothing is looked up for an address that is
	// not the loopback redirect.
	pb, err := parsePastedCallback(pasted)
	if err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	// A state that is not a pending sign-in is looked at, not taken: the store
	// holds sessions too, and presenting a session id must not consume it.
	rec, err := a.takeLoopbackState(ctx, pb.state)
	if err != nil {
		if pb.errCode != "" && pb.state == "" {
			return nil, pastedRefusal(pb)
		}
		return nil, err
	}
	// The record is gone now: from here a refusal burns the sign-in.
	if rec["user"] != s.UserID {
		return nil, errMCPLoopback(http.StatusForbidden, "wrong_user", errTextLoopbackNotUser)
	}
	if rec["server"] != uuidString(srv) || !realm.inState(rec) {
		return nil, errMCPLoopback(http.StatusGone, "expired", errTextLoopbackExpired)
	}
	if rec["callback"] != MCPCallbackLoopback {
		return nil, errMCPLoopback(http.StatusGone, "expired", errTextLoopbackExpired)
	}
	if pb.errCode != "" {
		return nil, pastedRefusal(pb)
	}
	// The registration may have been replaced since the sign-in began (a web
	// connect, or a new client): a code for the loopback redirect cannot be
	// exchanged against another.
	if st, lerr := a.store.Load(ctx, uuidString(srv)); lerr != nil || st.RedirectURI != MCPLoopbackRedirectURI {
		return nil, errMCPLoopback(http.StatusGone, "expired", errTextLoopbackExpired)
	}
	err = a.client.Complete(ctx, mcpauth.Pending{ServerID: uuidString(srv), State: rec["state"], Verifier: rec["verifier"], RedirectURI: MCPLoopbackRedirectURI}, pb.state, pb.code)
	if err != nil {
		// Logged by kind and the provider's error code only: never the pasted
		// text, and not the provider's description (it may echo the code).
		var oe *mcpauth.OAuthError
		if errors.As(err, &oe) {
			a.log.Warn("MCP loopback sign-in refused by the provider", zap.String("request_id", RequestIDFromContext(ctx)),
				zap.String("project", uuidString(project)), zap.String("server", uuidString(srv)),
				zap.Int("oauth_status", oe.Status), zap.String("oauth_error", oe.Code))
			if oe.Description != "" {
				return nil, providerRefusal(http.StatusBadGateway, oe)
			}
			return nil, errMCPLoopback(http.StatusBadGateway, "exchange", "the provider did not accept the code: start the sign-in again with Connect")
		}
		a.log.Warn("MCP loopback sign-in failed", zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("project", uuidString(project)), zap.String("server", uuidString(srv)), zap.Error(err))
		if errors.Is(err, mcpauth.ErrRedirectChanged) {
			return nil, errMCPLoopback(http.StatusGone, "expired", errTextLoopbackExpired)
		}
		if errors.Is(err, mcpauth.ErrBlockedURL) || errors.Is(err, mcpauth.ErrNotFound) {
			return nil, huma.Error422UnprocessableEntity("the server's authorization endpoints are not available: connect again")
		}
		return nil, errMCPLoopback(http.StatusBadGateway, "exchange", "the provider did not accept the code: start the sign-in again with Connect")
	}
	if _, err := a.db.MarkProjectMCPOAuthConnected(ctx, sqlc.MarkProjectMCPOAuthConnectedParams{
		ServerID: srv, ConnectedBy: pgtype.Text{String: s.UserID, Valid: true}}); err != nil {
		a.log.Warn("mark MCP connection failed", zap.String("server", uuidString(srv)), zap.Error(err))
	}
	a.setStatus(ctx, realm, srv, MCPStatusConnected, MCPDetailNone)
	a.log.Info("MCP server connected (loopback)", zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("project", uuidString(project)), zap.String("server", uuidString(srv)), zap.String("by", s.UserID))
	return a.read(ctx, realm, srv)
}

// providerRefusal relays the provider's own refusal, as the typed
// mcpauth.OAuthError the rest of the MCP sign-in uses (IMM-2707): from the
// address the person pasted (422, their own text coming back to them, cleaned
// and bounded) or from the token endpoint (502). It carries neither code nor
// state.
func providerRefusal(status int, oe *mcpauth.OAuthError) error {
	detail := truncateChars(cleanProviderText(oe.Description), mcpOAuthDetailMax)
	if detail == "" {
		detail = "the provider refused the sign-in"
		if oe.Code != "" {
			detail += " (" + oe.Code + ")"
		}
	}
	return mcpCodedError{Status: status, Title: http.StatusText(status), Detail: detail, Code: mcpCodeOAuthRefused, OAuthError: oe.Code}
}

// pastedRefusal is the provider's refusal as pasted: the code kept to token
// characters, the description cleaned.
func pastedRefusal(pb pastedCallback) error {
	code := make([]rune, 0, 64)
	for _, r := range pb.errCode {
		if len(code) >= 64 {
			break
		}
		if r == '_' || r == '-' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			code = append(code, r)
		}
	}
	return providerRefusal(http.StatusUnprocessableEntity, &mcpauth.OAuthError{Code: string(code), Description: pb.errDescription})
}

// takeLoopbackState looks up the pending sign-in a state names and takes it
// (single use). A missing, unknown, wrong-kind or expired state is "expired".
func (a *MCPOAuthAPI) takeLoopbackState(ctx context.Context, state string) (map[string]string, error) {
	expired := errMCPLoopback(http.StatusGone, "expired", errTextLoopbackExpired)
	if state == "" {
		return nil, errMCPLoopback(http.StatusUnprocessableEntity, "no_state", "that address has no state in it: copy the whole address of the page that could not be reached")
	}
	peek, err := a.states.Get(ctx, state)
	if err != nil || peek["kind"] != mcpOAuthKind {
		return nil, expired
	}
	rec, err := a.states.Take(ctx, state)
	if err != nil || rec["kind"] != mcpOAuthKind {
		return nil, expired
	}
	rec["state"] = state
	// The store's own ttl is the first expiry; the record's stamp is checked
	// too, so a store that kept it longer does not extend the window.
	exp, perr := strconv.ParseInt(rec["exp"], 10, 64)
	if perr != nil || !a.now().Before(time.Unix(exp, 0)) {
		return nil, expired
	}
	return rec, nil
}

// now is the API's clock.
func (a *MCPOAuthAPI) now() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}
