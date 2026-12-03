package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/logging"
	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Always-allow rules above the project (IMM-2906, epic IMM-2903). A rule at
// the organization tier reaches every project of the organization, one at the
// install tier every project of every organization; a project keeps its own
// (permissionrules.go) and may switch an inherited one off for itself. The
// tables and the effective-list query are IMM-2905's; the schema's comment in
// migration 000067 and docs/roles.md say who holds what:
//
//   - OrganizationPermissionRules (Read, Create, Delete): an Organization
//     Admin, so an Owner, under /orgs/{orgID}/permission-rules. The guard
//     answers 404 for the install organization's id (IMM-2726).
//   - InstallPermissionRules (the same three): the global Admin, under
//     /admin/permission-rules.
//   - Switching an inherited rule off for a project, and back on, is
//     PermissionRules: Delete in the project (a Project Manager).
//   - No token of any kind holds any of them: none is in an allow-list, and
//     every handler here refuses a token anyway.
//
// A rule is never edited, so there is no Patch. Every create goes through the
// project's own gate (validateAlwaysAllow); an MCP tool rule must also name a
// server the tier can see (checkTierMCPServer).
//
// DELIVERY (IMM-2907): after a change commits, the running sessions it
// reaches are given their effective list again (SessionAPI.RulesChanged and
// its organization and install forms): an install rule change reaches every
// session, an organization change every session of its projects, a project's
// switch-off that project's. A rule going away (a delete, a switch-off) stops
// a session whose harness cannot be told, as a deleted project rule does.

const (
	// OrganizationPermissionRulesPath lists (GET) and adds (POST) an
	// organization's always-allow rules, and OrganizationPermissionRulePath
	// removes one.
	OrganizationPermissionRulesPath = OrganizationPath + "/permission-rules"
	OrganizationPermissionRulePath  = OrganizationPermissionRulesPath + "/{ruleID}"
	// AdminPermissionRulesPath and AdminPermissionRulePath are the install
	// tier's, the global Admin's.
	AdminPermissionRulesPath = APIPrefix + "/admin/permission-rules"
	AdminPermissionRulePath  = AdminPermissionRulesPath + "/{ruleID}"
	// ProjectPermissionRuleOverridePath is PUT (switch an inherited rule off
	// for the project) and DELETE (switch it back on).
	ProjectPermissionRuleOverridePath = ProjectPermissionRulePath + "/override"
)

// permissionRuleAuditKind is the audit kind of every change here.
const permissionRuleAuditKind = "permission_rule"

// maxAuditSubject is what the audit tables' subject column holds.
const maxAuditSubject = 200

// tierRuleStore is what the API reads through. pgTierRuleStore is Postgres; a
// test uses a fake.
type tierRuleStore interface {
	GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error)
	GetOrganization(ctx context.Context, id pgtype.UUID) (sqlc.Organization, error)
	ListOrgPermissionRules(ctx context.Context, organizationID pgtype.UUID) ([]sqlc.OrgPermissionRule, error)
	ListInstallPermissionRules(ctx context.Context) ([]sqlc.InstallPermissionRule, error)
	ListProjectPermissionRuleView(ctx context.Context, projectID pgtype.UUID) ([]sqlc.ListProjectPermissionRuleViewRow, error)
	// inTx runs fn in one transaction, committed only when fn returns nil.
	inTx(ctx context.Context, fn func(tierRuleTx) error) error
}

// tierRuleTx is a write's transaction: the rule, its project switches, the
// MCP registry it is checked against and the audit it writes.
type tierRuleTx interface {
	LockOrganizationForMCPServers(ctx context.Context, id pgtype.UUID) (pgtype.UUID, error)
	LockInstallMCPServers(ctx context.Context) error
	GetMCPServerIDByNameInRealm(ctx context.Context, arg sqlc.GetMCPServerIDByNameInRealmParams) (pgtype.UUID, error)
	AddOrgPermissionRule(ctx context.Context, arg sqlc.AddOrgPermissionRuleParams) (sqlc.OrgPermissionRule, error)
	GetOrgPermissionRule(ctx context.Context, arg sqlc.GetOrgPermissionRuleParams) (sqlc.OrgPermissionRule, error)
	DeleteOrgPermissionRule(ctx context.Context, arg sqlc.DeleteOrgPermissionRuleParams) (int64, error)
	AddInstallPermissionRule(ctx context.Context, arg sqlc.AddInstallPermissionRuleParams) (sqlc.InstallPermissionRule, error)
	GetInstallPermissionRule(ctx context.Context, id pgtype.UUID) (sqlc.InstallPermissionRule, error)
	DeleteInstallPermissionRule(ctx context.Context, id pgtype.UUID) (int64, error)
	PutOrgPermissionRuleOverride(ctx context.Context, arg sqlc.PutOrgPermissionRuleOverrideParams) (int64, error)
	DeleteOrgPermissionRuleOverride(ctx context.Context, arg sqlc.DeleteOrgPermissionRuleOverrideParams) (int64, error)
	PutInstallPermissionRuleOverride(ctx context.Context, arg sqlc.PutInstallPermissionRuleOverrideParams) (int64, error)
	DeleteInstallPermissionRuleOverride(ctx context.Context, arg sqlc.DeleteInstallPermissionRuleOverrideParams) (int64, error)
	InsertProjectAuditEvent(ctx context.Context, arg sqlc.InsertProjectAuditEventParams) error
	InsertOrganizationAuditEvent(ctx context.Context, arg sqlc.InsertOrganizationAuditEventParams) error
	InsertInstanceAuditEvent(ctx context.Context, arg sqlc.InsertInstanceAuditEventParams) error
}

type pgTierRuleStore struct {
	*sqlc.Queries
	pool *pgxpool.Pool
}

func (s pgTierRuleStore) inTx(ctx context.Context, fn func(tierRuleTx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error { return fn(sqlc.New(tx)) })
}

// TierPermissionRuleAPI serves the organization and install rule routes and a
// project's switch-offs of the rules it inherits.
type TierPermissionRuleAPI struct {
	store tierRuleStore
	log   *zap.Logger
	// delivery tells running sessions their effective rules changed (IMM-2907);
	// nil in a server with no sessions (the OpenAPI command, most tests).
	delivery RuleDelivery
}

// RuleDelivery is what a rule change calls once it has committed (the
// SessionAPI). revoke is whether a rule stopped applying: a session whose
// harness cannot be told is then stopped rather than left holding it.
type RuleDelivery interface {
	// ProjectRulesChanged is a project's own list or switch-offs.
	ProjectRulesChanged(ctx context.Context, project pgtype.UUID, revoke bool)
	OrganizationRulesChanged(ctx context.Context, organization pgtype.UUID, revoke bool)
	InstallRulesChanged(ctx context.Context, revoke bool)
}

// WithRuleDelivery sets where changes are delivered and returns a.
func (a *TierPermissionRuleAPI) WithRuleDelivery(d RuleDelivery) *TierPermissionRuleAPI {
	a.delivery = d
	return a
}

// deliver tells the sessions a committed change reaches. A client that goes
// away must not stop it halfway.
func (a *TierPermissionRuleAPI) deliver(ctx context.Context, r tierRealm, revoke bool) {
	if a.delivery == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if r.tier == MCPTierInstall {
		a.delivery.InstallRulesChanged(ctx, revoke)
		return
	}
	a.delivery.OrganizationRulesChanged(ctx, r.org, revoke)
}

// NewTierPermissionRuleAPI returns the handlers. pool is used only when a
// handler runs, so the OpenAPI command passes nil.
func NewTierPermissionRuleAPI(pool *pgxpool.Pool, log *zap.Logger) *TierPermissionRuleAPI {
	if log == nil {
		log = zap.NewNop()
	}
	a := &TierPermissionRuleAPI{log: log.With(zap.String("scope", logging.ScopeAPI))}
	if pool != nil {
		a.store = pgTierRuleStore{Queries: sqlc.New(pool), pool: pool}
	}
	return a
}

// OrganizationPermissionRulesInput names an organization's rules.
type OrganizationPermissionRulesInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
}

// OrganizationPermissionRuleInput names one rule of an organization.
type OrganizationPermissionRuleInput struct {
	OrgID  string `path:"orgID" doc:"The organization's id or its slug."`
	RuleID string `path:"ruleID" format:"uuid" doc:"Rule id."`
}

// InstallPermissionRuleInput names one rule of the install tier.
type InstallPermissionRuleInput struct {
	RuleID string `path:"ruleID" format:"uuid" doc:"Rule id."`
}

// TierPermissionRuleFields is the body of a create at either tier.
type TierPermissionRuleFields struct {
	ToolName    string `json:"tool_name" minLength:"1" maxLength:"200" doc:"The tool the rule is for, such as Bash, WebFetch or Read, or an MCP tool as mcp__<server>__<tool>."`
	RuleContent string `json:"rule_content,omitempty" maxLength:"2000" doc:"The pattern in the SDK's rule form, such as domain:www.amazon.com.au for WebFetch or npm test:* for Bash. Empty is a rule on the whole tool, which allows every call to it (any tool except personal and Huddle Mail MCP tools)."`
}

// CreateOrganizationPermissionRuleInput is the request of POST /orgs/{orgID}/permission-rules.
type CreateOrganizationPermissionRuleInput struct {
	OrgID string `path:"orgID" doc:"The organization's id or its slug."`
	Body  TierPermissionRuleFields
}

// CreateInstallPermissionRuleInput is the request of POST /admin/permission-rules.
type CreateInstallPermissionRuleInput struct {
	Body TierPermissionRuleFields
}

// CreateTierPermissionRuleOutput is the response of a create at either tier.
type CreateTierPermissionRuleOutput struct {
	Status int
	Body   struct {
		Rule ProjectPermissionRule `json:"rule" doc:"The rule stored. A rule the tier already had is returned as it was, with its first creator and time."`
	}
}

// ProjectPermissionRuleOverrideInput is the request of PUT and DELETE .../override.
type ProjectPermissionRuleOverrideInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	RuleID    string `path:"ruleID" format:"uuid" doc:"The inherited rule's id."`
}

// ProjectPermissionRuleOutput is the answer of an override route: the rule as
// the project's list now shows it.
type ProjectPermissionRuleOutput struct {
	Body struct {
		Rule ProjectPermissionRule `json:"rule"`
	}
}

func errNoSuchPermissionRule() error { return huma.Error404NotFound("no such permission rule") }

func (a *TierPermissionRuleAPI) internal(ctx context.Context, what string, err error) error {
	a.log.Warn(what+" failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error500InternalServerError("the permission rule store failed; try again")
}

// ruleActor is the signed-in person, or the refusal. A token is refused first:
// no allow-list holds a permission-rule permission, so the guard cannot let
// one through, and this keeps it that way if one ever does.
func ruleActor(ctx context.Context, what string) (string, error) {
	if err := refuseToken(ctx, what); err != nil {
		return "", err
	}
	s, ok := SessionFromContext(ctx)
	if !ok {
		return "", huma.Error403Forbidden("only a signed-in user can " + what)
	}
	return s.UserID, nil
}

// ruleAuditSubject is the rule in its SDK form, cut to what the audit tables
// hold (200 characters), with an ellipsis when it was cut.
func ruleAuditSubject(tool, content string) string {
	r := []rune(ruleText(tool, content))
	if len(r) <= maxAuditSubject {
		return string(r)
	}
	return string(r[:maxAuditSubject-3]) + "..."
}

// tierRuleOut is a stored tier rule as the API shows it.
func tierRuleOut(id pgtype.UUID, tier, tool, content, by string, at pgtype.Timestamptz) ProjectPermissionRule {
	return ProjectPermissionRule{ID: uuidString(id), ToolName: tool, RuleContent: content, Rule: ruleText(tool, content),
		Tier: tier, CreatedBy: by, CreatedAt: at.Time}
}

// tierRealm is the tier a request works in: the organization's, or the install's.
type tierRealm struct {
	tier string
	org  pgtype.UUID
}

// orgRealm resolves an organization route's id. The guard has already turned
// a slug into the id and answered 404 for the install organization; the check
// here keeps a caller that reaches the handler another way from the install
// tier through it.
func (a *TierPermissionRuleAPI) orgRealm(ctx context.Context, raw string) (tierRealm, error) {
	id, err := parseUUID(raw)
	if err != nil || !id.Valid || uuidString(id) == db.InstallOrganizationID {
		return tierRealm{}, errNoSuchOrganization()
	}
	if _, err := a.store.GetOrganization(ctx, id); errors.Is(err, pgx.ErrNoRows) {
		return tierRealm{}, errNoSuchOrganization()
	} else if err != nil {
		return tierRealm{}, a.internal(ctx, "read organization", err)
	}
	return tierRealm{tier: MCPTierOrganization, org: id}, nil
}

func installRuleRealm() tierRealm { return tierRealm{tier: MCPTierInstall} }

func (a *TierPermissionRuleAPI) list(ctx context.Context, r tierRealm) (*ListProjectPermissionRulesOutput, error) {
	out := &ListProjectPermissionRulesOutput{}
	if r.tier == MCPTierInstall {
		rows, err := a.store.ListInstallPermissionRules(ctx)
		if err != nil {
			return nil, a.internal(ctx, "list install permission rules", err)
		}
		out.Body.Rules = make([]ProjectPermissionRule, 0, len(rows))
		for _, x := range rows {
			out.Body.Rules = append(out.Body.Rules, tierRuleOut(x.ID, r.tier, x.ToolName, x.RuleContent, x.CreatedBy, x.CreatedAt))
		}
		return out, nil
	}
	rows, err := a.store.ListOrgPermissionRules(ctx, r.org)
	if err != nil {
		return nil, a.internal(ctx, "list organization permission rules", err)
	}
	out.Body.Rules = make([]ProjectPermissionRule, 0, len(rows))
	for _, x := range rows {
		out.Body.Rules = append(out.Body.Rules, tierRuleOut(x.ID, r.tier, x.ToolName, x.RuleContent, x.CreatedBy, x.CreatedAt))
	}
	return out, nil
}

// checkTierMCPServer is nil unless tool is an MCP tool of a server this tier
// cannot see, which is a 422. An organization rule needs a server registered
// for the organization or for the installation, an install rule one
// registered for the installation. The stricter reading is deliberate: a
// project's own server of the same name is no reason to allow it, since the
// rule would then run that project's tools unasked. It runs inside the write's
// transaction, under the registry's own locks (lockMCP), so a server deleted
// at the same time cannot leave a rule behind.
func (a *TierPermissionRuleAPI) checkTierMCPServer(ctx context.Context, tx tierRuleTx, r tierRealm, tool string) error {
	rest, ok := strings.CutPrefix(tool, mcpToolPrefix)
	if !ok {
		return nil
	}
	name, _, _ := strings.Cut(rest, "__")
	has := func(arg sqlc.GetMCPServerIDByNameInRealmParams) (bool, error) {
		_, err := tx.GetMCPServerIDByNameInRealm(ctx, arg)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	}
	if r.tier == MCPTierOrganization {
		found, err := has(sqlc.GetMCPServerIDByNameInRealmParams{Name: name, OrganizationID: r.org})
		if err != nil {
			return a.internal(ctx, "check an MCP server for a rule", err)
		}
		if found {
			return nil
		}
	}
	found, err := has(sqlc.GetMCPServerIDByNameInRealmParams{Name: name})
	if err != nil {
		return a.internal(ctx, "check an MCP server for a rule", err)
	}
	if found {
		return nil
	}
	if r.tier == MCPTierOrganization {
		return huma.Error422UnprocessableEntity("neither the organization nor the installation has an MCP server named " + name + ", so a rule for its tools is not stored")
	}
	return huma.Error422UnprocessableEntity("the installation has no MCP server named " + name + ", so a rule for its tools is not stored")
}

// lockMCP takes the locks MCP server writes take (tieredmcpservers.go lock),
// in the order they take them: the organization's row, then the install tier's.
func (a *TierPermissionRuleAPI) lockMCP(ctx context.Context, tx tierRuleTx, r tierRealm) error {
	if r.tier == MCPTierOrganization {
		if _, err := tx.LockOrganizationForMCPServers(ctx, r.org); errors.Is(err, pgx.ErrNoRows) {
			return errNoSuchOrganization()
		} else if err != nil {
			return a.internal(ctx, "lock organization", err)
		}
	}
	if err := tx.LockInstallMCPServers(ctx); err != nil {
		return a.internal(ctx, "lock install MCP servers", err)
	}
	return nil
}

func (a *TierPermissionRuleAPI) audit(ctx context.Context, tx tierRuleTx, r tierRealm, actor, action, subject string) error {
	id, err := newUUID()
	if err != nil {
		return a.internal(ctx, "mint audit id", err)
	}
	if r.tier == MCPTierInstall {
		if err := tx.InsertInstanceAuditEvent(ctx, sqlc.InsertInstanceAuditEventParams{ID: id, Actor: actor, Kind: permissionRuleAuditKind, Action: action, Subject: subject}); err != nil {
			return a.internal(ctx, "write instance audit event", err)
		}
		return nil
	}
	if err := tx.InsertOrganizationAuditEvent(ctx, sqlc.InsertOrganizationAuditEventParams{ID: id, OrganizationID: r.org, Actor: actor, Kind: permissionRuleAuditKind, Action: action, Subject: subject}); err != nil {
		return a.internal(ctx, "write organization audit event", err)
	}
	return nil
}

func (a *TierPermissionRuleAPI) create(ctx context.Context, r tierRealm, in TierPermissionRuleFields) (*CreateTierPermissionRuleOutput, error) {
	by, err := ruleActor(ctx, "add always-allow rules")
	if err != nil {
		return nil, err
	}
	tool, content := strings.TrimSpace(in.ToolName), in.RuleContent
	if err := validateAlwaysAllow(tool, content); err != nil {
		return nil, huma.Error422UnprocessableEntity(err.Error())
	}
	id, err := newUUID()
	if err != nil {
		return nil, a.internal(ctx, "mint permission rule id", err)
	}
	var out *CreateTierPermissionRuleOutput
	err = a.store.inTx(ctx, func(tx tierRuleTx) error {
		out = &CreateTierPermissionRuleOutput{Status: http.StatusCreated}
		if strings.HasPrefix(tool, mcpToolPrefix) {
			if err := a.lockMCP(ctx, tx, r); err != nil {
				return err
			}
			if err := a.checkTierMCPServer(ctx, tx, r, tool); err != nil {
				return err
			}
		}
		var stored ProjectPermissionRule
		if r.tier == MCPTierInstall {
			row, err := tx.AddInstallPermissionRule(ctx, sqlc.AddInstallPermissionRuleParams{ID: id, ToolName: tool, RuleContent: content, CreatedBy: by})
			if err != nil {
				return a.internal(ctx, "store install permission rule", err)
			}
			stored = tierRuleOut(row.ID, r.tier, row.ToolName, row.RuleContent, row.CreatedBy, row.CreatedAt)
		} else {
			row, err := tx.AddOrgPermissionRule(ctx, sqlc.AddOrgPermissionRuleParams{ID: id, OrganizationID: r.org, ToolName: tool, RuleContent: content, CreatedBy: by})
			if err != nil {
				return a.internal(ctx, "store organization permission rule", err)
			}
			stored = tierRuleOut(row.ID, r.tier, row.ToolName, row.RuleContent, row.CreatedBy, row.CreatedAt)
		}
		out.Body.Rule = stored
		// A rule the tier already had comes back with its own id: nothing
		// changed, so nothing is audited.
		if stored.ID != uuidString(id) {
			return nil
		}
		return a.audit(ctx, tx, r, by, "create", ruleAuditSubject(tool, content))
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("permission rule added", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier),
		zap.String("organization", uuidString(r.org)), zap.String("rule", out.Body.Rule.ID), zap.String("by", by))
	// A rule the tier already had changes nothing for any session.
	if out.Body.Rule.ID == uuidString(id) {
		a.deliver(ctx, r, false)
	}
	return out, nil
}

func (a *TierPermissionRuleAPI) del(ctx context.Context, r tierRealm, rawID string) (*struct{}, error) {
	by, err := ruleActor(ctx, "delete always-allow rules")
	if err != nil {
		return nil, err
	}
	rid, err := parseUUID(rawID)
	if err != nil || !rid.Valid {
		return nil, errNoSuchPermissionRule()
	}
	err = a.store.inTx(ctx, func(tx tierRuleTx) error {
		var tool, content string
		if r.tier == MCPTierInstall {
			row, err := tx.GetInstallPermissionRule(ctx, rid)
			if errors.Is(err, pgx.ErrNoRows) {
				return errNoSuchPermissionRule()
			} else if err != nil {
				return a.internal(ctx, "read install permission rule", err)
			}
			tool, content = row.ToolName, row.RuleContent
			if _, err := tx.DeleteInstallPermissionRule(ctx, rid); err != nil {
				return a.internal(ctx, "delete install permission rule", err)
			}
		} else {
			row, err := tx.GetOrgPermissionRule(ctx, sqlc.GetOrgPermissionRuleParams{ID: rid, OrganizationID: r.org})
			if errors.Is(err, pgx.ErrNoRows) {
				return errNoSuchPermissionRule()
			} else if err != nil {
				return a.internal(ctx, "read organization permission rule", err)
			}
			tool, content = row.ToolName, row.RuleContent
			if _, err := tx.DeleteOrgPermissionRule(ctx, sqlc.DeleteOrgPermissionRuleParams{ID: rid, OrganizationID: r.org}); err != nil {
				return a.internal(ctx, "delete organization permission rule", err)
			}
		}
		return a.audit(ctx, tx, r, by, "delete", ruleAuditSubject(tool, content))
	})
	if err != nil {
		return nil, err
	}
	a.log.Info("permission rule deleted", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("tier", r.tier),
		zap.String("organization", uuidString(r.org)), zap.String("rule", rawID), zap.String("by", by))
	a.deliver(ctx, r, true)
	return &struct{}{}, nil
}

// ListOrganization is GET /api/v1/orgs/{orgID}/permission-rules.
func (a *TierPermissionRuleAPI) ListOrganization(ctx context.Context, in *OrganizationPermissionRulesInput) (*ListProjectPermissionRulesOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.list(ctx, r)
}

// CreateOrganization is POST /api/v1/orgs/{orgID}/permission-rules.
func (a *TierPermissionRuleAPI) CreateOrganization(ctx context.Context, in *CreateOrganizationPermissionRuleInput) (*CreateTierPermissionRuleOutput, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.create(ctx, r, in.Body)
}

// DeleteOrganization is DELETE /api/v1/orgs/{orgID}/permission-rules/{ruleID}.
func (a *TierPermissionRuleAPI) DeleteOrganization(ctx context.Context, in *OrganizationPermissionRuleInput) (*struct{}, error) {
	r, err := a.orgRealm(ctx, in.OrgID)
	if err != nil {
		return nil, err
	}
	return a.del(ctx, r, in.RuleID)
}

// ListInstall is GET /api/v1/admin/permission-rules.
func (a *TierPermissionRuleAPI) ListInstall(ctx context.Context, _ *struct{}) (*ListProjectPermissionRulesOutput, error) {
	return a.list(ctx, installRuleRealm())
}

// CreateInstall is POST /api/v1/admin/permission-rules.
func (a *TierPermissionRuleAPI) CreateInstall(ctx context.Context, in *CreateInstallPermissionRuleInput) (*CreateTierPermissionRuleOutput, error) {
	return a.create(ctx, installRuleRealm(), in.Body)
}

// DeleteInstall is DELETE /api/v1/admin/permission-rules/{ruleID}.
func (a *TierPermissionRuleAPI) DeleteInstall(ctx context.Context, in *InstallPermissionRuleInput) (*struct{}, error) {
	return a.del(ctx, installRuleRealm(), in.RuleID)
}

// ---- a project's switch-offs ----

// PutOverride is PUT .../permission-rules/{ruleID}/override: switch the
// inherited rule off for the project. Idempotent.
func (a *TierPermissionRuleAPI) PutOverride(ctx context.Context, in *ProjectPermissionRuleOverrideInput) (*ProjectPermissionRuleOutput, error) {
	return a.setOverride(ctx, in, true)
}

// DeleteOverride is DELETE .../override: switch it back on. Idempotent.
func (a *TierPermissionRuleAPI) DeleteOverride(ctx context.Context, in *ProjectPermissionRuleOverrideInput) (*ProjectPermissionRuleOutput, error) {
	return a.setOverride(ctx, in, false)
}

// viewRule finds id in the project's list as the narrowest-tier winner. A
// project's own rule, a rule another tier's copy hides, another
// organization's rule and an unknown id are all not found: only a rule the
// project really inherits can be switched.
func (a *TierPermissionRuleAPI) viewRule(ctx context.Context, project, id pgtype.UUID) (*sqlc.ListProjectPermissionRuleViewRow, error) {
	rows, err := a.store.ListProjectPermissionRuleView(ctx, project)
	if err != nil {
		return nil, a.internal(ctx, "list the project's permission rules", err)
	}
	for i := range rows {
		if rows[i].ID == id {
			return &rows[i], nil
		}
	}
	return nil, nil
}

func (a *TierPermissionRuleAPI) setOverride(ctx context.Context, in *ProjectPermissionRuleOverrideInput, off bool) (*ProjectPermissionRuleOutput, error) {
	by, err := ruleActor(ctx, "change a project's permission rules")
	if err != nil {
		return nil, err
	}
	project, err := parseProjectID(in.ProjectID)
	if err != nil {
		return nil, err
	}
	var rid pgtype.UUID
	if err := rid.Scan(in.RuleID); err != nil || !rid.Valid {
		return nil, errNoSuchPermissionRule()
	}
	if _, err := a.store.GetProject(ctx, project); errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchProject()
	} else if err != nil {
		return nil, a.internal(ctx, "read project", err)
	}
	cur, err := a.viewRule(ctx, project, rid)
	if err != nil {
		return nil, err
	}
	if cur == nil || cur.Tier == MCPTierProject {
		return nil, errNoSuchPermissionRule()
	}
	changed := false
	err = a.store.inTx(ctx, func(tx tierRuleTx) error {
		changed = false
		var n int64
		var err error
		switch {
		case off && cur.Tier == MCPTierOrganization:
			n, err = tx.PutOrgPermissionRuleOverride(ctx, sqlc.PutOrgPermissionRuleOverrideParams{ProjectID: project, RuleID: rid, CreatedBy: by})
		case off:
			n, err = tx.PutInstallPermissionRuleOverride(ctx, sqlc.PutInstallPermissionRuleOverrideParams{ProjectID: project, RuleID: rid, CreatedBy: by})
		case cur.Tier == MCPTierOrganization:
			n, err = tx.DeleteOrgPermissionRuleOverride(ctx, sqlc.DeleteOrgPermissionRuleOverrideParams{ProjectID: project, RuleID: rid})
		default:
			n, err = tx.DeleteInstallPermissionRuleOverride(ctx, sqlc.DeleteInstallPermissionRuleOverrideParams{ProjectID: project, RuleID: rid})
		}
		if err != nil {
			return a.internal(ctx, "change the project's permission rule switch", err)
		}
		if n == 0 {
			return nil // already as asked: nothing changed and nothing is audited
		}
		changed = true
		action := "enable"
		if off {
			action = "disable"
		}
		id, err := newUUID()
		if err != nil {
			return a.internal(ctx, "mint audit id", err)
		}
		if err := tx.InsertProjectAuditEvent(ctx, sqlc.InsertProjectAuditEventParams{ID: id, ProjectID: project, Actor: by,
			Kind: permissionRuleAuditKind, Action: action, Subject: ruleAuditSubject(cur.ToolName, cur.RuleContent)}); err != nil {
			return a.internal(ctx, "write project audit event", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if changed && a.delivery != nil {
		// Switching a rule off takes it away from the project's sessions.
		a.delivery.ProjectRulesChanged(context.WithoutCancel(ctx), project, off)
	}
	fresh, err := a.viewRule(ctx, project, rid)
	if err != nil {
		return nil, err
	}
	if fresh == nil {
		return nil, errNoSuchPermissionRule()
	}
	a.log.Info("permission rule switch changed", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("project", uuidString(project)),
		zap.String("rule", in.RuleID), zap.Bool("switched_off", off), zap.String("by", by))
	out := &ProjectPermissionRuleOutput{}
	out.Body.Rule = viewRuleOut(*fresh)
	return out, nil
}

// viewRuleOut is a row of the project's list as the API shows it.
func viewRuleOut(r sqlc.ListProjectPermissionRuleViewRow) ProjectPermissionRule {
	out := tierRuleOut(r.ID, r.Tier, r.ToolName, r.RuleContent, r.CreatedBy, r.CreatedAt)
	out.SwitchedOff = r.SwitchedOff
	return out
}
