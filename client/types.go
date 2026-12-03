package client

import (
	"encoding/json"
	"time"
)

// The types below mirror the JSON of the /sessions endpoints
// (served by server/sessions.go, with the harness types it serves) field for field, so
// this package can be vendored on its own without importing the server.
// Since IMM-2662 the API, its JSON and the client all say session; the
// older /conversations paths still answer, with conversation JSON, until
// IMM-2666 removes them, and this client no longer calls them.

// Project is one project as GET /api/v1/projects shows it. Which
// providers and models it may use is ListProjectProviders' answer, a
// concrete list; the API's allowed_providers is the settings form (null
// for every provider) and is not decoded here.
type Project struct {
	ID string `json:"id"`
	// Slug is unique within the project's organization, not across the
	// instance. A path naming the project by it is resolved in one
	// organization: the one WithOrganization names, else a project
	// token's own, else a signed-in caller's only one; a caller with no
	// single organization who names none gets 400. ID works anywhere.
	Slug string `json:"slug"`
	Name string `json:"name"`
	// OrganizationID and OrganizationSlug name the organization the project
	// belongs to.
	OrganizationID   string `json:"organization_id"`
	OrganizationSlug string `json:"organization_slug"`
	// CreatedBy is the creator's Google account id. It is empty in a
	// project token's list, which does not show who created the project.
	CreatedBy string `json:"created_by"`
	// DefaultProvider is the provider and model a session created
	// without them uses, or nil when the project has none. Its ID and Model
	// are set and its Name and Models empty: the project listing names the
	// provider by id only (ListProjectProviders' default carries the name
	// too). Once the default provider has been deleted, ID is empty and
	// Model is kept, so a create without a provider says why it is refused.
	// On the wire it is the API's default, {"provider_id", "model"}.
	DefaultProvider *Provider `json:"-"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// wireDefault is a project's default as the API sends it, on a project
// and on its providers list. ProviderID is null on a project once the
// provider has been deleted; the providers list leaves such a default out.
type wireDefault struct {
	ProviderID *string `json:"provider_id"`
	Model      string  `json:"model"`
}

// providerFromWire is d as a Provider: nil for no default, an empty ID for
// a deleted provider.
func providerFromWire(d *wireDefault) *Provider {
	if d == nil {
		return nil
	}
	p := &Provider{Model: d.Model}
	if d.ProviderID != nil {
		p.ID = *d.ProviderID
	}
	return p
}

// providerToWire is p as the API's default: nil for nil, a null
// provider_id for an empty ID.
func providerToWire(p *Provider) *wireDefault {
	if p == nil {
		return nil
	}
	d := &wireDefault{Model: p.Model}
	if p.ID != "" {
		id := p.ID
		d.ProviderID = &id
	}
	return d
}

// projectFields is Project without its JSON methods.
type projectFields Project

// UnmarshalJSON decodes a project, its default into DefaultProvider.
func (p *Project) UnmarshalJSON(b []byte) error {
	if isNull(b) {
		return nil
	}
	var w struct {
		projectFields
		Default *wireDefault `json:"default"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*p = Project(w.projectFields)
	p.DefaultProvider = providerFromWire(w.Default)
	return nil
}

// MarshalJSON encodes a project as the API does, DefaultProvider as its
// default.
func (p Project) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		projectFields
		Default *wireDefault `json:"default"`
	}{projectFields(p), providerToWire(p.DefaultProvider)})
}

// ProjectProviders is GET .../providers: what a session in the project
// may use.
type ProjectProviders struct {
	// Providers are the providers the project may use, sorted by name:
	// every provider when the project is not restricted. It is what the
	// project is allowed to use: a provider that is not set up (no
	// credential or base URL) is still listed and fails at create.
	Providers []Provider `json:"providers"`
	// DefaultProvider is the project's default provider and model while
	// the project may still use it; nil when it has none or it is no
	// longer allowed. Its ID, Name and Model are set (the provider is one
	// of Providers, which names it) and its Models empty: the listed
	// provider's Models say what else may be used. On the wire it is the
	// API's default, {"provider_id", "model"}.
	DefaultProvider *Provider `json:"-"`
}

// projectProvidersFields is ProjectProviders without its JSON methods.
type projectProvidersFields ProjectProviders

// UnmarshalJSON decodes a providers list, its default into
// DefaultProvider with the name of the listed provider it names.
func (pp *ProjectProviders) UnmarshalJSON(b []byte) error {
	if isNull(b) {
		return nil
	}
	var w struct {
		projectProvidersFields
		Default *wireDefault `json:"default"`
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*pp = ProjectProviders(w.projectProvidersFields)
	pp.DefaultProvider = providerFromWire(w.Default)
	if d := pp.DefaultProvider; d != nil {
		for _, p := range pp.Providers {
			if p.ID == d.ID {
				d.Name = p.Name
				break
			}
		}
	}
	return nil
}

// MarshalJSON encodes a providers list as the API does, DefaultProvider as
// its default.
func (pp ProjectProviders) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		projectProvidersFields
		Default *wireDefault `json:"default"`
	}{projectProvidersFields(pp), providerToWire(pp.DefaultProvider)})
}

// Provider is a provider and, where one is chosen, its model. It is the one
// provider type of the client (IMM-2204), and which fields are set depends
// on where it comes from:
//
//   - in ListProjectProviders' Providers: ID, Name and Models, the models
//     the project may use on it; Model is empty;
//   - as a default (Project.DefaultProvider, ProjectProviders.DefaultProvider):
//     ID and Model, and Name where the providers list names it; Models is
//     empty;
//   - on a request (SendMessageRequest.Provider, MessageBuilder.WithProvider):
//     the provider and model to use, see SendMessageRequest.Provider.
//
// It carries no credential or base URL.
type Provider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Model is the chosen model: set on a default and on a request, empty
	// in a listing.
	Model string `json:"model,omitempty"`
	// Models are exactly the model ids the project may use on this
	// provider, and a create refuses any other: the provider's allowed
	// models narrowed by the project, or, when neither limits them, the ids
	// the provider's upstream lists. An empty list means that upstream
	// could not be listed right now, so no model can be used on the
	// provider until it can (a create answers 503). A provider the project
	// may use no model of for any other reason is left out entirely. Models
	// is set in a listing only, and ignored on a request.
	Models []string `json:"models"`
}

// unset reports whether p chooses nothing: nil, or no ID, Name or Model
// (Models alone is ignored on a request). A new session sends the same
// body for it as for no provider, so a message to an existing session
// accepts it too.
func (p *Provider) unset() bool {
	return p == nil || (p.ID == "" && p.Name == "" && p.Model == "")
}

// WithModel is a copy of p with Model set to model, so a listed provider
// or a default can be chosen with a model:
//
//	NewMessage().WithProvider(choices.Providers[0].WithModel("gpt-5"))
//
// A nil p is the project's default provider, so nil.WithModel(m) is
// &Provider{Model: m}: model m on the default provider.
func (p *Provider) WithModel(model string) *Provider {
	if p == nil {
		return &Provider{Model: model}
	}
	c := *p
	c.Model = model
	return &c
}

// SendMessageRequest is SendMessage's request: a message to a session,
// which starts a new one when SessionID is empty.
type SendMessageRequest struct {
	// SessionID is the session to send to. Empty starts a new session,
	// whose first message this is.
	SessionID string
	Message   string
	// OutputSchema asks for a structured reply (IMM-2191): the turn's
	// reply must then be a JSON value matching it, and arrives as the
	// message's StructuredOutput (decode it with DecodeStructured, or let
	// WaitForReply wait for it). nil means an unstructured message.
	//
	// A json.RawMessage or *string is the schema's JSON text, sent as is,
	// for a schema known only at run time (a workflow step's, say, or one
	// SchemaFor made); it must be a JSON object, and empty text, the text
	// null or a nil *string is unstructured. A map[string]any (exactly that
	// type) is a hand-written schema: it is encoded with encoding/json and
	// checked as schema text is, and a nil one is unstructured; an empty,
	// non-nil one is the schema {}, which any JSON value matches. A
	// *map[string]any is not this case: it asks for its Go type's schema,
	// as below. Any other
	// value asks for the schema of its Go type, as SchemaFor derives it:
	// the value is never read, so Answer{} and (*Answer)(nil) both ask for
	// SchemaFor[Answer], and a map[string]string or a named map type asks
	// for a map's schema.
	// A plain string, a []byte or a *json.RawMessage is not schema text
	// (IMM-2197): it is a type whose root is not an object, which is an
	// error saying to pass json.RawMessage(text) or a *string. The server
	// answers 422 for a schema that is over 64 KiB or 32 levels deep, does
	// not compile, or refers to anything outside itself.
	OutputSchema any
	// Attachments are files for the message, of any type, by URL
	// (IMM-2220). The server fetches each once, when it accepts the
	// message, from an origin it allows; an image or a PDF goes to the
	// model as a content block, anything else is written as a file into
	// the session's working directory and named in the message. A message
	// with attachments is never folded into a running turn. See
	// MessageBuilder.WithAttachment.
	Attachments []Attachment

	// Temperature is the sampling temperature for this message's turn
	// (IMM-2219): the turn's main model calls are made with it. nil means
	// the provider's default. It is a per-turn hint: the session keeps its
	// provider and model, and each message chooses its own (a follow-up
	// without one runs at the default again). It must be from
	// MinTemperature to MaxTemperature, which Build and SendMessage check;
	// the server then holds it to the provider's own range (0 to 2 on
	// Ollama and OpenAI-compatible ones) and answers 422 naming
	// body.temperature outside it, on an Anthropic provider whatever the
	// value (Claude models take no temperature; use OutputSchema for
	// repeatable answers), or when the session's harness cannot honour a
	// temperature.
	Temperature *float64
	// Fresh runs this message's turn with none of the session's earlier
	// turns (IMM-2221): the agent sees only this message and the session's
	// own setup (system prompt, tools, model), while the session and its
	// harness stay warm for the next message. It is a side turn: the next
	// message that is not fresh continues the session as it stood before,
	// without this message or its reply, and every fresh message is fresh
	// on its own. A fresh message is never folded into a running turn; it
	// waits for the turn before it. It is for an existing session only
	// (SessionID set; else ErrFreshNeedsSession), and it is never implied:
	// false, or the field left out, continues the session.
	Fresh bool

	// IdempotencyKey names this send so that sending it again answers the
	// first send instead of sending twice (IMM-2218): a retry after a
	// crash, or a pipeline that may deliver one task twice. Empty sends no
	// key. It is 1 to 255 printable ASCII characters with no space
	// (CheckIdempotencyKey); a pipeline's task and step ids make a good
	// one. It is unique per sender in the project for a new session and in the
	// session for a follow-up, and the server keeps it for 7 days.
	//
	// A repeat with the same key and the same request answers the first
	// send's SessionID and PromptID, with the message as it is now
	// (Replayed true), and starts, sends and bills nothing, whatever has
	// happened to the session since. The same key with a different request
	// (another message, schema or sender, or for a new session any other
	// field) is a 422 *APIError. A repeat sent while the first is still
	// being accepted on another server is a 409 (try again shortly): at
	// once for a follow-up, and for a new session after waiting up to 10
	// seconds for the first send to be stored.
	IdempotencyKey string

	// The fields below are for a new session only: with a SessionID they
	// are an error, before anything is sent.

	// Provider is the provider and model to use (IMM-2204):
	//
	//   - nil: the project's default provider and model;
	//   - &Provider{Model: m}: model m on the project's default provider;
	//   - &Provider{ID: idOrName, Model: m}: that provider and model. ID
	//     takes the provider's id or its name; with ID empty, Name is sent
	//     instead, so a Provider with only its Name set names that provider
	//     rather than falling back to the default.
	//
	// Model is required with a provider (else a 422). Models is ignored, so
	// a listed provider can be passed as it is, with WithModel. The default
	// cases need a project default (else a 422). On the wire this is the
	// create's provider_id and model.
	Provider *Provider
	// SubscriptionID runs the new session on the caller's own Claude
	// subscription (IMM-2958) instead of a provider: the id of one of their
	// active subscriptions, with the Claude model in Provider.Model (an alias
	// such as "sonnet" or a "claude-..." name). Not with a Provider that names
	// an ID or Name (an error before anything is sent). Another user's id is a
	// 404 and one that is not signed in a 409. On the wire this is the create's
	// subscription_id.
	SubscriptionID string
	// Harness defaults to claude-agent-sdk, the only harness today.
	Harness string
	// Title is the session's title, optional.
	Title string
	// SingleReply stops the new session once this first message's turn
	// completes, success or failure (IMM-2222). The server stores the
	// turn's completion and reply first, so WaitForReply and Watch still
	// return the reply (not a *SessionEndedError); the session then ends
	// stopped, and a follow-up to it is a 409.
	SingleReply bool

	// Unattended runs the session with no tools and no permission prompts
	// or questions, for the life of the session (IMM-2217): the agent can
	// only answer from the message, including a structured reply. A turn
	// whose agent attempts a tool fails with FailureUnattendedTool, and a
	// harness that asks for a decision stops the session. It cannot be
	// turned on or off later.
	Unattended bool

	// HarnessImage is the id of the catalog image the session's harness
	// runs (IMM-2483), one the project allows; empty for the project's
	// default image. The session keeps it on every resume, even after the
	// project removes it; an image the project does not allow is a 422. On
	// the wire this is the create's image_id.
	HarnessImage string
}

// SendMessageResponse is SendMessage's answer: the message as stored. None
// of it waits for the agent; WaitForReply and Watch do.
type SendMessageResponse struct {
	// SessionID is the session the message went to: the request's, or the
	// new session's.
	SessionID string
	// PromptID names the message's turn: the turn_started and
	// turn_completed events that answer it carry it, and WaitForReply
	// takes it.
	PromptID string
	// Queued is true until the agent takes the message in (IMM-2209):
	// while it waits for the harness to start (a new session's first
	// message), for a free slot under its provider's concurrency limit, or
	// for the agent to pick it up mid-turn or after the turn in flight.
	Queued bool
	// Message is the message as the server stored it.
	Message SessionMessage
	// Session is the new session, running, when the request started one;
	// nil for a message to an existing session.
	Session *Session
	// Replayed is true when the request repeated an earlier send's
	// IdempotencyKey (IMM-2218): the response is that send's, its Message
	// and Session as they are now, so Queued and Message say where it
	// stands rather than how it was first accepted, and nothing was sent.
	Replayed bool

	// client and projectID are what SendMessage sent with, for Watch.
	client    *Client
	projectID string
}

// Session is one session as the API shows it.
type Session struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	CreatedBy string `json:"created_by"`
	Title     string `json:"title"`
	Harness   string `json:"harness"`
	// Provider is the provider and model the session runs on (IMM-2204):
	// ID, Name (the provider's name when the session started) and Model;
	// Models is empty. Once the provider has been deleted, ID is empty and
	// Name and Model are kept. It is never nil on a session the API sent.
	// On the wire it is the API's provider_id, provider_name and model.
	Provider  *Provider       `json:"-"`
	Status    string          `json:"status"`
	Summary   *SessionSummary `json:"summary"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
	// Branch is the git branch the session's workspace is on, as its
	// harness last reported it (IMM-2952); empty when it has none.
	Branch string `json:"branch,omitempty"`

	// SingleReply: the session was started with SingleReply (IMM-2222),
	// so it stops itself once its first message's turn completes and
	// takes no follow-up.
	SingleReply bool `json:"single_reply"`

	// Unattended is whether the session was started unattended (IMM-2217,
	// SendMessageRequest.Unattended).
	Unattended bool `json:"unattended"`

	// HarnessImage is the catalog image the session runs (IMM-2483,
	// SendMessageRequest.HarnessImage), and HarnessImageReference the image
	// reference its first launch ran; both empty for a session started
	// before images could be chosen, or from a server older than them.
	HarnessImage          string `json:"image_id"`
	HarnessImageReference string `json:"image_reference"`

	// Context is how full the session's context was at the latest reading
	// (IMM-2455), on GetSession only: nil when no reading was ever received.
	// Use ContextUsage to read it. Compacting is set while a Compact runs.
	Context    *SessionContext `json:"context"`
	Compacting bool            `json:"compacting"`

	// LastSeq is the highest seq of the session's stored events (0 when it
	// has none), on GetSession and GetSessionSince only (IMM-2467). WaitForReply
	// opens the event stream after it, so the stream does not replay the
	// history. Nil on a server that predates the field.
	LastSeq *int64 `json:"last_seq,omitempty"`
}

// SessionContext is a reading of how full a session's context is
// (IMM-2455). UsedTokens is the context's size, WindowTokens the window it
// is measured against (0 when the harness did not say), Fraction their
// ratio (0 with no window; above 1 when over it). Estimated is set when
// UsedTokens is an estimate, which it always is for the Claude harness.
// MeasuredAt is when the server received it: the harness reads it after
// each turn of the root agent and after each compaction, so it lags a turn
// that is running.
type SessionContext struct {
	UsedTokens   int64     `json:"used_tokens"`
	WindowTokens int64     `json:"window_tokens"`
	Fraction     float64   `json:"fraction"`
	Estimated    bool      `json:"estimated"`
	Model        string    `json:"model"`
	MeasuredAt   time.Time `json:"measured_at"`
}

// ContextUsage is the session's latest context reading, and false when it
// has none (a harness that does not report it, or no turn finished yet).
func (s Session) ContextUsage() (SessionContext, bool) {
	if s.Context == nil {
		return SessionContext{}, false
	}
	return *s.Context, true
}

// wireSessionProvider is a session's provider as the API sends it, on a
// session and an activity row (which has no provider_id).
type wireSessionProvider struct {
	ProviderID   *string `json:"provider_id"`
	ProviderName string  `json:"provider_name"`
	Model        string  `json:"model"`
}

func (w wireSessionProvider) provider() *Provider {
	p := &Provider{Name: w.ProviderName, Model: w.Model}
	if w.ProviderID != nil {
		p.ID = *w.ProviderID
	}
	return p
}

func sessionProviderToWire(p *Provider) wireSessionProvider {
	if p == nil {
		return wireSessionProvider{}
	}
	w := wireSessionProvider{ProviderName: p.Name, Model: p.Model}
	if p.ID != "" {
		id := p.ID
		w.ProviderID = &id
	}
	return w
}

// sessionFields is Session without its JSON methods.
type sessionFields Session

// UnmarshalJSON decodes a session, its provider_id, provider_name and
// model into Provider.
func (s *Session) UnmarshalJSON(b []byte) error {
	if isNull(b) {
		return nil
	}
	var w struct {
		sessionFields
		wireSessionProvider
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*s = Session(w.sessionFields)
	s.Provider = w.wireSessionProvider.provider()
	return nil
}

// MarshalJSON encodes a session as the API does, Provider as its
// provider_id, provider_name and model.
func (s Session) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		sessionFields
		wireSessionProvider
	}{sessionFields(s), sessionProviderToWire(s.Provider)})
}

// SessionSummary is what a session did, counted from its events.
type SessionSummary struct {
	WallTimeMS  int64    `json:"wall_time_ms"`
	TotalTimeMS int64    `json:"total_time_ms"`
	Messages    int      `json:"messages"`
	Turns       int      `json:"turns"`
	ToolCalls   int      `json:"tool_calls"`
	SubAgents   int      `json:"sub_agents"`
	ErrorCount  int      `json:"error_count"`
	Errors      []string `json:"errors"`
	FinalAnswer string   `json:"final_answer"`
	Events      int64    `json:"events"`
	// EndReason is what ended the harness, once something has: stopped,
	// idle_timeout (legacy: no longer written since IMM-2638), interrupted (only a single-reply session the server's
	// shutdown ended before its turn completed; it fails), lost (it stopped
	// responding: the session fails mid-turn, ends idle between turns),
	// run_cap (a turn ran past its provider's run cap; the session fails),
	// no_hello (a new session's harness never said Hello; it fails), or
	// out_of_memory (the harness's container was killed at its memory limit;
	// Errors says so; IMM-2619). deadline appears only on
	// sessions stored before the server dropped its 2-hour max run
	// (IMM-2201). Empty while in flight and for any other ending.
	EndReason string `json:"end_reason"`
}

// SessionMessage is one message sent in a session.
// Attachment is one file of a message, by reference (IMM-2220). URL is
// fetched once, when the server accepts the message; a presigned URL need
// only be valid until then, and its query string is never stored or shown.
// MediaType, if set, is checked against the bytes for an image or a PDF;
// Name is the file name, else the URL path's last segment.
//
// ProjectPath names a file of the session's project instead (IMM-2432), such
// as one uploaded to chat_attachments/: the server reads it through the files
// broker as the sender, who needs ProjectFiles: Read in the project. Give
// URL or ProjectPath, not both.
type Attachment struct {
	URL         string `json:"url,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
	MediaType   string `json:"media_type,omitempty"`
	Name        string `json:"name,omitempty"`
}

// MessageAttachment is an attachment as a message shows it: its URL
// without the query string, its name, the type Huddle settled on (the
// sniffed one for an image or a PDF, else the one given, else the sniffed
// one), both of those types, and its size.
type MessageAttachment struct {
	URL string `json:"url,omitempty"`
	// ProjectPath is the project file the attachment was read from, empty for
	// one fetched by URL (IMM-2432).
	ProjectPath       string `json:"project_path,omitempty"`
	Name              string `json:"name"`
	MediaType         string `json:"media_type"`
	SniffedMediaType  string `json:"sniffed_media_type"`
	DeclaredMediaType string `json:"declared_media_type,omitempty"`
	SizeBytes         int    `json:"size_bytes"`
}

type SessionMessage struct {
	N        int    `json:"n"`
	PromptID string `json:"prompt_id"`
	// Message is the message as sent: your prompt text, not the agent's
	// answer, which is Reply.
	Message     string     `json:"message"`
	CreatedBy   string     `json:"created_by"`
	SentAt      time.Time  `json:"sent_at"`
	TurnID      string     `json:"turn_id"`
	CompletedAt *time.Time `json:"completed_at"`
	Success     *bool      `json:"success"`
	// Queued is true until the agent takes the message in (IMM-2209). A
	// message sent while a turn runs goes to the harness at once, and the
	// agent folds it into that turn between tool rounds or runs it next. A
	// queued message survives the session stopping between turns: the
	// server resumes the session to send it. Only a stop by a person or a
	// failure leaves it unsent, and then Queued is false.
	Queued bool `json:"queued"`
	// ConsumedAt is when the agent took the message in (IMM-2209), nil
	// while queued, for one never taken in, and from a server before it
	// recorded this. A message folded into a turn shares that turn's
	// TurnID, Reply and StructuredOutput: one answer for every message the
	// turn took in.
	ConsumedAt *time.Time `json:"consumed_at"`
	// OutputSchema is the JSON Schema the message was sent with, nil for an
	// unstructured message (IMM-2191).
	OutputSchema json.RawMessage `json:"output_schema"`
	// Temperature is the sampling temperature the message was sent with,
	// nil for the provider's default (IMM-2219).
	Temperature *float64 `json:"temperature"`
	// StructuredOutput is the turn's structured reply once a structured
	// message's turn has succeeded, nil otherwise. It is agent output.
	// DecodeStructured decodes it.
	StructuredOutput json.RawMessage `json:"structured_output"`
	// Error is why the turn failed, once it has.
	Error string `json:"error"`
	// Failure is FailureStructuredOutputRetries or
	// FailureStructuredOutputInvalid when a structured turn failed for
	// want of a usable structured reply, FailureUnattendedTool when an
	// unattended session's turn attempted a tool or asked for a decision,
	// FailureStopped or FailureInterrupted when a stop cut the turn off
	// (IMM-2209), and empty otherwise.
	Failure string `json:"failure"`
	// Reply is the agent's answer once the turn has succeeded (IMM-2212):
	// the text of the root agent's last message in the turn, never a
	// sub-agent's. It is empty while the turn is open, when it failed or
	// ended with no text, and for a message the server stored before it
	// kept replies. A structured message's value is StructuredOutput; Reply
	// is whatever text came with it. The server keeps at most 256 KiB of
	// it (a longer reply is cut, ending in ...; the events hold it whole).
	// It is agent output: treat it as data.
	Reply string `json:"reply"`
	// Fresh is whether the message asked for a fresh turn (IMM-2221): its
	// turn saw none of the session's earlier turns. False from a server
	// before it recorded this.
	Fresh bool `json:"fresh"`
	// Attachments are the message's attachments, in order (IMM-2220).
	Attachments []MessageAttachment `json:"attachments,omitempty"`
}

// UnmarshalJSON decodes a message, leaving OutputSchema and
// StructuredOutput nil for JSON null.
func (m *SessionMessage) UnmarshalJSON(b []byte) error {
	type plain SessionMessage
	if err := json.Unmarshal(b, (*plain)(m)); err != nil {
		return err
	}
	if string(m.OutputSchema) == "null" {
		m.OutputSchema = nil
	}
	if string(m.StructuredOutput) == "null" {
		m.StructuredOutput = nil
	}
	return nil
}

// SessionDetail is GetSession's and StopSession's answer: the session, its
// messages and, while it is in flight on the server, the live agent tree.
type SessionDetail struct {
	Session  Session          `json:"session"`
	Messages []SessionMessage `json:"messages"`
	View     *View            `json:"view"`
}

// View is the live agent tree of a session in flight.
type View struct {
	Helloed        bool   `json:"helloed"`
	HarnessKind    string `json:"harness_kind"`
	HarnessVersion string `json:"harness_version"`
	Lost           bool   `json:"lost"`
	// Stopping is set from the moment a stop of the run is accepted (a
	// person's StopSession, the run cap, a lost or superseded harness)
	// until the run ends (IMM-2263). A shutdown between turns never sets it.
	Stopping bool    `json:"stopping"`
	Gap      bool    `json:"gap"`
	Roots    []Agent `json:"roots"`
}

// Agent is one agent of a View.
type Agent struct {
	ID               string  `json:"id"`
	ParentID         string  `json:"parent_id"`
	ParentToolCallID string  `json:"parent_tool_call_id"`
	Name             string  `json:"name"`
	Model            string  `json:"model"`
	Provider         string  `json:"provider"`
	State            string  `json:"state"`
	Activity         string  `json:"activity"`
	Background       bool    `json:"background"`
	Terminal         bool    `json:"terminal"`
	Error            string  `json:"error"`
	TurnOpen         bool    `json:"turn_open"`
	LastMessage      string  `json:"last_message"`
	ProviderError    string  `json:"provider_error"`
	Cwd              string  `json:"cwd"`
	WorktreePath     string  `json:"worktree_path"`
	Tasks            []Task  `json:"tasks"`
	Tools            []Tool  `json:"tools"`
	Children         []Agent `json:"children"`
}

// Task is one task of an Agent's task list.
type Task struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Status  string `json:"status"`
}

// Tool is one in-flight tool call of an Agent.
type Tool struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	InputSummary string `json:"input_summary"`
	Lost         bool   `json:"lost"`
}

// Event is one stored event of a session, as ListEvents pages them and
// Watch gives them to Handlers.Any, with the event payload as protobuf
// JSON.
type Event struct {
	Seq        int64     `json:"seq"`
	ReceivedAt time.Time `json:"received_at"`
	Kind       string    `json:"kind"`
	Event      any       `json:"event"`
}

// EventPage is one page of ListEvents.
type EventPage struct {
	Events       []Event `json:"events"`
	NextAfterSeq int64   `json:"next_after_seq"`
	// HasMore is true when more stored events may follow (IMM-2409): the page
	// was cut at the server's size budget or is full. Page again from NextAfterSeq.
	HasMore bool `json:"has_more"`
}

// ActivityFilter narrows ListActivity (IMM-2153). The zero value lists the
// live sessions (running, queued and idle, waiting and lost ones included), the
// first page of 50.
type ActivityFilter struct {
	// Statuses are the session statuses to list (running, queued, idle,
	// failed, interrupted, stopped); empty means running, queued and idle.
	Statuses []string
	// OrganizationID and ProjectID are ids, not slugs.
	OrganizationID string
	ProjectID      string
	// SessionID lists only that session (a session id).
	SessionID string
	// Model is an exact model id.
	Model string
	// UpdatedSince lists only sessions updated at or after it; zero for no
	// limit.
	UpdatedSince time.Time
	// Limit is 1-200 (the server's default 50 when 0); Offset skips that
	// many rows of the newest-first order.
	Limit, Offset int
}

// ActivityRef names a session's organization or project.
type ActivityRef struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

// ActivitySession is one row of the Activity listing: a session of
// any project.
type ActivitySession struct {
	ID           string      `json:"id"`
	Organization ActivityRef `json:"organization"`
	Project      ActivityRef `json:"project"`
	Title        string      `json:"title"`
	// Status is the session's status; State is what the dashboard
	// shows: lost, else stopping (a stop of the run in flight is
	// accepted and not yet finished, IMM-2263), else waiting, else Status.
	Status string `json:"status"`
	State  string `json:"state"`
	// SingleReply marks a single-reply session (IMM-2222). It stops
	// itself seconds after its reply, so the default running,idle filter
	// lists it only while its one turn runs.
	SingleReply bool `json:"single_reply"`
	// Waiting: the root agent holds an unanswered permission prompt or
	// question (a sub-agent's is on its ActivitySubAgent). Attention:
	// one is open anywhere in the tree. Lost: the harness has missed its
	// heartbeats. Only a session in flight on the server answering can be
	// any of them.
	Waiting   bool `json:"waiting"`
	Attention bool `json:"attention"`
	Lost      bool `json:"lost"`
	// Unread (IMM-2505): the caller's read marker is behind a message,
	// completed turn, request or question the agent stored. Absent on the
	// wire when false.
	Unread bool `json:"unread,omitempty"`
	// Detail is the root agent's waiting command or question while
	// waiting, the cause of a failed session, else empty.
	Detail string `json:"detail"`
	// Provider is the session's provider and model (IMM-2204): Name and
	// Model only, since the listing carries no provider id, so ID and
	// Models are empty. It is never nil on a row the API sent. On the wire
	// it is provider_name and model.
	Provider *Provider `json:"-"`
	// ImageID is the catalog image the session runs (IMM-2483), empty for
	// one started before images could be chosen, which runs the stock
	// image. ImageName is that image's catalog name (IMM-2495): the stock
	// image's when ImageID is empty, and empty (absent on the wire) when the
	// image has since been deleted from the catalog.
	ImageID   string `json:"image_id,omitempty"`
	ImageName string `json:"image_name,omitempty"`
	// Branch is the git branch the session's workspace is on, as its
	// harness last reported it (IMM-2952); empty when it has none.
	Branch    string    `json:"branch,omitempty"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// StateSince is when the session entered State.
	StateSince time.Time          `json:"state_since"`
	SubAgents  []ActivitySubAgent `json:"sub_agents"`
}

// activitySessionFields is ActivitySession without its JSON methods.
type activitySessionFields ActivitySession

// wireActivityProvider is an activity row's provider: no provider_id.
type wireActivityProvider struct {
	ProviderName string `json:"provider_name"`
	Model        string `json:"model"`
}

// UnmarshalJSON decodes an activity row, its provider_name and model into
// Provider.
func (a *ActivitySession) UnmarshalJSON(b []byte) error {
	if isNull(b) {
		return nil
	}
	var w struct {
		activitySessionFields
		wireActivityProvider
	}
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	*a = ActivitySession(w.activitySessionFields)
	a.Provider = &Provider{Name: w.ProviderName, Model: w.Model}
	return nil
}

// MarshalJSON encodes an activity row as the API does, Provider as its
// provider_name and model (its ID is not sent: the listing has none).
func (a ActivitySession) MarshalJSON() ([]byte, error) {
	var w wireActivityProvider
	if a.Provider != nil {
		w = wireActivityProvider{ProviderName: a.Provider.Name, Model: a.Provider.Model}
	}
	return json.Marshal(struct {
		activitySessionFields
		wireActivityProvider
	}{activitySessionFields(a), w})
}

// ActivitySubAgent is one sub-agent of an ActivitySession, from the live
// view.
type ActivitySubAgent struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id"`
	Name     string `json:"name"`
	Model    string `json:"model"`
	// State is running, queued, waiting, stopping, idle, lost, done or failed.
	// A live sub-agent shows stopping while its session stops. Waiting and
	// Detail are its own open request, as on ActivitySession.
	State      string    `json:"state"`
	Waiting    bool      `json:"waiting"`
	Detail     string    `json:"detail"`
	StateSince time.Time `json:"state_since"`
}

// isNull reports whether b is JSON null, which an UnmarshalJSON method
// treats as a no-op, leaving the value as it was, as encoding/json does
// for a struct or a string.
func isNull(b []byte) bool { return string(b) == "null" }
