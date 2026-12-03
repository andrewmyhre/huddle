// Package client is a vendorable Go client for the huddle project session
// API (the /sessions endpoints, served by server/sessions.go; since
// IMM-2662 the client calls /sessions and reads the session JSON names). It uses only the
// standard library and its own request and response types (types.go), so
// it can be vendored into another project without the rest of the module.
//
// A non-browser caller authenticates with an API token, of the project,
// organization or install kind (docs/project-tokens.md): WithToken sends it as
// `Authorization: Bearer hgo_...` on every request, Watch's and
// WaitForReply's polls included. A acme-app style backend starts a session,
// waits for the reply, follows up and reads the result like this:
//
//	c := client.New("https://huddle.example.com", &http.Client{Timeout: time.Minute},
//		client.WithToken(os.Getenv("HUDDLE_TOKEN")))
//	projectID := "acme-app" // the project's slug, or its id
//	sent, err := c.SendMessage(ctx, projectID, client.SendMessageRequest{
//		// No SessionID: start a new session.
//		// The provider's name or its id, and a model it allows.
//		Provider: &client.Provider{ID: "Claude", Model: model},
//		Message:    "Summarise yesterday's standup notes.",
//	})
//	if err != nil {
//		return err
//	}
//	reply, err := c.WaitForReply(ctx, projectID, sent.SessionID, sent.PromptID)
//	if err != nil {
//		return err
//	}
//	fmt.Println(reply.CompletedAt)
//	// Or follow a message's turn as it runs, one handler per event kind:
//	// sent.Watch(ctx, client.Handlers{Message: ..., TurnCompleted: ...}).
//	// A follow-up to the same session. One sent while a turn is in flight
//	// goes to the agent at once (Queued true until it takes it in), which
//	// folds it into that turn or runs it next.
//	if _, err := c.SendMessage(ctx, projectID, client.SendMessageRequest{
//		SessionID: sent.SessionID,
//		Message:   "Now list the open actions.",
//	}); err != nil {
//		return err
//	}
//	detail, err := c.GetSession(ctx, projectID, sent.SessionID)
//	if err != nil {
//		return err
//	}
//	for _, m := range detail.Messages {
//		fmt.Println(m.N, m.CreatedBy, m.CompletedAt != nil) // created_by is token:<name>
//	}
//
// Every method's projectID takes the project's slug or its id; ListProjects
// shows both (a token sees its own project). WithHost and WithHeader reach
// a server behind an ingress by IP or behind an access proxy.
//
// The token is never put in an error and a Client formats with its base URL
// only, so logging a Client or its errors does not leak the token, nor any
// WithHeader value.
//
// WithLogger logs the harness events the client reads, and its failed
// requests, to a *slog.Logger; the client/zaplog subpackage adapts a zap
// logger, so only a program that imports it depends on zap.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// streamPollInterval is how long Stream waits between polls when a page is
// empty.
const streamPollInterval = 500 * time.Millisecond

// Client talks to the /sessions endpoints of one huddle API
// base.
type Client struct {
	base  string
	http  *http.Client
	token string
	// host, when set, is every request's Host (WithHost).
	host string
	// header is added to every request (WithHeader).
	header http.Header
	// org, when set, is every request's Huddle-Organization (WithOrganization).
	org string
	// log, when set, is where events and failed requests are logged
	// (WithLogger).
	log *slog.Logger
	// noStream, when set, makes WaitForReply and Watch poll
	// (WithoutEventStream).
	noStream bool
}

// Option configures a Client in New.
type Option func(*Client)

// WithToken makes the Client authenticate with an API token (a project's,
// an organization's or an install's): every
// request, Watch's polls included, carries `Authorization: Bearer
// <token>`. The server then ignores any session cookie the httpClient's
// jar holds, so the token is the request's only credential. An empty token
// sends no header.
func WithToken(token string) Option {
	return func(c *Client) { c.token = token }
}

// WithoutEventStream makes WaitForReply and Watch poll instead of following
// the session's event stream (IMM-2467), as clients before it did. Use
// it behind a proxy that cannot carry a long response, or to keep a token's
// calls from sharing the server's limit of 20 open streams per user.
func WithoutEventStream() Option {
	return func(c *Client) { c.noStream = true }
}

// WithHost sends host as every request's Host header, whatever host the
// base URL names: for reaching an ingress by IP, as in
// New("https://192.168.77.10", hc, WithHost("huddle.example.com")). It
// changes the Host header only; a TLS server name still follows the URL,
// so set the httpClient's TLS config to match if that matters. An empty
// host keeps the URL's.
func WithHost(host string) Option {
	return func(c *Client) { c.host = host }
}

// WithHeader adds a header to every request, Watch's polls included: for
// example an access proxy's service-token headers (Cloudflare Access's
// CF-Access-Client-Id and CF-Access-Client-Secret). It may be given more
// than once; a second value for the same key is added, not replaced.
// Authorization and Host are not set this way: WithToken's Authorization
// replaces any given here, and Host is WithHost's. Values are credentials,
// so like the token they are never put in an error or a Client's format.
func WithHeader(key, value string) Option {
	return func(c *Client) {
		if c.header == nil {
			c.header = http.Header{}
		}
		c.header.Add(key, value)
	}
}

// OrganizationHeader is the request header WithOrganization sets: the
// organization a project slug is resolved in.
const OrganizationHeader = "Huddle-Organization"

// WithOrganization sends org, an organization's id or slug, as the
// Huddle-Organization header on every request, Watch's polls included. A
// project slug is resolved within one organization only: a project or
// organization token's own, the one this names, or else a signed-in caller's only one, so a
// caller that can reach several organizations needs it to name projects by
// slug (an id works without it). A project id outside org is treated as
// one that does not exist: 403 for everyone (no global role holds a project
// permission since IMM-2254). An empty org sends no header. It is for a
// signed-in user: the header is applied before a token's own organization,
// so a project or organization token sending another organization gets a
// 403 where it would have worked.
func WithOrganization(org string) Option {
	return func(c *Client) { c.org = org }
}

// New returns a Client rooted at baseURL (for example
// "https://huddle.example.com"). A nil httpClient uses http.DefaultClient;
// a signed-in client can pass one carrying the session cookie jar, and a
// non-browser client passes WithToken.
func New(baseURL string, httpClient *http.Client, opts ...Option) *Client {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	c := &Client{base: strings.TrimSuffix(baseURL, "/"), http: httpClient}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Format prints the Client as its base URL and whether it holds a token,
// never the token itself, whatever the verb (%v, %+v, %#v, %s), so a
// logged Client does not leak it.
func (c Client) Format(f fmt.State, _ rune) {
	auth := "none"
	if c.token != "" {
		auth = "token"
	}
	fmt.Fprintf(f, "client.Client{base: %q, auth: %s}", c.base, auth)
}

// APIError is an error answer from the API: the HTTP status, and the
// detail and per-field errors of huma's problem JSON body.
type APIError struct {
	Status int
	Detail string
	// Errors are the problem's field errors, as a validation failure
	// carries them: what was wrong and where.
	Errors []ErrorDetail
}

// ErrorDetail is one field error of a problem body. The body's value is
// not kept: the server never sends it back, and a request value can be a
// credential.
type ErrorDetail struct {
	Message  string `json:"message"`
	Location string `json:"location"`
}

// Error is the detail (or the status text when there is none) followed by
// each field error as location: message, for example
// "validation failed: body.model: expected length >= 1".
func (e *APIError) Error() string {
	msg := e.Detail
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if len(e.Errors) == 0 {
		return msg
	}
	parts := make([]string, 0, len(e.Errors))
	for _, d := range e.Errors {
		if d.Location == "" {
			parts = append(parts, d.Message)
			continue
		}
		parts = append(parts, d.Location+": "+d.Message)
	}
	return msg + ": " + strings.Join(parts, "; ")
}

// ErrIdempotencyKeyLost matches, with errors.Is, the *APIError (410 Gone)
// for a new session's idempotency key whose first send was lost: the
// server stopped before it stored the session's first message, so whether
// it was sent is unknown and it is never sent again (IMM-2218). Unlike a
// 409, it does not pass with time: retrying with the same key gets it again
// for as long as the key is kept (7 days). Use a new key.
var ErrIdempotencyKeyLost = errors.New("idempotency key lost: its first send was not stored; use a new key")

// idempotencyLostCode is the server's stable code for ErrIdempotencyKeyLost,
// the message of its field error at body.idempotency_key.
const idempotencyLostCode = "idempotency_key_lost"

// Is reports whether target is ErrIdempotencyKeyLost and e is that 410.
func (e *APIError) Is(target error) bool {
	if target != ErrIdempotencyKeyLost || e.Status != http.StatusGone {
		return false
	}
	for _, d := range e.Errors {
		if d.Location == "body.idempotency_key" && d.Message == idempotencyLostCode {
			return true
		}
	}
	return false
}

// ListProjects is GET /api/v1/projects: the projects the caller may read,
// sorted by slug. Called with a project token it answers that token's own
// project only, which is how a token-only client learns its project's slug
// and id; an organization token gets its organization's projects, and an
// install token is refused (403). ListProjectProviders says what the project may use.
func (c *Client) ListProjects(ctx context.Context) ([]Project, error) {
	var out struct {
		Projects []Project `json:"projects"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/projects", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Projects, nil
}

// ErrMissingID is wrapped by the error of every method that takes a
// project, session or prompt id and was given an empty or blank one, as
// in "client: StopSession: session id is empty". Nothing is sent: a
// request with an empty id would reach the server as a path such as
// .../sessions//stop, whose answer does not say which id was empty.
// Test it with errors.Is. An empty prompt id is still ErrNoPromptID
// itself; a blank one wraps both.
var ErrMissingID = errors.New("id is empty")

// checkIDs is nil, or an error wrapping ErrMissingID naming method and the
// first of ids (name, value pairs) that is empty or only whitespace.
func checkIDs(method string, ids ...string) error {
	for i := 0; i+1 < len(ids); i += 2 {
		if strings.TrimSpace(ids[i+1]) == "" {
			return fmt.Errorf("client: %s: %s %w", method, ids[i], ErrMissingID)
		}
	}
	return nil
}

// projectPath is a project route's path. projectID is the project's slug or
// its id: the server takes either on every project route.
func projectPath(projectID, rest string) string {
	return "/api/v1/projects/" + url.PathEscape(projectID) + rest
}

// ListProjectProviders is GET /api/v1/projects/{projectID}/providers: the
// providers and models a session in the project may use, and its default
// while that is still allowed. It needs the permission starting a session
// does, so a project token can call it for its own project. projectID is
// the project's slug or id.
func (c *Client) ListProjectProviders(ctx context.Context, projectID string) (*ProjectProviders, error) {
	if err := checkIDs("ListProjectProviders", "project", projectID); err != nil {
		return nil, err
	}
	var out ProjectProviders
	if err := c.do(ctx, http.MethodGet, projectPath(projectID, "/providers"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// sessionsPath is the path of a project's sessions, which the API calls
// sessions, and sessionPath one session's, followed by rest.
func sessionsPath(projectID string) string { return projectPath(projectID, "/sessions") }

func sessionPath(projectID, sessionID, rest string) string {
	return projectPath(projectID, "/sessions/"+url.PathEscape(sessionID)+rest)
}

// ErrNewSessionOnly is SendMessage's error for a request that names a
// SessionID and also sets a field only a new session takes (Provider,
// Harness, Title, SingleReply, Unattended or HarnessImage). Nothing is
// sent.
var ErrNewSessionOnly = errors.New("provider, model, harness, title, single reply, unattended and harness image are for a new session only; leave them empty with a session id")

// SendMessage sends a message to a session and answers at once with the
// message as stored; it never waits for the agent (WaitForReply does).
// projectID is the project's slug or id, here and on every method below.
//
// With req.SessionID empty it starts a new session, whose first message
// this is: POST /api/v1/projects/{projectID}/sessions. req.Provider
// names the provider (by id or name) and model; leave it nil for the
// project's default (see SendMessageRequest.Provider).
//
// With a SessionID it is a message to that session: POST
// .../sessions/{sessionID}/messages. One sent while a turn is in
// flight is accepted and sent to the agent at once (IMM-2209), queued
// (Queued true) until the agent takes it in: folded into that turn between
// tool rounds, or run as the next turn. An ended idle or
// interrupted session is resumed; a stopped or failed one answers 409.
// Provider, Harness, Title, SingleReply and Unattended are then
// ErrNewSessionOnly: a session is unattended or not from its start. A
// single-reply session (SingleReply) refuses every follow-up with 409.
//
// Fresh (IMM-2221) runs a message to a session with none of its earlier
// turns; without a SessionID it is ErrFreshNeedsSession. A server that
// does not know the field refuses it (422) rather than run the turn with
// the history, and an answer whose message is not marked fresh is an error
// wrapping ErrFreshNotHonoured, returned with the response.
//
// A message with an OutputSchema asks for a structured reply (IMM-2191),
// which arrives as the message's StructuredOutput once its turn completes.
// A schema the client cannot use is an error before anything is sent.
// NewMessage builds a request that is checked before this is called; a
// hand-built SendMessageRequest works too, with OutputSchema's rules.
//
// An answer with no prompt id (a server older than IMM-2198 sends no
// message on a create) is an error wrapping ErrNoPromptID rather than a
// response nobody can wait on or watch. The message was still accepted,
// so the response comes back with that error: its SessionID (and, for a
// new session, Session) say what to stop or read.
func (c *Client) SendMessage(ctx context.Context, projectID string, req SendMessageRequest) (*SendMessageResponse, error) {
	if err := checkIDs("SendMessage", "project", projectID); err != nil {
		return nil, err
	}
	if req.SessionID != "" {
		// An empty SessionID starts a session; a blank one is a mistake.
		if err := checkIDs("SendMessage", "session", req.SessionID); err != nil {
			return nil, err
		}
	}
	if req.SessionID != "" && newSessionFields(req) {
		return nil, ErrNewSessionOnly
	}
	if req.Fresh && req.SessionID == "" {
		return nil, ErrFreshNeedsSession
	}
	if req.IdempotencyKey != "" {
		if err := CheckIdempotencyKey(req.IdempotencyKey); err != nil {
			return nil, err
		}
	}
	schema, err := resolveOutputSchema(req.OutputSchema)
	if err != nil {
		return nil, err
	}
	if err := checkTemperature(req.Temperature); err != nil {
		return nil, err
	}
	if req.SessionID != "" {
		body := struct {
			Message        string          `json:"message"`
			OutputSchema   json.RawMessage `json:"output_schema,omitempty"`
			Temperature    *float64        `json:"temperature,omitempty"`
			Attachments    []Attachment    `json:"attachments,omitempty"`
			Fresh          bool            `json:"fresh,omitempty"`
			IdempotencyKey string          `json:"idempotency_key,omitempty"`
		}{req.Message, schema, req.Temperature, req.Attachments, req.Fresh, req.IdempotencyKey}
		var out struct {
			Message  SessionMessage `json:"message"`
			Replayed bool           `json:"replayed"`
		}
		if err := c.do(ctx, http.MethodPost, sessionPath(projectID, req.SessionID, "/messages"), nil, body, &out); err != nil {
			return nil, err
		}
		r, err := checkPromptID(&SendMessageResponse{
			SessionID: req.SessionID, PromptID: out.Message.PromptID, Queued: out.Message.Queued, Message: out.Message,
			Replayed: out.Replayed, client: c, projectID: projectID,
		})
		if err == nil && req.Fresh && !out.Message.Fresh {
			err = fmt.Errorf("%w: the server answered message %q to session %q as not fresh", ErrFreshNotHonoured, r.PromptID, r.SessionID)
		}
		return r, err
	}
	var providerID, model string
	if p := req.Provider; p != nil {
		providerID, model = p.ID, p.Model
		if providerID == "" {
			providerID = p.Name
		}
	}
	if req.SubscriptionID != "" && providerID != "" {
		return nil, errors.New("client: SubscriptionID and a Provider ID or Name cannot both be set")
	}
	body := struct {
		ProviderID     string          `json:"provider_id,omitempty"`
		SubscriptionID string          `json:"subscription_id,omitempty"`
		Model          string          `json:"model,omitempty"`
		Harness        string          `json:"harness,omitempty"`
		Message        string          `json:"message"`
		Title          string          `json:"title,omitempty"`
		OutputSchema   json.RawMessage `json:"output_schema,omitempty"`
		SingleReply    bool            `json:"single_reply,omitempty"`
		Unattended     bool            `json:"unattended,omitempty"`
		Temperature    *float64        `json:"temperature,omitempty"`
		Attachments    []Attachment    `json:"attachments,omitempty"`
		IdempotencyKey string          `json:"idempotency_key,omitempty"`
		ImageID        string          `json:"image_id,omitempty"`
	}{providerID, req.SubscriptionID, model, req.Harness, req.Message, req.Title, schema, req.SingleReply, req.Unattended, req.Temperature, req.Attachments, req.IdempotencyKey, req.HarnessImage}
	var out struct {
		Session  Session        `json:"session"`
		Message  SessionMessage `json:"message"`
		Replayed bool           `json:"replayed"`
	}
	if err := c.do(ctx, http.MethodPost, sessionsPath(projectID), nil, body, &out); err != nil {
		return nil, err
	}
	return checkPromptID(&SendMessageResponse{
		SessionID: out.Session.ID, PromptID: out.Message.PromptID, Queued: out.Message.Queued,
		Message: out.Message, Session: &out.Session, Replayed: out.Replayed,
		client: c, projectID: projectID,
	})
}

// ErrFreshNotHonoured is wrapped by SendMessage's error when it sent a
// Fresh message (IMM-2221) and the server's answer does not mark the
// message fresh, so its turn may see the session's history. The message
// was accepted: the response comes back with the error, and its SessionID
// and PromptID say which message to stop or discount.
var ErrFreshNotHonoured = errors.New("the server did not mark the fresh message fresh")

// checkPromptID is r, with an error wrapping ErrNoPromptID when the server
// answered no prompt id.
func checkPromptID(r *SendMessageResponse) (*SendMessageResponse, error) {
	if r.PromptID == "" {
		return r, fmt.Errorf("%w: the server answered the message to session %q without one; it may predate IMM-2198", ErrNoPromptID, r.SessionID)
	}
	return r, nil
}

// ListSessions is GET /api/v1/projects/{projectID}/sessions: the
// project's sessions, newest first. A limit or offset of zero lets the
// server's default stand.
func (c *Client) ListSessions(ctx context.Context, projectID string, limit, offset int) ([]Session, error) {
	if err := checkIDs("ListSessions", "project", projectID); err != nil {
		return nil, err
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if offset > 0 {
		q.Set("offset", strconv.Itoa(offset))
	}
	var out struct {
		Sessions []Session `json:"sessions"`
	}
	if err := c.do(ctx, http.MethodGet, sessionsPath(projectID), q, nil, &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

// ListActivity is GET /api/v1/activity (IMM-2153): the sessions of the
// projects the caller reads sessions in, newest first, for the
// Activity dashboard. Any signed-in user may call it (IMM-2251); the server
// lists only the sessions in projects where the caller holds
// AgentConversations: Read, so a caller who reads nowhere gets an empty
// list, not an error. A project token and an install token are refused (403);
// an organization token holding AgentConversations: Read lists its own
// organization's sessions. Otherwise call it with a signed-in user's session
// (for example WithHeader("Cookie", ...)). The
// Sessions dashboard's listing (IMM-2495) is Statuses running and queued:
// a turn in progress, one waiting on a person included, or waiting for its
// provider's slot.
func (c *Client) ListActivity(ctx context.Context, f ActivityFilter) ([]ActivitySession, error) {
	q := url.Values{}
	if len(f.Statuses) > 0 {
		q.Set("status", strings.Join(f.Statuses, ","))
	}
	if f.OrganizationID != "" {
		q.Set("organization_id", f.OrganizationID)
	}
	if f.ProjectID != "" {
		q.Set("project_id", f.ProjectID)
	}
	if f.SessionID != "" {
		q.Set("session_id", f.SessionID)
	}
	if f.Model != "" {
		q.Set("model", f.Model)
	}
	if !f.UpdatedSince.IsZero() {
		q.Set("updated_since", f.UpdatedSince.UTC().Format(time.RFC3339Nano))
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.Offset > 0 {
		q.Set("offset", strconv.Itoa(f.Offset))
	}
	var out struct {
		Sessions []ActivitySession `json:"sessions"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v1/activity", q, nil, &out); err != nil {
		return nil, err
	}
	return out.Sessions, nil
}

// GetSession is GET .../sessions/{sessionID}: the session, its
// messages and, while it is in flight, its live view.
func (c *Client) GetSession(ctx context.Context, projectID, sessionID string) (*SessionDetail, error) {
	if err := checkIDs("GetSession", "project", projectID, "session", sessionID); err != nil {
		return nil, err
	}
	var out SessionDetail
	if err := c.do(ctx, http.MethodGet, sessionPath(projectID, sessionID, ""), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetSessionSince is GetSession with only the messages from the one whose
// prompt id is promptID (SendMessageResponse.PromptID) on (IMM-2456), so a
// poll of a long session reads a few messages rather than its history.
// The session and its live view are as GetSession's. A prompt id that
// names no message of the session is a 422 *APIError whose field error is
// at query.since. A server older than the since parameter ignores it and
// answers every message, as GetSession; a caller that looks its message
// up by prompt id works with either. An empty promptID is GetSession.
func (c *Client) GetSessionSince(ctx context.Context, projectID, sessionID, promptID string) (*SessionDetail, error) {
	if err := checkIDs("GetSessionSince", "project", projectID, "session", sessionID); err != nil {
		return nil, err
	}
	var q url.Values
	if promptID != "" {
		q = url.Values{"since": {promptID}}
	}
	var out SessionDetail
	if err := c.do(ctx, http.MethodGet, sessionPath(projectID, sessionID, ""), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// unknownSince reports whether err is the server's answer to a since that
// names no message of the session: a 422 at query.since (IMM-2456).
func unknownSince(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusUnprocessableEntity {
		return false
	}
	for _, d := range apiErr.Errors {
		if d.Location == "query.since" {
			return true
		}
	}
	return false
}

// ListEvents is GET .../sessions/{sessionID}/events: one page of the
// session's stored events after afterSeq (zero for the first page). The
// next page is the call with NextAfterSeq.
func (c *Client) ListEvents(ctx context.Context, projectID, sessionID string, afterSeq int64) (*EventPage, error) {
	if err := checkIDs("ListEvents", "project", projectID, "session", sessionID); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("after_seq", strconv.FormatInt(afterSeq, 10))
	var out EventPage
	if err := c.do(ctx, http.MethodGet, sessionPath(projectID, sessionID, "/events"), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StopSession is POST .../sessions/{sessionID}/stop: it stops the
// harness, waits for the final status and answers the session. A session
// with no run anywhere, stored idle or interrupted (as an API restart leaves
// one), is marked stopped (IMM-2466). A 409 is "the conversation has ended" (the server's text, which still says conversation),
// or, with a detail saying to try again, one in flight on another server.
func (c *Client) StopSession(ctx context.Context, projectID, sessionID string) (*SessionDetail, error) {
	if err := checkIDs("StopSession", "project", projectID, "session", sessionID); err != nil {
		return nil, err
	}
	var out SessionDetail
	if err := c.do(ctx, http.MethodPost, sessionPath(projectID, sessionID, "/stop"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CompactResponse is what Compact answers: the compaction's RequestID,
// which the Compaction events that answer it carry, and who asked and when
// (a repeat while one runs answers the first request).
type CompactResponse struct {
	RequestID   string    `json:"request_id"`
	RequestedBy string    `json:"requested_by"`
	RequestedAt time.Time `json:"requested_at"`
}

// Compact is POST .../sessions/{sessionID}/compact (IMM-2455): it asks
// the session's harness to compact the agent's context now, as /compact
// would. Compaction events with trigger COMPACTION_TRIGGER_MANUAL and the
// response's RequestID follow (Handlers.Compaction): a STARTED, then exactly
// one FINISHED, with Error set when it failed; then a ContextUsage reading
// shows the new fill (also Session.Context on GetSession). Messages sent
// meanwhile are accepted and wait. It needs AgentMessages: Create, as
// SendMessage does. Errors (an *APIError): 409 when a turn is running or a
// message is queued (compaction is not queued: retry once the session is
// idle), when the harness has not started, is not running (it went idle
// and stopped: send a message first), the session ended, or it runs on
// another server; 501 when its harness cannot compact on request
// (Capabilities.CompactContext unset, as for every unattended session).
func (c *Client) Compact(ctx context.Context, projectID, sessionID string) (*CompactResponse, error) {
	if err := checkIDs("Compact", "project", projectID, "session", sessionID); err != nil {
		return nil, err
	}
	var out CompactResponse
	if err := c.do(ctx, http.MethodPost, sessionPath(projectID, sessionID, "/compact"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkRead is PUT .../sessions/{sessionID}/read (IMM-2505): it advances
// the signed-in caller's read marker to seq, the highest event seq seen. The
// marker only moves forward and is capped at the last stored event; the
// result is the marker after the write. A project token is refused (403).
func (c *Client) MarkRead(ctx context.Context, projectID, sessionID string, seq int64) (int64, error) {
	if err := checkIDs("MarkRead", "project", projectID, "session", sessionID); err != nil {
		return 0, err
	}
	var out struct {
		Seq int64 `json:"seq"`
	}
	if err := c.do(ctx, http.MethodPut, sessionPath(projectID, sessionID, "/read"), nil, map[string]int64{"seq": seq}, &out); err != nil {
		return 0, err
	}
	return out.Seq, nil
}

// DeleteSession is DELETE .../sessions/{sessionID}: it deletes the
// session for good, with its messages, events and attachment records,
// stopping it first when it is in flight on the serving server. It needs
// AgentConversations: Delete (a Project Manager); no project token role
// holds it. 404 for an unknown session; 409 while it is in flight on
// another server (try again shortly).
func (c *Client) DeleteSession(ctx context.Context, projectID, sessionID string) error {
	if err := checkIDs("DeleteSession", "project", projectID, "session", sessionID); err != nil {
		return err
	}
	return c.do(ctx, http.MethodDelete, sessionPath(projectID, sessionID, ""), nil, nil, nil)
}

// DeletedSessions is what DeleteSessions deleted.
type DeletedSessions struct {
	// Matched is how many of the project's sessions were in the statuses
	// named when the call listed them; it deletes the oldest 100 of them.
	Matched int `json:"matched"`
	// Deleted is how many sessions were deleted.
	Deleted int `json:"deleted"`
	// Skipped is how many listed were left in place: in flight on another
	// server, a harness still up, busy or starting, or still stopping when
	// the wait ended.
	Skipped int `json:"skipped"`
	// StoppedIDs are the skipped sessions this call stopped but could not
	// delete: they are now stopped, so a retry by status will not list
	// them. Delete each with DeleteSession.
	StoppedIDs []string `json:"stopped_ids"`
	// HasMore says more matched than one call deletes (100): call again.
	HasMore bool `json:"has_more"`
}

// DeleteSessions is DELETE /api/v1/projects/{projectID}/sessions: it
// deletes the oldest limit (1 to 100) of the project's sessions whose status
// is one of statuses (at least one; "queued" clears the sessions waiting for
// a provider slot), each as DeleteSession does. The limit is required, so a
// delete always names the number it was confirmed for: CountSessions gives
// the number that matches now.
func (c *Client) DeleteSessions(ctx context.Context, projectID string, limit int, statuses ...string) (*DeletedSessions, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("client: DeleteSessions: limit must be 1 to 100")
	}
	return c.bulkSessions(ctx, "DeleteSessions", projectID, statuses, url.Values{"limit": {strconv.Itoa(limit)}})
}

// CountSessions is DeleteSessions as a dry run: it deletes nothing and
// returns how many of the project's sessions are in statuses (Matched), and
// HasMore when that is more than one DeleteSessions call deletes (100).
func (c *Client) CountSessions(ctx context.Context, projectID string, statuses ...string) (*DeletedSessions, error) {
	return c.bulkSessions(ctx, "CountSessions", projectID, statuses, url.Values{"dry_run": {"true"}})
}

func (c *Client) bulkSessions(ctx context.Context, method, projectID string, statuses []string, q url.Values) (*DeletedSessions, error) {
	if err := checkIDs(method, "project", projectID); err != nil {
		return nil, err
	}
	if len(statuses) == 0 {
		return nil, fmt.Errorf("client: %s: name at least one status", method)
	}
	q.Set("status", strings.Join(statuses, ","))
	var out DeletedSessions
	if err := c.do(ctx, http.MethodDelete, sessionsPath(projectID), q, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Stream polls ListEvents from afterSeq until ctx ends and delivers the
// session's events as they arrive, in seq order and without duplicates. It
// waits 500ms between polls while a page is empty. The channel closes when
// ctx ends; an API error during a poll ends the stream the same way, so
// callers that need the error should poll ListEvents or GetSession
// themselves.
//
// Deprecated: use Watch, which returns the error that ended it, retries a
// transient one, ends with the session, and decodes each event into its
// own type. Stream's channel cannot say why it closed.
func (c *Client) Stream(ctx context.Context, projectID, sessionID string, afterSeq int64) <-chan Event {
	out := make(chan Event)
	go func() {
		defer close(out)
		last := afterSeq
		for {
			page, err := c.ListEvents(ctx, projectID, sessionID, last)
			if err != nil {
				return
			}
			if len(page.Events) == 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(streamPollInterval):
					continue
				}
			}
			for _, e := range page.Events {
				if e.Seq <= last {
					continue
				}
				select {
				case out <- e:
					last = e.Seq
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out
}

// do performs the request and decodes the JSON answer. An error answer,
// which huma encodes as problem JSON, comes back as an *APIError with its
// status and detail.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	err := c.send(ctx, method, path, query, in, out)
	if err != nil {
		c.logRequestError(ctx, method, path, err)
	}
	return err
}

// send is do without the logging.
func (c *Client) send(ctx context.Context, method, path string, query url.Values, in, out any) error {
	rawURL := c.base + path
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.decorate(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiErrorFrom(resp.StatusCode, data)
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &APIError{Status: resp.StatusCode, Detail: "the answer was not valid JSON"}
	}
	return nil
}

// decorate adds the client's headers, host, organization and token to req.
func (c *Client) decorate(req *http.Request) {
	for k, vs := range c.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if c.host != "" {
		req.Host = c.host
	}
	if c.org != "" {
		req.Header.Set(OrganizationHeader, c.org)
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}

// apiErrorFrom reads huma's problem JSON body of an error answer.
func apiErrorFrom(status int, data []byte) *APIError {
	e := &APIError{Status: status}
	var problem struct {
		Detail string        `json:"detail"`
		Errors []ErrorDetail `json:"errors"`
	}
	if err := json.Unmarshal(data, &problem); err == nil {
		e.Detail = problem.Detail
		e.Errors = problem.Errors
	}
	return e
}
