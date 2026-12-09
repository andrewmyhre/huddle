package server

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// ProjectProviderChoice is one provider a project may use, as GET
// .../providers lists it: no credential, base URL or kind.
type ProjectProviderChoice struct {
	ID                 string            `json:"id" format:"uuid" doc:"Provider id; provider_id on create takes it, or the name."`
	Name               string            `json:"name" doc:"Provider name, unique."`
	AcceptsTemperature bool              `json:"accepts_temperature" doc:"Whether a conversation on this provider (with the default claude-agent-sdk harness) takes a temperature (IMM-2219, IMM-2403): false for a provider whose models take none, such as an anthropic_api_key one, where a create or message with a temperature is 422. The provider kind itself is not served."`
	Anthropic          bool              `json:"anthropic" doc:"Whether this is an Anthropic API-key provider (IMM-2968). Only a conversation on such a provider can be switched onto the caller's own Claude subscription (422 otherwise), because another kind's history may be refused by Anthropic. The kind itself is not served."`
	Tier               string            `json:"tier" enum:"organization,install" doc:"Where the provider comes from (IMM-2731): organization for one of the project's own organization, install for one the Admin registered for the whole install."`
	Models             []string          `json:"models" nullable:"false" doc:"Exactly the model ids the project may use on this provider, and no others: the provider's allowed_models narrowed by the project's allowed_providers, in the order of the project's entry when it lists models and otherwise in the provider's own order; or, when neither limits them (the provider's allowed_models is not set and the project does not narrow it), the ids the provider's upstream lists, in its order, each once. Never null. An empty list means the upstream could not be listed right now, so no model can be used on the provider until it can; a provider the project may use no model of for any other reason is left out of providers."`
	ModelCapabilities  []ModelCapability `json:"model_capabilities,omitempty" required:"false" nullable:"false" doc:"What each of models takes as input (IMM-2718): images and PDFs as content blocks, yes, no or unknown, in the order of models. Read from what Huddle has stored, never probed here. The composer marks an image or PDF attachment as going to the model as a file where its model does not take it."`
}

// SubscriptionModels are the models a launch on a Claude subscription offers
// (IMM-2959): the CLI's own aliases for the current Opus, Sonnet and Haiku, in
// the order the picker shows them. Each is accepted by subscriptionModel (a
// test pins that), so the picker never offers a model the launch refuses. The
// subscription's plan decides what a name resolves to; Huddle lists no
// versioned ids because they would age.
var SubscriptionModels = []string{"sonnet", "opus", "haiku"}

// DefaultSubscriptionModel is the model a default launch on a subscription
// takes: the personal default names a subscription but no model.
const DefaultSubscriptionModel = "sonnet"

// DefaultSourceSubscription is default_source when the caller's own default
// subscription decides ("your subscription").
const DefaultSourceSubscription = "subscription"

// ProjectSubscriptionChoice is one of the caller's own Claude subscriptions as
// GET .../providers lists it (IMM-2959): the caller's, never another user's, and
// only while it is signed in and the project may launch on one.
type ProjectSubscriptionChoice struct {
	ID      string   `json:"id" format:"uuid" doc:"The subscription's id; subscription_id on create takes it, with no provider_id."`
	Name    string   `json:"name" doc:"What the picker shows, for example \"My Claude subscription: work\". The name is the one you gave it; the account email is never here."`
	Models  []string `json:"models" nullable:"false" doc:"The Claude models a launch on it takes (aliases: sonnet, opus, haiku). The same for every subscription."`
	Default bool     `json:"default" doc:"Whether this is your default subscription (Account, Subscriptions)."`
}

// ListProjectProvidersInput is the request of GET .../providers.
type ListProjectProvidersInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
}

// UsableDefault is a project's default as its providers list shows it, the
// project's own, else its organization's (IMM-2730), else the install's
// (IMM-2728): only while the project may
// still use it, so its provider always exists.
type UsableDefault struct {
	ProviderID string `json:"provider_id" format:"uuid" doc:"The default provider's id, one of providers."`
	Model      string `json:"model" doc:"The default model."`
}

// UsableDefaultSubscription is the caller's own default when it is their
// subscription (default_source subscription, IMM-2959).
type UsableDefaultSubscription struct {
	SubscriptionID string `json:"subscription_id" format:"uuid" doc:"The default subscription's id, one of subscriptions."`
	Model          string `json:"model" doc:"The default model, one of its models."`
}

// usableDefaultSubscriptionFields is UsableDefaultSubscription without its Schema method.
type usableDefaultSubscriptionFields UsableDefaultSubscription

// Schema implements huma.SchemaProvider: nullable and inlined, as UsableDefault is.
func (UsableDefaultSubscription) Schema(r huma.Registry) *huma.Schema {
	s := *r.Schema(reflect.TypeFor[usableDefaultSubscriptionFields](), false, "UsableDefaultSubscription")
	s.Nullable = true
	return &s
}

// usableDefaultFields is UsableDefault without its Schema method.
type usableDefaultFields UsableDefault

// Schema implements huma.SchemaProvider: UsableDefault is inlined and
// nullable, as ProjectDefault is, while its provider_id is not nullable.
func (UsableDefault) Schema(r huma.Registry) *huma.Schema {
	s := *r.Schema(reflect.TypeFor[usableDefaultFields](), false, "UsableDefault")
	s.Nullable = true
	return &s
}

// ListProjectProvidersOutput is the response of GET .../providers.
type ListProjectProvidersOutput struct {
	Body struct {
		Providers           []ProjectProviderChoice     `json:"providers" nullable:"false" doc:"Every provider the project may use, sorted by name: every provider of its organization and of the install (the Admin's install-wide providers, IMM-2728) when the project is not restricted, only its allowed ones when it is. A provider the project may use no model of is left out, so an empty providers list means the project can use none. This is what the project is allowed to use; it does not check that a provider is set up (a credential, a base URL), so a misconfigured provider can still fail at create."`
		Subscriptions       []ProjectSubscriptionChoice `json:"subscriptions" nullable:"false" doc:"Your own Claude subscriptions that a launch here may use (IMM-2959): signed in (active), yours and no one else's, and left out altogether when the project only allows providers that are not Anthropic's (a launch would be 409) or when you are a project token. Always a list. A launch sends subscription_id and a model of the subscription's models, and no provider_id."`
		DefaultSubscription *UsableDefaultSubscription  `json:"default_subscription" doc:"Your default subscription and model when it decides the default (default_source subscription): the setting Launch my sessions on my subscription by default is on and your default subscription is in subscriptions. null otherwise."`
		DefaultSource       *string                     `json:"default_source" enum:"project,organization,install,subscription" doc:"The tier whose default a create without provider_id and model uses (IMM-2731): your subscription (subscription, IMM-2959) when it decides, else project, else organization, else install, the order createChoice reads. null when no tier has one. It is set even when default is null because that tier's provider was deleted or is no longer allowed."`
		Default             *UsableDefault              `json:"default" doc:"The project's default provider and model, when it has one the project may still use: the provider is in providers and the model in its models. null when there is no default, and when it is no longer allowed (a create without provider_id and model then says why). It is still the tiers' default when default_source is subscription: what a launch on a provider falls back to."`
	}
}

// ListProviders is GET /api/v1/projects/{projectID}/providers (IMM-2180):
// what a create in the project may choose, with the default marked. Its
// permission is AgentConversations: Create, so anyone who can start a
// session, a project token included, can see the choices. It shows
// only the providers the project may use, so a restricted project does not
// learn of any other.
//
// Nothing in it is null-as-wildcard: an unrestricted project lists every
// provider, and models is always a list. The server stores no model list
// for a provider whose allowed_models is not set, so such a provider (the
// project not narrowing it) gets its upstream's list (IMM-2188), asked of
// every such provider at once, each bounded and cached by
// ProviderAPI.ListedModels, and that list is then exactly what a create may
// use (checkListedModel); an upstream that cannot be listed leaves the list
// empty, and nothing can be used on it until it can. A provider with no
// usable model for any other reason is left out.
func (a *SessionAPI) ListProviders(ctx context.Context, in *ListProjectProvidersInput) (*ListProjectProvidersOutput, error) {
	project, err := a.project(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	rows, err := a.q.ListProvidersOfProject(ctx, project.ID)
	if err != nil {
		return nil, a.internal(ctx, "list project providers", err)
	}
	providers, err := a.q.ListProviderChoices(ctx, project.OrganizationID)
	if err != nil {
		return nil, a.internal(ctx, "list providers", err)
	}
	choices := projectChoices(db.ProjectAccessFromRows(project, rows), providers)
	out := &ListProjectProvidersOutput{}
	out.Body.Providers = make([]ProjectProviderChoice, 0, len(choices))
	anthropic := map[pgtype.UUID]bool{}
	for _, p := range providers {
		anthropic[p.ID] = ProviderKind(p.Kind) == KindAnthropicAPIKey
	}
	for _, c := range choices {
		models := c.models
		if models == nil {
			models = []string{}
		}
		out.Body.Providers = append(out.Body.Providers, ProjectProviderChoice{ID: uuidString(c.id), Name: c.name, Tier: c.tier, AcceptsTemperature: c.acceptsTemperature, Anthropic: anthropic[c.id], Models: models})
	}
	a.fillOpenModels(ctx, choices, out.Body.Providers)
	a.fillCapabilities(ctx, project.OrganizationID, choices, out.Body.Providers)
	// After the fill: an open provider's default must be one its upstream
	// lists, as a create requires (checkListedModel). The tier that decides
	// is the one a create takes (tierDefaults, decidingTier). A tier with a
	// model decides even with its provider deleted, which usableDefault then
	// shows as none.
	org, install, err := a.tierDefaults(ctx, project)
	if err != nil {
		return nil, err
	}
	caller, _ := actorFromContext(ctx)
	subs, subDefault, err := a.subscriptionChoices(ctx, project, caller)
	if err != nil {
		return nil, err
	}
	out.Body.Subscriptions = subs
	defaultOf := project
	if t, ok := decidingTier(project, org, install); ok {
		defaultOf.DefaultProviderID, defaultOf.DefaultModel = t.provider, t.model
		source := t.tier
		out.Body.DefaultSource = &source
	}
	out.Body.Default = usableDefault(defaultOf, out.Body.Providers)
	if subDefault != nil {
		// IMM-2959: the caller's own default decides ahead of every tier, so a
		// create without a provider does what default_subscription says. default
		// stays what the tiers would give, the provider launch it falls back to,
		// so a project's settings page can still show its own default.
		source := DefaultSourceSubscription
		out.Body.DefaultSource = &source
		out.Body.DefaultSubscription = subDefault
	}
	return out, nil
}

// subscriptionLabel is what a subscription is called in the picker: its name
// (never its account email), or just the kind when it has none.
func subscriptionLabel(r sqlc.UserClaudeSubscription) string {
	if r.Name.Valid && r.Name.String != "" {
		return "My Claude subscription: " + r.Name.String
	}
	return "My Claude subscription"
}

// subscriptionChoices is the caller's own subscriptions that a launch in
// project may use, and their default when it decides (IMM-2959). A caller with
// no subscriptions, a project token (not a person), a server with no
// subscription registry, and a project whose allowed providers exclude
// Anthropic (subscriptionAllowed, the same check the launch makes, so the
// picker never offers a launch that is 409) all get none. Only active ones are
// listed, and only the caller's rows are read (every query is keyed by owner).
// The default decides only with the personal setting on, and only if the
// user's default subscription is among the choices.
//
// by is named by the caller, not read from ctx (IMM-3175): a workflow step
// runs on the engine's own context, which has no actor, so it passes the
// person who started the run. An HTTP caller passes actorFromContext, so a
// token (or no actor) still gets none.
func (a *SessionAPI) subscriptionChoices(ctx context.Context, project sqlc.Project, by string) ([]ProjectSubscriptionChoice, *UsableDefaultSubscription, error) {
	none := []ProjectSubscriptionChoice{}
	if by == "" || strings.HasPrefix(by, "token:") || a.subscriptions == nil || a.planSubscription == nil {
		return none, nil, nil
	}
	if err := a.subscriptionAllowed(ctx, project); err != nil {
		var se huma.StatusError
		if errors.As(err, &se) && se.GetStatus() == 409 {
			return none, nil, nil
		}
		return nil, nil, err
	}
	rows, err := a.q.ListClaudeSubscriptions(ctx, by)
	if err != nil {
		return nil, nil, a.internal(ctx, "list the caller's subscriptions", err)
	}
	out := make([]ProjectSubscriptionChoice, 0, len(rows))
	var def *sqlc.UserClaudeSubscription
	for i, r := range rows {
		if r.Status != SubscriptionActive {
			continue
		}
		out = append(out, ProjectSubscriptionChoice{ID: uuidString(r.ID), Name: subscriptionLabel(r), Models: slices.Clone(SubscriptionModels), Default: r.IsDefault})
		if r.IsDefault {
			def = &rows[i]
		}
	}
	if def == nil || len(out) == 0 {
		return out, nil, nil
	}
	on, err := a.launchOnSubscription(ctx, by)
	if err != nil || !on {
		return out, nil, err
	}
	return out, &UsableDefaultSubscription{SubscriptionID: uuidString(def.ID), Model: DefaultSubscriptionModel}, nil
}

// launchOnSubscription is the caller's personal setting "Launch my sessions on
// my subscription by default": off for a user who never saved settings.
func (a *SessionAPI) launchOnSubscription(ctx context.Context, user string) (bool, error) {
	row, err := a.q.GetUserSettings(ctx, user)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, a.internal(ctx, "read the caller's settings", err)
	}
	return row.LaunchOnSubscription, nil
}

// fillOpenModels sets the models of each open choice (neither the provider
// nor the project limits them) to its upstream's list, asking every such
// provider at once. A provider whose upstream cannot be listed keeps its
// empty list. out[i] is choices[i].
func (a *SessionAPI) fillOpenModels(ctx context.Context, choices []pendingChoice, out []ProjectProviderChoice) {
	if a.listModels == nil {
		return
	}
	var wg sync.WaitGroup
	for i, c := range choices {
		if !c.open {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if models := a.listModels(ctx, c.id); len(models) > 0 {
				out[i].Models = models
			}
		}()
	}
	wg.Wait()
}

// fillCapabilities sets each choice's model_capabilities from what is stored
// (IMM-2718), one read for the organization. out[i] is choices[i].
func (a *SessionAPI) fillCapabilities(ctx context.Context, org pgtype.UUID, choices []pendingChoice, out []ProjectProviderChoice) {
	var stored map[string]map[string]sqlc.ProviderModelCapability
	if a.caps != nil {
		stored = a.caps.CapabilitiesByProvider(ctx, org)
		// An install provider is listed too (IMM-2728); its capabilities
		// are the install row's.
		for id, models := range a.caps.CapabilitiesByProvider(ctx, mustInstallID()) {
			if stored == nil {
				stored = map[string]map[string]sqlc.ProviderModelCapability{}
			}
			stored[id] = models
		}
	}
	for i, c := range choices {
		rows := stored[uuidString(c.id)]
		caps := make([]ModelCapability, 0, len(out[i].Models))
		for _, m := range out[i].Models {
			r, ok := rows[m]
			caps = append(caps, capabilityView(c.kind, m, r, ok))
		}
		out[i].ModelCapabilities = caps
	}
}

// pendingChoice is one provider a project may use: open says neither level
// limits its models, and models is then empty (ListProviders fills it from
// the upstream, and that list is what may be used); otherwise models is the
// non-empty list it may use.
type pendingChoice struct {
	id                 pgtype.UUID
	name               string
	acceptsTemperature bool
	kind               ProviderKind
	models             []string
	open               bool
	tier               string
}

// projectChoices is, for each provider (in the order given), the models a
// project with access may use on it, leaving out a provider it may use no
// model of. It decides as db.ProjectModelAllowed does, so a model is listed
// exactly when a create may use it, and a provider is open (no models of its
// own, so its upstream list decides) exactly when the gate allows it every model (TestProjectChoicesAgreeWithTheGate): the
// provider's allowed_models (empty or NULL: any; not a JSON array of
// strings: none) narrowed by the project's entry (models null: the
// provider's; a list: those the provider also allows; empty: none).
func projectChoices(access db.ProjectAccess, providers []sqlc.ListProviderChoicesRow) []pendingChoice {
	out := make([]pendingChoice, 0, len(providers))
	for _, p := range providers {
		var own []string
		if p.AllowedModels != nil {
			if err := json.Unmarshal(p.AllowedModels, &own); err != nil {
				continue
			}
		}
		models, ok := choiceModels(access, uuidString(p.ID), own)
		if !ok {
			continue
		}
		tier := tierInstall
		if p.Own {
			tier = tierOrganization
		}
		c := pendingChoice{id: p.ID, name: p.Name, tier: tier, acceptsTemperature: acceptsTemperature(LabHarnessClaude, ProviderKind(p.Kind)), kind: ProviderKind(p.Kind), open: models == nil}
		if models != nil {
			c.models = *models
		}
		out = append(out, c)
	}
	return out
}

// choiceModels is the models a project with access may use on provider id,
// whose own list is own (empty: any): nil for any, else a non-empty list.
// ok is false when it may use none: the provider is not listed, its entry
// names no models, or none of them is one the provider allows.
func choiceModels(access db.ProjectAccess, id string, own []string) (models *[]string, ok bool) {
	if access.AllProviders {
		return ownModels(own)
	}
	for _, e := range access.Providers {
		if e.ProviderID != id {
			continue
		}
		if e.AllModels {
			return ownModels(own)
		}
		var list []string
		for _, m := range e.Models {
			if db.ModelAllowed(own, m) {
				list = append(list, m)
			}
		}
		if len(list) == 0 {
			return nil, false
		}
		return &list, true
	}
	return nil, false
}

// ownModels is a provider's own list as a choice's models: nil (any) when
// it is empty, else its ids with the empty id left out, because no create
// may use it (db.ModelAllowed). ok is false when that leaves none.
func ownModels(own []string) (*[]string, bool) {
	if len(own) == 0 {
		return nil, true
	}
	var list []string
	for _, m := range own {
		if m != "" {
			list = append(list, m)
		}
	}
	if len(list) == 0 {
		return nil, false
	}
	return &list, true
}

// usableDefault is the project's default when the project may still use
// it: its provider among choices, and its model in that provider's list.
// The list is exact (an open provider's is its upstream's, filled first),
// so an empty one, an upstream that could not be listed, allows none.
func usableDefault(project sqlc.Project, choices []ProjectProviderChoice) *UsableDefault {
	if !project.DefaultProviderID.Valid {
		return nil
	}
	id := uuidString(project.DefaultProviderID)
	for _, c := range choices {
		if c.ID != id {
			continue
		}
		// Not db.ModelAllowed, which reads an empty list as every model:
		// here the list is exact, and empty allows none.
		if !slices.Contains(c.Models, project.DefaultModel.String) {
			return nil
		}
		return &UsableDefault{ProviderID: id, Model: project.DefaultModel.String}
	}
	return nil
}

// checkListedModel enforces that, where neither the provider nor the
// project limits the models (the provider's allowed_models is not set and
// access does not narrow it), only a model its upstream lists may be used
// (IMM-2188): the list GET .../providers shows is exactly what may be used.
// list is ProviderAPI.ListedModels, cached and shared. Where either level
// limits the models it returns nil, the stored lists deciding
// (db.ProjectModelAllowed). An upstream that cannot be listed, or no list
// to ask, is a 503 of fixed text, never an allowance; a model it does not
// list is a refusedChoice 422.
func checkListedModel(ctx context.Context, list func(context.Context, pgtype.UUID) []string, access db.ProjectAccess, provider sqlc.Provider, model string) error {
	var own []string
	if provider.AllowedModels != nil {
		if err := json.Unmarshal(provider.AllowedModels, &own); err != nil {
			// A corrupt list allows nothing; the gate has refused it.
			return nil
		}
	}
	if models, ok := choiceModels(access, uuidString(provider.ID), own); !ok || models != nil {
		return nil
	}
	var listed []string
	if list != nil {
		listed = list(ctx, provider.ID)
	}
	if listed == nil {
		return huma.Error503ServiceUnavailable("the provider's models cannot be listed right now, so no model can be used on it; try again later")
	}
	if !slices.Contains(listed, model) {
		return refusedChoice{huma.Error422UnprocessableEntity("the provider does not list model " + model)}
	}
	return nil
}
