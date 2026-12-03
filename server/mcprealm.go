package server

import (
	"net/url"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A realm is whose registry a server belongs to (IMM-2742, plan item 4b of
// docs/personal-organization.md): a project's, an organization's, the
// installation's or, since IMM-2746, one user's own. A personal realm is
// reached only by its owner: no project or role reaches it, and the sign-in
// routes of a personal server use the same code as the shared tiers with this
// realm.
//
// The registry routes and the OAuth routes both take one, so a server is only
// ever found, changed, connected or removed through the realm its row is in:
// a server id of another realm is 404, whatever the caller may do in this one.
type mcpRealm struct {
	tier    string
	project pgtype.UUID // set for the project tier
	org     pgtype.UUID // set for the organization tier
	user    string      // the owner's subject, set for the personal tier
}

func projectMCPRealm(project pgtype.UUID) mcpRealm {
	return mcpRealm{tier: MCPTierProject, project: project}
}

func organizationMCPRealm(org pgtype.UUID) mcpRealm {
	return mcpRealm{tier: MCPTierOrganization, org: org}
}

func installMCPRealm() mcpRealm { return mcpRealm{tier: MCPTierInstall} }

// personalMCPRealm is the realm of user's own servers.
func personalMCPRealm(user string) mcpRealm { return mcpRealm{tier: MCPTierPersonal, user: user} }

// ownerUser is the row's owner_user_id the realm's queries match: set for the
// personal tier, NULL for the others.
func (r mcpRealm) ownerUser() pgtype.Text {
	if r.tier == MCPTierPersonal {
		return ownerText(r.user)
	}
	return pgtype.Text{}
}

// owner is the id the realm's logs name: the project, the organization, or
// nothing for the install and personal tiers (a personal sign-in logs its
// user as "by").
func (r mcpRealm) owner() pgtype.UUID {
	switch r.tier {
	case MCPTierProject:
		return r.project
	case MCPTierOrganization:
		return r.org
	}
	return pgtype.UUID{}
}

func (r mcpRealm) logFields() []zap.Field {
	return []zap.Field{zap.String("tier", r.tier), zap.String("owner", uuidString(r.owner()))}
}

// state is the realm in a pending sign-in's record. The project tier keeps
// the "project" key it always had, and a record with no "tier" is a project's.
func (r mcpRealm) state() map[string]string {
	m := map[string]string{"tier": r.tier}
	switch r.tier {
	case MCPTierProject:
		m["project"] = uuidString(r.project)
	case MCPTierOrganization:
		m["organization"] = uuidString(r.org)
	}
	return m
}

// mcpRealmOfState is the realm a pending sign-in's record names, and false
// when the record names one that does not parse.
func mcpRealmOfState(rec map[string]string) (mcpRealm, bool) {
	switch rec["tier"] {
	case "", MCPTierProject:
		p, err := parseProjectID(rec["project"])
		return projectMCPRealm(p), err == nil
	case MCPTierOrganization:
		o, err := parseUUID(rec["organization"])
		return organizationMCPRealm(o), err == nil && o.Valid
	case MCPTierInstall:
		return installMCPRealm(), true
	case MCPTierPersonal:
		// The state's user is the caller, checked by the routes before the
		// realm is used (Callback, finishLoopback).
		return personalMCPRealm(rec["user"]), rec["user"] != ""
	}
	return mcpRealm{}, false
}

// inState reports whether rec was started for this realm.
func (r mcpRealm) inState(rec map[string]string) bool {
	got, ok := mcpRealmOfState(rec)
	return ok && got == r
}

// personalSettingsURL is where a personal server's web sign-in ends: the
// outcome as mcp_result (connected or error) with mcp_server the server's
// name and mcp_error one of the fixed reasons, on the account page
// (IMM-2750), which shows it and drops it from the address.
func personalSettingsURL(name, outcome, reason string) string {
	q := url.Values{}
	if name != "" {
		q.Set("mcp_server", name)
	}
	q.Set("mcp_result", outcome)
	if reason != "" {
		q.Set("mcp_error", reason)
	}
	return "/account?" + q.Encode()
}

// settingsURL is where a finished sign-in sends the browser: the edit page of
// the project's MCP tab, the organization's page on its MCP tab, or the Admin
// page's. A realm that is not known (a state that did not parse) goes to the
// project page with no project, as it always did.
func (r mcpRealm) settingsURL(name, outcome, reason string) string {
	switch r.tier {
	case MCPTierPersonal:
		return personalSettingsURL(name, outcome, reason)
	case MCPTierOrganization, MCPTierInstall:
		q := url.Values{"tab": {"mcp"}}
		if name != "" {
			q.Set("mcp_server", name)
		}
		q.Set("mcp_result", outcome)
		if reason != "" {
			q.Set("mcp_error", reason)
		}
		if r.tier == MCPTierInstall {
			return "/admin?" + q.Encode()
		}
		return "/orgs/" + uuidString(r.org) + "?" + q.Encode()
	}
	return mcpSettingsURL(uuidString(r.project), name, outcome, reason)
}

// permission is the one a sign-in needs, in the realm: Patch on the tier's
// own resource (a connection changes what the server does). The personal tier
// has none: it is the owner's by subject, see mayPatch.
func (r mcpRealm) permission() Permission {
	switch r.tier {
	case MCPTierOrganization:
		return Permission{Resource: OrganizationMCPServers, Verb: Patch}
	case MCPTierInstall:
		return Permission{Resource: InstallMCPServers, Verb: Patch}
	}
	return Permission{Resource: ProjectMCPServers, Verb: Patch}
}

// mcpTierOf is the tier a stored row is in.
func mcpTierOf(s sqlc.ProjectMcpServer) string {
	switch {
	case s.ProjectID.Valid:
		return MCPTierProject
	case s.OrganizationID.Valid:
		return MCPTierOrganization
	case s.OwnerUserID.Valid:
		return MCPTierPersonal
	}
	return MCPTierInstall
}
