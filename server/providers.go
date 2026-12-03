package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// ProviderKind is what a provider is: which API it speaks and how it is
// authenticated.
type ProviderKind string

// The provider kinds. The migration's CHECK constraint lists the same five.
const (
	KindAnthropicAPIKey  ProviderKind = "anthropic_api_key"
	KindOpenAICompatible ProviderKind = "openai_compatible"
	KindLiteLLM          ProviderKind = "litellm"
	KindOllama           ProviderKind = "ollama"
	KindDeepSeek         ProviderKind = "deepseek"
)

// kindEnum is the enum tag value for ProviderKind fields.
const kindEnum = "anthropic_api_key,openai_compatible,litellm,ollama,deepseek"

// defaultBaseURLs are the base URLs used when a provider is created
// without one. Only hosted services have one: a self-hosted endpoint
// (openai_compatible, litellm, ollama) has no address that is right from
// inside the cluster, so it must be given.
var defaultBaseURLs = map[ProviderKind]string{
	KindAnthropicAPIKey: "https://api.anthropic.com",
	KindDeepSeek:        "https://api.deepseek.com",
}

// MaxCredentialBytes bounds a pasted credential. It is checked in the
// handler, not the schema, because a schema violation's error echoes the
// offending value back, and the value here is a secret.
const MaxCredentialBytes = 16 << 10

// Provider is a model provider as the API shows it. The credential is
// write-only: a response says whether one is set, never what it is.
type Provider struct {
	ID                string       `json:"id" format:"uuid" doc:"Provider id."`
	Name              string       `json:"name" doc:"Unique display name."`
	Kind              ProviderKind `json:"kind" enum:"anthropic_api_key,openai_compatible,litellm,ollama,deepseek" doc:"Which API the provider speaks and how it authenticates."`
	BaseURL           string       `json:"base_url" doc:"The provider's API base URL, http or https."`
	CredentialSet     bool         `json:"credential_set" doc:"Whether a credential is stored. The credential itself is never returned."`
	ConcurrencyLimit  *int32       `json:"concurrency_limit" doc:"The max number of requests in flight to this provider at once; null means unlimited. Enforced on conversation turns: across every conversation on the server, at most this many turns run on the provider at once, and the rest queue in order."`
	AllowedModels     []string     `json:"allowed_models" nullable:"false" doc:"The model ids this provider may serve. When the list is not empty only these can be used anywhere in Huddle; empty means every model the provider offers can be used."`
	RunCapSeconds     *int32       `json:"run_cap_seconds" doc:"The longest one conversation turn may run on this provider, in seconds, as a cost and runaway-agent safety net (IMM-2201); null, the default, means no cap. It times a message's turn from its start, and a message sent with no turn open (waiting to swap reply formats) from when that wait began. Work still running at the cap is stopped: its harness is stopped and the conversation fails with end_reason run_cap and the error \"the provider's run cap of <cap> was reached\". Read when a conversation launches its harness, so a change applies from the next launch. Lab runs are not capped by it."`
	InlineAttachments bool         `json:"inline_attachments" doc:"The override for a model whose image and PDF support is unknown (IMM-2718: it is detected per model, see GET ./providers/{id}/models, and a detected yes or no wins over this). Whether the provider's models take image and PDF content blocks (IMM-2220). When false, a message's image and PDF attachments are delivered as files in the working directory, like any other type. One flag for every model the provider serves."`
	CreatedAt         time.Time    `json:"created_at"`
	UpdatedAt         time.Time    `json:"updated_at"`
}

// ListProvidersOutput is the response of GET /api/v1/orgs/{orgID}/providers.
type ListProvidersOutput struct {
	Body struct {
		Providers []Provider `json:"providers" nullable:"false" doc:"Every provider, sorted by name."`
	}
}

// CreateProviderInput is the request of POST /api/v1/orgs/{orgID}/providers.
type CreateProviderInput struct {
	Body CreateProviderBody
}

// CreateProviderBody is the body of a provider create, flat or under an
// organization.
type CreateProviderBody struct {
	Name    string       `json:"name" minLength:"1" maxLength:"100" doc:"Unique display name. It may not have the shape of a provider id (a uuid), since a conversation can name its provider by name or id."`
	Kind    ProviderKind `json:"kind" enum:"anthropic_api_key,openai_compatible,litellm,ollama,deepseek"`
	BaseURL string       `json:"base_url,omitempty" required:"false" doc:"http or https. Defaults to the provider's public API for anthropic_api_key and deepseek; required for the others."`
	// Credential has no length or format constraint in the schema on
	// purpose: see MaxCredentialBytes.
	Credential *string `json:"credential,omitempty" required:"false" nullable:"false" writeOnly:"true" doc:"The API key. Write-only. Omitted or null stores none."`
	// ConcurrencyLimit has no schema minimum on purpose: a schema
	// violation's error echoes the offending value, so check it in the
	// handler. The DB only enforces that a stored value is positive.
	ConcurrencyLimit *int32    `json:"concurrency_limit,omitempty" required:"false" nullable:"false" doc:"The max number of requests in flight to this provider at once. Omitted or null stores no limit."`
	AllowedModels    *[]string `json:"allowed_models,omitempty" required:"false" nullable:"false" doc:"The model ids this provider may serve; a non-empty list allows only these. Omitted or an empty list allows every model. Each id is trimmed; blanks are refused, duplicates dropped; at most 500 ids of 200 characters each."`
	// RunCapSeconds has no schema bounds, as ConcurrencyLimit has none.
	RunCapSeconds     *int32 `json:"run_cap_seconds,omitempty" required:"false" nullable:"false" doc:"The longest one conversation turn may run on this provider, in seconds, at least 60. Omitted or null stores no cap, the default."`
	InlineAttachments *bool  `json:"inline_attachments,omitempty" required:"false" nullable:"false" doc:"The override for a model whose image and PDF support is unknown (IMM-2718: it is detected per model, see GET ./providers/{id}/models, and a detected yes or no wins over this). Whether the provider's models take image and PDF content blocks, so a message's image and PDF attachments go to the model inline rather than as files (IMM-2220). Omitted or null: true for anthropic_api_key, false for every other kind."`
}

// ProviderOutput is the response of POST and PATCH: the provider as stored.
type ProviderOutput struct {
	// Status is the success status Register applies (Operation.DefaultStatus).
	Status int
	Body   Provider
}

// PatchProviderInput is the request of PATCH /api/v1/orgs/{orgID}/providers/{providerID}. A field left
// out is kept. Name and base_url may not be null. The kind cannot change:
// it decides what the stored credential means. The credential may be:
// left out, it is kept; null, it is cleared; a string, it is replaced.
// The concurrency limit may be left out, it is kept; null, it is cleared
// (unlimited); a positive integer, it is replaced. The run cap likewise:
// left out, kept; null, cleared (no cap); 60 or more seconds, replaced.
type PatchProviderInput struct {
	ID   string `path:"id" format:"uuid" doc:"Provider id."`
	Body PatchProviderBody
}

// PatchProviderBody is the body of a provider patch, flat or under an
// organization.
type PatchProviderBody struct {
	Name       Omittable[string]         `json:"name,omitempty" required:"false" minLength:"1" maxLength:"100" doc:"Omit to keep. Not null. Not shaped like a provider id (a uuid)."`
	BaseURL    Omittable[string]         `json:"base_url,omitempty" required:"false" doc:"Omit to keep. Not null."`
	Credential OmittableNullable[string] `json:"credential,omitempty" required:"false" writeOnly:"true" doc:"Write-only. Omit to keep the stored credential, null to clear it, a string to replace it."`
	// ConcurrencyLimit has no schema minimum on purpose: see
	// ConcurrencyLimit on CreateProviderInput.
	ConcurrencyLimit OmittableNullable[int32]    `json:"concurrency_limit,omitempty" required:"false" doc:"Omit to keep the stored limit, null to clear it (unlimited), a positive integer to replace it."`
	AllowedModels    OmittableNullable[[]string] `json:"allowed_models,omitempty" required:"false" doc:"Omit to keep the stored list, null or an empty list to clear it (every model allowed), a list of model ids to replace it with. Validated as on create."`
	// RunCapSeconds has no schema bounds: see ConcurrencyLimit.
	RunCapSeconds     OmittableNullable[int32] `json:"run_cap_seconds,omitempty" required:"false" doc:"Omit to keep the stored run cap, null to clear it (no cap), 60 or more seconds to replace it. Applies from a conversation's next launch."`
	InlineAttachments Omittable[bool]          `json:"inline_attachments,omitempty" required:"false" doc:"Omit to keep. Not null. The override for a model whose image and PDF support is unknown (IMM-2718); a detected yes or no wins. Whether the provider's models take image and PDF content blocks (IMM-2220)."`
}

// DeleteProviderInput is the request of DELETE /api/v1/orgs/{orgID}/providers/{providerID}.
type DeleteProviderInput struct {
	ID string `path:"id" format:"uuid" doc:"Provider id."`
}

// ListProviderModelsInput is the request of GET /api/v1/orgs/{orgID}/providers/{providerID}/models.
type ListProviderModelsInput struct {
	ID string `path:"id" format:"uuid" doc:"Provider id."`
}

// OrganizationProvidersRef is the {orgID} of an organization's provider
// list or create.
type OrganizationProvidersRef struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// OrganizationProviderRef is the {orgID} and {providerID} of an
// organization's provider delete or model listing.
type OrganizationProviderRef struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	ProviderID string `path:"providerID" format:"uuid" doc:"Provider id. A provider of another organization is 404."`
}

// OrganizationProviderModelsRef is OrganizationProviderRef with the switch
// for detecting what the models take.
type OrganizationProviderModelsRef struct {
	OrganizationProviderRef
	Detect bool `query:"detect" doc:"true asks the provider what each model takes as input (images, PDFs; IMM-2718) and stores the answers it can give, then returns them; it never loads a llama-swap model that is not running. Left out, the capabilities are what is already stored and nothing but the model list is asked of the upstream."`
}

// OrgCreateProviderInput is the request of POST /api/v1/orgs/{orgID}/providers.
type OrgCreateProviderInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  CreateProviderBody
}

// OrgPatchProviderInput is the request of
// PATCH /api/v1/orgs/{orgID}/providers/{providerID}. Fields are as for
// PatchProviderInput.
type OrgPatchProviderInput struct {
	OrgID      string `path:"orgID" doc:"The organization's id or its slug."`
	ProviderID string `path:"providerID" format:"uuid" doc:"Provider id. A provider of another organization is 404."`
	Body       PatchProviderBody
}

// ListProviderModelsOutput is the response of GET /api/v1/orgs/{orgID}/providers/{providerID}/models:
// the model ids the provider's upstream says it offers.
type ListProviderModelsOutput struct {
	Body struct {
		Models       []string          `json:"models" nullable:"false" doc:"The model ids the upstream lists."`
		Capabilities []ModelCapability `json:"capabilities" nullable:"false" doc:"What each of models takes as input (IMM-2718), in the same order, read from the provider when this is asked (Anthropic and DeepSeek are fixed by their kind). A model whose answer cannot be had without loading it, as on llama-swap while it is not running, reads unknown; nothing here ever loads a model."`
	}
}

// OmittableNullable is a request body field that tells "left out" apart
// from "null" apart from a value, which a pointer cannot: encoding/json
// sets a pointer to nil for both. Huma decodes request bodies with
// encoding/json, which calls UnmarshalJSON only for a key that is present,
// and calls it with the literal null for a null. So Sent is false only when
// the key was absent. Its schema is the value's, made nullable, so Huma's
// validation lets null through and the OpenAPI document says so.
type OmittableNullable[T any] struct {
	Sent  bool
	Null  bool
	Value T
}

// UnmarshalJSON implements json.Unmarshaler.
func (o *OmittableNullable[T]) UnmarshalJSON(b []byte) error {
	o.Sent = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

// Schema implements huma.SchemaProvider.
func (o OmittableNullable[T]) Schema(r huma.Registry) *huma.Schema {
	var zero T
	s := *r.Schema(reflect.TypeOf(zero), true, "")
	s.Nullable = true
	return &s
}

// Omittable is OmittableNullable for a field that may be left out but not
// null. Huma's validation lets a null through for any optional property,
// so the handler refuses Null itself; the schema does not offer null.
type Omittable[T any] struct{ OmittableNullable[T] }

// Schema implements huma.SchemaProvider.
func (o Omittable[T]) Schema(r huma.Registry) *huma.Schema {
	var zero T
	s := *r.Schema(reflect.TypeOf(zero), true, "")
	return &s
}

// ProviderAPI serves the provider CRUD API over Postgres. Credentials are
// sealed with box, bound to the provider id.
type ProviderAPI struct {
	pool *pgxpool.Pool
	box  *secretbox.Box
	log  *zap.Logger
	// client is the organization tier's client: its private list is
	// HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS, empty by default (IMM-2732).
	// installClient is the install tier's, with HUDDLE_PROVIDER_PRIVATE_CIDRS.
	// Pick one with clientFor, never by hand.
	client        *http.Client
	installClient *http.Client
	// slots enforce each provider's concurrency limit on turns, shared with
	// the planner and session APIs (IMM-2017).
	slots *providerSlots
	// loadProvider reads a provider row for ListedModels; a field so a test
	// can supply one without Postgres.
	loadProvider func(ctx context.Context, id pgtype.UUID) (sqlc.Provider, error)
	// now is the clock of the listed-models cache; a field for tests.
	now func() time.Time
	// listTimeout bounds one provider's upstream listing in ListedModels:
	// listedModelsTimeout, a field so a test can shorten it.
	listTimeout time.Duration
	// listed caches ListedModels by provider id (IMM-2188).
	listed listedModelsCache
	// caps stores what each model takes (IMM-2718); nil uses the pool.
	caps capStore
	// egress resolves a launch's provider address when per-launch egress is
	// on (IMM-2260); nil when off.
	egress *LaunchEgress
}

// listedModelsTTL is how long ListedModels keeps a provider's upstream
// list, and listedModelsFailureTTL how long it remembers that the listing
// failed, so a down or blackholed upstream is asked at most once in that
// window rather than on every providers list. A Patch or Delete of the
// provider drops either at once.
const (
	listedModelsTTL        = time.Minute
	listedModelsFailureTTL = 15 * time.Second
)

// listedModelsTimeout bounds one provider's upstream listing in
// ListedModels, so a slow upstream delays a project's providers list by at
// most this.
const listedModelsTimeout = 5 * time.Second

// listedModelsCache holds each provider's last upstream listing and the
// fetch under way for it, if any. gen is bumped when a provider is changed,
// so a fetch that began before the change does not store what it read.
type listedModelsCache struct {
	mu       sync.Mutex
	entries  map[[16]byte]listedModels
	gen      map[[16]byte]uint64
	inflight map[[16]byte]*listedFetch
}

// listedModels is one cached listing: models, or failed when it could not
// be had.
type listedModels struct {
	models []string
	failed bool
	at     time.Time
}

// listedFetch is a cold fetch other callers for the same provider wait on
// instead of asking the upstream again. models is set before done closes.
type listedFetch struct {
	done   chan struct{}
	models []string
}

// NewProviderAPI returns the provider handlers. pool and box are used only
// when a handler runs, so the OpenAPI command passes nil for both.
func NewProviderAPI(pool *pgxpool.Pool, box *secretbox.Box, log *zap.Logger) *ProviderAPI {
	if log == nil {
		log = zap.NewNop()
	}
	slots := newProviderSlots()
	// A limit is read once in a while, not on every turn of every waiting
	// session (IMM-2438); an edit through this API applies at once.
	slots.limitTTL = providerLimitTTL
	if pool != nil {
		slots.limitOf = func(ctx context.Context, id pgtype.UUID) (*int32, error) {
			row, err := sqlc.New(pool).GetProviderByIDInternal(ctx, id)
			if err != nil {
				return nil, err
			}
			return row.ConcurrencyLimit, nil
		}
	}
	p := &ProviderAPI{pool: pool, box: box, log: log, slots: slots, now: time.Now, listTimeout: listedModelsTimeout, client: newProviderClient(nil), installClient: newProviderClient(nil)}
	p.loadProvider = func(ctx context.Context, id pgtype.UUID) (sqlc.Provider, error) {
		return sqlc.New(p.pool).GetProviderByIDInternal(ctx, id)
	}
	return p
}

// providerLimitTTL is how long the slots keep a provider's limit read from
// the database; an edit through the provider API refreshes it at once, so
// only a change made by other means waits this long.
const providerLimitTTL = 10 * time.Second

// errProviderAddress is what the provider client's dialer returns for an
// address it will not connect to. It carries no address.
var errProviderAddress = errors.New("the provider's address is not allowed")

// newProviderClient is the client every server-side fetch from a provider's
// base_url goes through (IMM-2259): Models and ListedModels. Any
// Provider Manager can set a base_url, so the address actually being
// connected to is checked, after DNS and on every connection, with the rule
// attachments use (addrAllowed): a public address, or one inside private
// (HUDDLE_PROVIDER_PRIVATE_CIDRS for install providers, HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS for an organization's). A name that resolves to a public address
// when saved and a private one when dialled is refused here, which a check
// at save time could not do. No proxy is used, since one would connect where
// the check cannot see.
func newProviderClient(private []netip.Prefix) *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !addrAllowed(ap.Addr(), private) {
				return errProviderAddress
			}
			return nil
		},
	}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          8,
			IdleConnTimeout:       30 * time.Second,
		},
		// Never follow a redirect: x-api-key (unlike Authorization) survives
		// a cross-host redirect, so following one could hand the credential
		// to another host. The 3xx is returned as is and becomes a 502.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// WithPrivateCIDRs lets the INSTALL tier's provider fetches connect into the
// comma separated networks although they are not public
// (HUDDLE_PROVIDER_PRIVATE_CIDRS): homelab lists llama-swap's /32. Empty keeps
// every private address refused. An organization's provider is not affected;
// see WithOrganizationPrivateCIDRs (IMM-2732).
func (p *ProviderAPI) WithPrivateCIDRs(raw string) (*ProviderAPI, error) {
	private, err := ParseProviderPrivateCIDRs(raw)
	if err != nil {
		return nil, err
	}
	p.installClient = newProviderClient(private)
	return p, nil
}

// WithOrganizationPrivateCIDRs is the same for an ORGANIZATION's providers
// (HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS). Empty, the default, refuses every
// private address, so a cloud operator can list a private address for the
// Admin's install provider without opening it to every organization.
func (p *ProviderAPI) WithOrganizationPrivateCIDRs(raw string) (*ProviderAPI, error) {
	private, err := ParseOrganizationProviderPrivateCIDRs(raw)
	if err != nil {
		return nil, err
	}
	p.client = newProviderClient(private)
	return p, nil
}

// isInstallProvider reports whether a provider row belongs to the install
// organization, the install tier (IMM-2725).
func isInstallProvider(org pgtype.UUID) bool {
	return org.Valid && uuidString(org) == db.InstallOrganizationID
}

// clientFor is the client for a provider of organization org: the install
// tier's for the install organization, the organization tier's for every
// other, including an unset id (fail closed).
func (p *ProviderAPI) clientFor(org pgtype.UUID) *http.Client {
	c := p.client
	if isInstallProvider(org) {
		c = p.installClient
	}
	if c == nil {
		// A ProviderAPI built without NewProviderAPI: refuse every dial
		// rather than panic.
		return refuseAllClient
	}
	return c
}

// refuseAllClient is what clientFor falls back to: its dialer refuses every
// address.
var refuseAllClient = &http.Client{Transport: &http.Transport{
	Proxy: nil,
	DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, errProviderAddress
	},
}}

// ParseProviderPrivateCIDRs parses HUDDLE_PROVIDER_PRIVATE_CIDRS, the
// install tier's list.
func ParseProviderPrivateCIDRs(raw string) ([]netip.Prefix, error) {
	return parsePrivateCIDRs("HUDDLE_PROVIDER_PRIVATE_CIDRS", raw)
}

// ParseOrganizationProviderPrivateCIDRs parses HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS,
// the organization tier's list.
func ParseOrganizationProviderPrivateCIDRs(raw string) ([]netip.Prefix, error) {
	return parsePrivateCIDRs("HUDDLE_ORG_PROVIDER_PRIVATE_CIDRS", raw)
}

func parsePrivateCIDRs(name, raw string) ([]netip.Prefix, error) {
	var private []netip.Prefix
	for _, c := range strings.Split(raw, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		pfx, err := netip.ParsePrefix(c)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a CIDR", name, c)
		}
		private = append(private, pfx.Masked())
	}
	return private, nil
}

// NewLaunchEgress is the per-launch egress check with the real resolver.
func NewLaunchEgress(private, orgPrivate []netip.Prefix, log *zap.Logger) *LaunchEgress {
	return &LaunchEgress{Resolver: netResolver(), Private: private, OrgPrivate: orgPrivate, Log: log}
}

// providerSlotsOf is p's slots, or new ones when p is nil (a test, or the
// OpenAPI command).
func providerSlotsOf(p *ProviderAPI) *providerSlots {
	if p == nil || p.slots == nil {
		return newProviderSlots()
	}
	return p.slots
}

// OrgList is GET /api/v1/orgs/{orgID}/providers.
func (p *ProviderAPI) OrgList(ctx context.Context, in *OrganizationProvidersRef) (*ListProvidersOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return p.list(ctx, org)
}

func (p *ProviderAPI) list(ctx context.Context, org pgtype.UUID) (*ListProvidersOutput, error) {
	rows, err := sqlc.New(p.pool).ListProviders(ctx, org)
	if err != nil {
		return nil, p.internal(ctx, "list providers", err)
	}
	out := &ListProvidersOutput{}
	out.Body.Providers = make([]Provider, 0, len(rows))
	for _, r := range rows {
		out.Body.Providers = append(out.Body.Providers, providerFromRow(r))
	}
	return out, nil
}

// OrgCreate is POST /api/v1/orgs/{orgID}/providers.
func (p *ProviderAPI) OrgCreate(ctx context.Context, in *OrgCreateProviderInput) (*ProviderOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return p.create(ctx, org, in.Body)
}

func (p *ProviderAPI) create(ctx context.Context, org pgtype.UUID, b CreateProviderBody) (*ProviderOutput, error) {
	if err := checkName(b.Name); err != nil {
		return nil, err
	}
	if err := checkProviderName(b.Name); err != nil {
		return nil, err
	}
	baseURL := b.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURLs[b.Kind]
		if baseURL == "" {
			return nil, huma.Error422UnprocessableEntity("base_url is required for kind " + string(b.Kind))
		}
	}
	if err := checkBaseURL(baseURL); err != nil {
		return nil, err
	}
	id, err := newUUID()
	if err != nil {
		return nil, p.internal(ctx, "mint provider id", err)
	}
	var sealed []byte
	if b.Credential != nil {
		if sealed, err = p.sealCredential(ctx, *b.Credential, id); err != nil {
			return nil, err
		}
	}
	var limit *int32
	if b.ConcurrencyLimit != nil {
		if err := checkConcurrencyLimit(*b.ConcurrencyLimit); err != nil {
			return nil, err
		}
		limit = b.ConcurrencyLimit
	}
	var allowed []string
	if b.AllowedModels != nil {
		if allowed, err = checkAllowedModels(*b.AllowedModels); err != nil {
			return nil, err
		}
	}
	if b.RunCapSeconds != nil {
		if err := checkRunCap(*b.RunCapSeconds); err != nil {
			return nil, err
		}
	}
	// Every Claude model takes image and PDF blocks; for the other kinds it depends on the
	// model, so the admin says (IMM-2220).
	inline := b.Kind == KindAnthropicAPIKey
	if b.InlineAttachments != nil {
		inline = *b.InlineAttachments
	}
	row, err := sqlc.New(p.pool).CreateProvider(ctx, sqlc.CreateProviderParams{
		OrganizationID:       org,
		ID:                   id,
		Name:                 b.Name,
		Kind:                 string(b.Kind),
		BaseUrl:              baseURL,
		CredentialCiphertext: sealed,
		ConcurrencyLimit:     limit,
		AllowedModels:        encodeAllowedModels(allowed),
		RunCapSeconds:        b.RunCapSeconds,
		InlineAttachments:    inline,
	})
	if err != nil {
		return nil, p.writeError(ctx, "create provider", err)
	}
	return &ProviderOutput{Body: providerFromRow(row)}, nil
}

// OrgPatch is PATCH /api/v1/orgs/{orgID}/providers/{providerID}. A provider
// of another organization is 404.
func (p *ProviderAPI) OrgPatch(ctx context.Context, in *OrgPatchProviderInput) (*ProviderOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return p.patch(ctx, org, in.ProviderID, in.Body)
}

func (p *ProviderAPI) patch(ctx context.Context, org pgtype.UUID, rawID string, b PatchProviderBody) (*ProviderOutput, error) {
	id, err := parseUUID(rawID)
	if err != nil {
		return nil, err
	}
	if b.Name.Null || b.BaseURL.Null || b.InlineAttachments.Null {
		return nil, huma.Error422UnprocessableEntity("name, base_url and inline_attachments may be left out but not null")
	}
	if b.Name.Sent {
		if err := checkName(b.Name.Value); err != nil {
			return nil, err
		}
		if err := checkProviderName(b.Name.Value); err != nil {
			return nil, err
		}
	}
	if b.BaseURL.Sent {
		if err := checkBaseURL(b.BaseURL.Value); err != nil {
			return nil, err
		}
	}
	var allowed []string
	if b.AllowedModels.Sent && !b.AllowedModels.Null {
		if allowed, err = checkAllowedModels(b.AllowedModels.Value); err != nil {
			return nil, err
		}
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, p.internal(ctx, "begin provider patch", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	row, err := q.GetProviderForUpdate(ctx, sqlc.GetProviderForUpdateParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("no such provider")
	}
	if err != nil {
		return nil, p.internal(ctx, "read provider", err)
	}
	params := sqlc.UpdateProviderParams{
		ID:                   id,
		OrganizationID:       row.OrganizationID,
		Name:                 row.Name,
		BaseUrl:              row.BaseUrl,
		CredentialCiphertext: row.CredentialCiphertext,
		ConcurrencyLimit:     row.ConcurrencyLimit,
		AllowedModels:        row.AllowedModels,
		RunCapSeconds:        row.RunCapSeconds,
		InlineAttachments:    row.InlineAttachments,
	}
	if b.InlineAttachments.Sent {
		params.InlineAttachments = b.InlineAttachments.Value
	}
	if b.Name.Sent {
		params.Name = b.Name.Value
	}
	if b.BaseURL.Sent {
		params.BaseUrl = b.BaseURL.Value
		if b.BaseURL.Value != row.BaseUrl {
			// A new address must not receive the old address's key: whoever
			// may edit a provider need not be who pasted the credential, and
			// Models sends the stored one to base_url. A credential sent in
			// the same request replaces it below.
			params.CredentialCiphertext = nil
		}
	}
	switch {
	case !b.Credential.Sent:
		// Omitted: keep the stored ciphertext, unless base_url changed above.
	case b.Credential.Null:
		params.CredentialCiphertext = nil
	default:
		sealed, err := p.sealCredential(ctx, b.Credential.Value, id)
		if err != nil {
			return nil, err
		}
		params.CredentialCiphertext = sealed
	}
	switch {
	case !b.ConcurrencyLimit.Sent:
		// Omitted: keep the stored limit.
	case b.ConcurrencyLimit.Null:
		params.ConcurrencyLimit = nil
	default:
		if err := checkConcurrencyLimit(b.ConcurrencyLimit.Value); err != nil {
			return nil, err
		}
		limit := b.ConcurrencyLimit.Value
		params.ConcurrencyLimit = &limit
	}
	switch {
	case !b.RunCapSeconds.Sent:
		// Omitted: keep the stored cap.
	case b.RunCapSeconds.Null:
		params.RunCapSeconds = nil
	default:
		if err := checkRunCap(b.RunCapSeconds.Value); err != nil {
			return nil, err
		}
		capSeconds := b.RunCapSeconds.Value
		params.RunCapSeconds = &capSeconds
	}
	switch {
	case !b.AllowedModels.Sent:
		// Omitted: keep the stored list.
	case b.AllowedModels.Null:
		params.AllowedModels = nil
	default:
		params.AllowedModels = encodeAllowedModels(allowed)
	}
	updated, err := q.UpdateProvider(ctx, params)
	if err != nil {
		return nil, p.writeError(ctx, "update provider", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, p.writeError(ctx, "commit provider patch", err)
	}
	if b.ConcurrencyLimit.Sent && p.slots != nil {
		// Applied at once, so a raised limit lets waiting turns go now.
		p.slots.setLimit(updated.ID, updated.ConcurrencyLimit)
	}
	// Its base URL or credential may have changed, so its upstream list may
	// have too.
	p.forgetListedModels(updated.ID)
	if b.BaseURL.Sent || b.Credential.Sent {
		// What the models take is asked again (IMM-2718), on the next
		// models read or use.
		p.ForgetModelCapabilities(ctx, updated.ID)
	}
	return &ProviderOutput{Body: providerFromRow(updated)}, nil
}

// OrgDelete is DELETE /api/v1/orgs/{orgID}/providers/{providerID}. A
// provider of another organization is 404.
func (p *ProviderAPI) OrgDelete(ctx context.Context, in *OrganizationProviderRef) (*struct{}, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return p.delete(ctx, org, in.ProviderID)
}

func (p *ProviderAPI) delete(ctx context.Context, org pgtype.UUID, rawID string) (*struct{}, error) {
	id, err := parseUUID(rawID)
	if err != nil {
		return nil, err
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, p.internal(ctx, "begin provider delete", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := sqlc.New(tx)
	// Lock the provider first: a project write reads it FOR SHARE, so no
	// project can list it between the read below and the delete.
	if _, err := q.GetProviderForUpdate(ctx, sqlc.GetProviderForUpdateParams{ID: id, OrganizationID: org}); errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("no such provider")
	} else if err != nil {
		return nil, p.internal(ctx, "read provider", err)
	}
	projects, err := q.ListProjectsOfProvider(ctx, id)
	if err != nil {
		return nil, p.internal(ctx, "read projects of provider", err)
	}
	n, err := q.DeleteProvider(ctx, sqlc.DeleteProviderParams{ID: id, OrganizationID: org})
	if err != nil {
		return nil, p.internal(ctx, "delete provider", err)
	}
	if n == 0 {
		return nil, huma.Error404NotFound("no such provider")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, p.internal(ctx, "commit provider delete", err)
	}
	ids := make([]string, 0, len(projects))
	for _, pid := range projects {
		ids = append(ids, uuidString(pid))
	}
	// Ids only: nothing about the provider's credential or base URL.
	p.log.Info("provider deleted",
		zap.String("scope", logging.ScopeAPI),
		zap.String("request_id", RequestIDFromContext(ctx)),
		zap.String("provider_id", uuidString(id)),
		zap.Strings("project_ids", ids))
	p.forgetListedModels(id)
	return nil, nil
}

// OrgModels is GET /api/v1/orgs/{orgID}/providers/{providerID}/models. A
// provider of another organization is 404.
func (p *ProviderAPI) OrgModels(ctx context.Context, in *OrganizationProviderModelsRef) (*ListProviderModelsOutput, error) {
	org, err := routeOrganization(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return p.models(ctx, org, in.ProviderID, in.Detect)
}

func (p *ProviderAPI) models(ctx context.Context, org pgtype.UUID, rawID string, detect bool) (*ListProviderModelsOutput, error) {
	id, err := parseUUID(rawID)
	if err != nil {
		return nil, err
	}
	row, err := sqlc.New(p.pool).GetProvider(ctx, sqlc.GetProviderParams{ID: id, OrganizationID: org})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, huma.Error404NotFound("no such provider")
	}
	if err != nil {
		return nil, p.internal(ctx, "read provider", err)
	}
	models, err := p.upstreamModels(ctx, row)
	if err != nil {
		return nil, err
	}
	out := &ListProviderModelsOutput{}
	out.Body.Models = models
	if !detect {
		out.Body.Capabilities = p.CapabilitiesOf(ctx, row, models)
		return out, nil
	}
	secret, err := p.rowCredential(ctx, row)
	if err != nil {
		return nil, err
	}
	out.Body.Capabilities = p.RefreshModelCapabilities(ctx, row, secret, models)
	return out, nil
}

// upstreamModels asks row's upstream for the model ids it offers, as Models
// describes: the provider's own base URL and credential, nothing from the
// caller. A failure is a 500 (the credential does not open) or a 502 whose
// message is fixed text.
func (p *ProviderAPI) upstreamModels(ctx context.Context, row sqlc.Provider) ([]string, error) {
	var credential []byte
	if row.CredentialCiphertext != nil {
		var err error
		credential, err = p.box.Open(row.CredentialCiphertext, row.ID.Bytes[:])
		if err != nil {
			return nil, p.internal(ctx, "open credential", err)
		}
	}
	endpoint := modelsURL(row.BaseUrl)
	if ProviderKind(row.Kind) == KindAnthropicAPIKey {
		models, err := p.anthropicModels(ctx, row.OrganizationID, endpoint, credential)
		if err != nil {
			return nil, err
		}
		return dedupeModels(models), nil
	}
	body, err := p.getModels(ctx, row.OrganizationID, endpoint, func(h http.Header) {
		if len(credential) > 0 {
			h.Set("Authorization", "Bearer "+string(credential))
		}
	})
	if err != nil {
		return nil, err
	}
	models := parseModelList(body)
	if models == nil {
		return nil, huma.Error502BadGateway("the provider's upstream did not list models")
	}
	return dedupeModels(models), nil
}

// rowCredential is row's decrypted credential, nil when it has none.
func (p *ProviderAPI) rowCredential(ctx context.Context, row sqlc.Provider) ([]byte, error) {
	if row.CredentialCiphertext == nil {
		return nil, nil
	}
	credential, err := p.box.Open(row.CredentialCiphertext, row.ID.Bytes[:])
	if err != nil {
		return nil, p.internal(ctx, "open credential", err)
	}
	return credential, nil
}

// dedupeModels drops repeated ids, keeping each at its first place, so a
// client can key a list by model id.
func dedupeModels(models []string) []string {
	seen := make(map[string]bool, len(models))
	out := models[:0]
	for _, m := range models {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// ListedModels is provider id's upstream model list for a project's
// providers list (IMM-2188), or nil when it cannot be had: no such provider,
// an upstream that cannot be reached within listTimeout, or one that does
// not list models. It reads the stored row, so the upstream call uses only
// the server-held base URL and credential. A list is cached for
// listedModelsTTL and a failure for listedModelsFailureTTL, either until the
// provider is patched or deleted. Callers that miss the cache while a fetch
// for the same provider is under way wait for it rather than asking again.
// What it logs is the provider id and fixed text: never the credential, the
// URL or the upstream's body.
func (p *ProviderAPI) ListedModels(ctx context.Context, id pgtype.UUID) []string {
	if p == nil || p.loadProvider == nil {
		return nil
	}
	c := &p.listed
	c.mu.Lock()
	if e, ok := c.entries[id.Bytes]; ok {
		ttl := listedModelsTTL
		if e.failed {
			ttl = listedModelsFailureTTL
		}
		if p.now().Sub(e.at) < ttl {
			c.mu.Unlock()
			return slices.Clone(e.models)
		}
	}
	if f, ok := c.inflight[id.Bytes]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return slices.Clone(f.models)
		case <-ctx.Done():
			return nil
		}
	}
	f := &listedFetch{done: make(chan struct{})}
	if c.inflight == nil {
		c.inflight = map[[16]byte]*listedFetch{}
	}
	c.inflight[id.Bytes] = f
	gen := c.gen[id.Bytes]
	c.mu.Unlock()

	// The fetch is shared, so one caller going away does not fail it for
	// the others; listTimeout alone bounds it.
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.listTimeout)
	defer cancel()
	// Deferred, so a fetch that panics still ends: it is recorded as a
	// failure, the callers waiting on it get nil, and the panic goes on up.
	var models []string
	defer func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.gen[id.Bytes] == gen {
			if c.entries == nil {
				c.entries = map[[16]byte]listedModels{}
			}
			c.entries[id.Bytes] = listedModels{models: models, failed: models == nil, at: p.now()}
		}
		if c.inflight[id.Bytes] == f {
			delete(c.inflight, id.Bytes)
		}
		f.models = models
		close(f.done)
	}()
	models = p.fetchListedModels(fetchCtx, id)
	return slices.Clone(models)
}

// fetchListedModels reads provider id and asks its upstream, logging a
// failure and returning nil for it.
func (p *ProviderAPI) fetchListedModels(ctx context.Context, id pgtype.UUID) []string {
	row, err := p.loadProvider(ctx, id)
	if err != nil {
		// pgx errors do not quote parameters, so this carries no secret.
		p.log.Info("cannot read a provider to list its models",
			zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("provider_id", uuidString(id)), zap.Error(err))
		return nil
	}
	models, err := p.upstreamModels(ctx, row)
	if err != nil {
		// upstreamModels' errors are fixed text.
		p.log.Info("cannot list a provider's models",
			zap.String("request_id", RequestIDFromContext(ctx)),
			zap.String("provider_id", uuidString(id)), zap.Error(err))
		return nil
	}
	return models
}

// forgetListedModels drops provider id's cached listing, success or
// failure, and stops a fetch already under way from storing its result or
// being joined by a later caller.
func (p *ProviderAPI) forgetListedModels(id pgtype.UUID) {
	c := &p.listed
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, id.Bytes)
	delete(c.inflight, id.Bytes)
	if c.gen == nil {
		c.gen = map[[16]byte]uint64{}
	}
	c.gen[id.Bytes]++
}

// anthropicMaxPages caps how many pages of Anthropic's model list one request
// follows, so an upstream that always says has_more cannot loop forever.
const anthropicMaxPages = 10

// anthropicModels lists every model of an Anthropic API key, following
// has_more / last_id with after_id for at most anthropicMaxPages pages.
func (p *ProviderAPI) anthropicModels(ctx context.Context, org pgtype.UUID, endpoint string, credential []byte) ([]string, error) {
	setAuth := func(h http.Header) {
		if len(credential) > 0 {
			h.Set("x-api-key", string(credential))
		}
		h.Set("anthropic-version", "2023-06-01")
	}
	models := []string{}
	after := ""
	for page := 0; page < anthropicMaxPages; page++ {
		u, err := url.Parse(endpoint)
		if err != nil {
			return nil, huma.Error502BadGateway("the provider's URL is not valid")
		}
		q := u.Query()
		q.Set("limit", "1000")
		if after != "" {
			q.Set("after_id", after)
		}
		u.RawQuery = q.Encode()
		body, err := p.getModels(ctx, org, u.String(), setAuth)
		if err != nil {
			return nil, err
		}
		ids := parseModelList(body)
		if ids == nil {
			return nil, huma.Error502BadGateway("the provider's upstream did not list models")
		}
		models = append(models, ids...)
		var cursor struct {
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := json.Unmarshal(body, &cursor); err != nil || !cursor.HasMore || cursor.LastID == "" {
			break
		}
		after = cursor.LastID
	}
	return models, nil
}

// getModels GETs endpoint, through the client of provider organization org's
// tier, with the headers setAuth adds and returns the body
// of a 200. Every failure is a 502 whose message is fixed text: it never
// quotes the URL, the credential or what the upstream sent.
func (p *ProviderAPI) getModels(ctx context.Context, org pgtype.UUID, endpoint string, setAuth func(http.Header)) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, huma.Error502BadGateway("the provider's URL is not valid")
	}
	setAuth(req.Header)
	resp, err := p.clientFor(org).Do(req)
	if err != nil {
		if errors.Is(err, errProviderAddress) {
			return nil, huma.Error502BadGateway("the provider's address is not allowed: it is a private or reserved network")
		}
		return nil, huma.Error502BadGateway("cannot reach the provider's upstream")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, huma.Error502BadGateway("the provider's upstream did not answer")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, huma.Error502BadGateway("cannot read the provider's upstream")
	}
	return body, nil
}

// modelsURL is the models endpoint under base. A base that already ends in
// /v1 (with or without a trailing slash) is not given a second one.
func modelsURL(base string) string {
	b := strings.TrimRight(base, "/")
	if strings.HasSuffix(b, "/v1") {
		return b + "/models"
	}
	return b + "/v1/models"
}

// Credential returns the decrypted credential of provider id, for the code
// that calls the provider. It is not served by any route. A provider with
// no credential returns nil. A ciphertext that does not open under this
// key for this id (a wrong key, a tampered value, or one copied from
// another row) is secretbox.ErrOpen, never garbage.
func (p *ProviderAPI) Credential(ctx context.Context, id string) ([]byte, error) {
	uid, err := parseUUID(id)
	if err != nil {
		return nil, err
	}
	row, err := sqlc.New(p.pool).GetProviderByIDInternal(ctx, uid)
	if err != nil {
		return nil, err
	}
	if row.CredentialCiphertext == nil {
		return nil, nil
	}
	return p.box.Open(row.CredentialCiphertext, uid.Bytes[:])
}

// sealCredential checks a pasted credential and seals it to provider id.
// None of its errors quote the credential.
func (p *ProviderAPI) sealCredential(ctx context.Context, credential string, id pgtype.UUID) ([]byte, error) {
	if strings.TrimSpace(credential) == "" {
		return nil, huma.Error422UnprocessableEntity("credential must not be empty; send null to clear it")
	}
	if len(credential) > MaxCredentialBytes {
		return nil, huma.Error422UnprocessableEntity("credential is too long")
	}
	sealed, err := p.box.Seal([]byte(credential), id.Bytes[:])
	if err != nil {
		return nil, p.internal(ctx, "seal credential", err)
	}
	return sealed, nil
}

// internal logs err (which never carries a credential: pgx errors do not
// quote parameters, and secretbox errors quote nothing) and returns a
// generic 500.
func (p *ProviderAPI) internal(ctx context.Context, what string, err error) error {
	p.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the provider store failed; try again")
}

// writeError maps a unique-name violation to 409 and anything else to
// internal.
func (p *ProviderAPI) writeError(ctx context.Context, what string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return huma.Error409Conflict("a provider with that name already exists")
	}
	// The flat routes write into the default organization, which a new
	// install no longer has (migration 000031): the foreign key refuses the
	// row, and the caller is told why instead of getting a 500.
	if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "providers_organization_id_fkey" {
		return huma.Error404NotFound("this instance has no default organization, which the flat provider routes serve; use the organization's own routes")
	}
	return p.internal(ctx, what, err)
}

func providerFromRow(r sqlc.Provider) Provider {
	return Provider{
		ID:                uuidString(r.ID),
		Name:              r.Name,
		Kind:              ProviderKind(r.Kind),
		BaseURL:           r.BaseUrl,
		CredentialSet:     r.CredentialCiphertext != nil,
		ConcurrencyLimit:  r.ConcurrencyLimit,
		AllowedModels:     decodeAllowedModels(r.AllowedModels),
		RunCapSeconds:     r.RunCapSeconds,
		InlineAttachments: r.InlineAttachments,
		CreatedAt:         r.CreatedAt.Time,
		UpdatedAt:         r.UpdatedAt.Time,
	}
}

func checkName(name string) error {
	if strings.TrimSpace(name) == "" {
		return huma.Error422UnprocessableEntity("name must not be blank")
	}
	return nil
}

// checkProviderName refuses a provider name that would parse as a provider
// id. Session create takes a provider's name or its id, and a value
// that parses as a uuid is always taken as an id (providerRef), so a
// provider with such a name could never be named by it.
func checkProviderName(name string) error {
	if _, err := parseUUID(name); err == nil {
		return huma.Error422UnprocessableEntity("name may not have the shape of a provider id")
	}
	return nil
}

// checkConcurrencyLimit requires at least one in-flight request; zero and
// negatives would reject everything, and the API's 422 must say so plainly.
// An int32 from the request cannot overflow the column.
func checkConcurrencyLimit(limit int32) error {
	if limit < 1 {
		return huma.Error422UnprocessableEntity("concurrency_limit must be at least 1; null means unlimited")
	}
	return nil
}

// MinRunCapSeconds is the shortest run cap a provider may have (IMM-2201),
// as the column's CHECK has it: a shorter one would end every turn before
// it got anywhere.
const MinRunCapSeconds = 60

// checkRunCap refuses a run cap under MinRunCapSeconds, with a 422 that says
// so plainly (a schema violation's error would echo the value).
func checkRunCap(seconds int32) error {
	if seconds < MinRunCapSeconds {
		return huma.Error422UnprocessableEntity(fmt.Sprintf("run_cap_seconds must be at least %d; null means no cap", MinRunCapSeconds))
	}
	return nil
}

// The bounds on an allowed_models list, checked by checkAllowedModels.
const (
	MaxAllowedModels = 500
	MaxModelIDLength = 200
)

// checkAllowedModels trims each id, refuses a blank one, drops duplicates
// (keeping first-seen order) and bounds the list's size and each id's length.
// It runs on create and PATCH, before anything is stored.
func checkAllowedModels(in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		m := strings.TrimSpace(raw)
		if m == "" {
			return nil, huma.Error422UnprocessableEntity("allowed_models must not contain a blank model id")
		}
		if utf8.RuneCountInString(m) > MaxModelIDLength {
			return nil, huma.Error422UnprocessableEntity("allowed_models has a model id longer than 200 characters")
		}
		if seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	if len(out) > MaxAllowedModels {
		return nil, huma.Error422UnprocessableEntity("allowed_models may hold at most 500 model ids")
	}
	return out, nil
}

// encodeAllowedModels marshals the list to store. An empty list stores NULL:
// both mean "no model chosen", which db.ModelAllowed reads as allowing all.
func encodeAllowedModels(models []string) []byte {
	if len(models) == 0 {
		return nil
	}
	enc, err := json.Marshal(models)
	if err != nil {
		return nil
	}
	return enc
}

// decodeAllowedModels reads the stored list; NULL (no model chosen, so every
// model allowed) becomes an empty slice. A row's value is written only through this API, so a body that
// is not a JSON array of strings is a bug to log, not input to report.
func decodeAllowedModels(stored []byte) []string {
	if stored == nil {
		return []string{}
	}
	var models []string
	if err := json.Unmarshal(stored, &models); err != nil {
		return []string{}
	}
	return models
}

// parseModelList reads model ids from an OpenAI-style body,
// {"data":[{"id":...}]}, or an Ollama-style body, {"models":[{"name":...}]}.
// It returns nil when neither key is present, which the caller turns into a 502.
func parseModelList(body []byte) []string {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil
	}
	if raw, ok := envelope["data"]; ok {
		var data []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &data); err == nil {
			out := make([]string, 0, len(data))
			for _, m := range data {
				if m.ID != "" {
					out = append(out, m.ID)
				}
			}
			return out
		}
	}
	if raw, ok := envelope["models"]; ok {
		var models []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &models); err == nil {
			out := make([]string, 0, len(models))
			for _, m := range models {
				if m.Name != "" {
					out = append(out, m.Name)
				}
			}
			return out
		}
	}
	return nil
}

// checkBaseURL accepts an absolute http or https URL with a host and no
// user info. User info is refused because base_url is returned in every
// response, so a password embedded in it would leak the way the credential
// field is designed not to.
func checkBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return huma.Error422UnprocessableEntity("base_url must be an absolute http or https URL")
	}
	if u.User != nil {
		return huma.Error422UnprocessableEntity("base_url must not carry a user name or password; set the credential instead")
	}
	return nil
}

// newUUID mints a random (version 4) UUID from crypto/rand.
func newUUID() (pgtype.UUID, error) {
	var u pgtype.UUID
	if _, err := rand.Read(u.Bytes[:]); err != nil {
		return u, err
	}
	u.Bytes[6] = u.Bytes[6]&0x0f | 0x40
	u.Bytes[8] = u.Bytes[8]&0x3f | 0x80
	u.Valid = true
	return u, nil
}

func parseUUID(s string) (pgtype.UUID, error) {
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		return u, huma.Error404NotFound("no such provider")
	}
	return u, nil
}

func uuidString(u pgtype.UUID) string {
	v, _ := u.Value()
	s, _ := v.(string)
	return s
}

// routeOrganization is the organization an {orgID} route names, as the
// guard resolved it. The guard has checked the caller's permission in that
// organization's domain and rewritten a slug to the id, so the id is parsed
// here and checked against the Scope the guard authorized in: a handler
// must never act in an organization other than the one it authorized.
func routeOrganization(ctx context.Context, raw string) (pgtype.UUID, error) {
	id, err := parseUUID(raw)
	if err != nil {
		return id, errNoSuchOrganization()
	}
	// Fail closed: a request the guard did not authorize in an organization
	// has no scope, and acts in none.
	if uuidString(id) == db.InstallOrganizationID {
		return id, errNoSuchOrganization()
	}
	if scope, ok := AuthScopeFromContext(ctx); !ok || scope.Organization != db.OrganizationDomain(id) {
		return id, errNoSuchOrganization()
	}
	return id, nil
}
