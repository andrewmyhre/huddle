import type { Me, Organization } from '$lib/api';
import { canManageOrganizationTokens, organizationAccess, providerAccess } from '$lib/api';
import { organizationHref } from '$lib/routing';

export type OrgTabKey = 'details' | 'projects' | 'providers' | 'instructions' | 'email' | 'mcp' | 'skills' | 'profiles' | 'integrations' | 'workflows' | 'permissions' | 'tokens' | 'access' | 'invitations';

export type OrgTab = { key: OrgTabKey; label: string; href: string };

/** The path segment under /orgs/{org} that each tab lives at ('' is Details). */
const SEGMENT: Record<OrgTabKey, string> = {
	details: '',
	projects: 'projects',
	providers: 'providers',
	instructions: 'instructions',
	email: 'email',
	mcp: 'mcp-servers',
	skills: 'skills',
	profiles: 'profiles',
	integrations: 'integrations',
	workflows: 'workflows',
	permissions: 'permissions',
	tokens: 'tokens',
	access: 'access',
	invitations: 'invitations'
};

/**
 * The tabs this caller can use, in order. Details and Projects are for
 * everyone who can see the organization; Providers needs Providers: Read
 * there, Instructions needs Organizations: Patch (the permission that
 * renames the organization), and Roles and Access and Invitations need RoleBindings: Read, the
 * same gates the sections had before they were tabs. /me only decides what
 * to show: the API decides.
 */
export function orgTabs(org: Pick<Organization, 'id' | 'slug'>, me: Me | null): OrgTab[] {
	const base = organizationHref(org);
	const href = (k: OrgTabKey) => (SEGMENT[k] ? `${base}/${SEGMENT[k]}` : base);
	const tabs: OrgTab[] = [
		{ key: 'details', label: 'Details', href: href('details') },
		{ key: 'projects', label: 'Projects', href: href('projects') }
	];
	if (providerAccess(me).canRead(org.id)) tabs.push({ key: 'providers', label: 'Providers', href: href('providers') });
	if (organizationAccess(me).canRename(org.id)) tabs.push({ key: 'instructions', label: 'Instructions', href: href('instructions') });
	// The Email tab needs OrganizationIntegrations: Read, held by the same roles as
	// Organizations: Patch (a test in index.test.ts pins that).
	if (organizationAccess(me).canRename(org.id)) tabs.push({ key: 'email', label: 'Email', href: href('email') });
	// The MCP servers tab needs OrganizationMCPServers: Read (IMM-2745), held by the same roles as Organizations: Patch.
	if (organizationAccess(me).canManageMcp(org.id)) tabs.push({ key: 'mcp', label: 'MCP servers', href: href('mcp') });
	// The Skills tab needs OrganizationSkills: Read (IMM-2880), held by the same roles as Organizations: Patch.
	if (organizationAccess(me).canManageSkills(org.id)) tabs.push({ key: 'skills', label: 'Skills', href: href('skills') });
	// The Profiles tab needs OrganizationProfiles: Read (IMM-2894), held by the same roles as OrganizationSkills.
	if (organizationAccess(me).canManageProfiles(org.id)) tabs.push({ key: 'profiles', label: 'Profiles', href: href('profiles') });
	// The Integrations tab needs OrganizationIntegrations: Read (IMM-2999), held by the same roles as Organizations: Patch.
	if (organizationAccess(me).canManageIntegrations(org.id)) tabs.push({ key: 'integrations', label: 'Integrations', href: href('integrations') });
	// The Workflows tab needs Workflows: Read in the organization (IMM-2028): the Workflow Manager, the Owner and the Organization Manager and Admin, which read but do not write.
	if (organizationAccess(me).canReadWorkflows(org.id)) tabs.push({ key: 'workflows', label: 'Workflows', href: href('workflows') });
	// The Permissions tab needs OrganizationPermissionRules: Read (IMM-2908), held by an Organization Admin and so an Owner.
	if (organizationAccess(me).canManagePermissionRules(org.id)) tabs.push({ key: 'permissions', label: 'Permissions', href: href('permissions') });
	// The Tokens tab needs Organizations: Patch, the permission the token routes check (IMM-2843).
	if (canManageOrganizationTokens(me, org.id)) tabs.push({ key: 'tokens', label: 'Tokens', href: href('tokens') });
	if (organizationAccess(me).canManageBindings(org.id)) {
		tabs.push({ key: 'access', label: 'Roles and Access', href: href('access') });
		tabs.push({ key: 'invitations', label: 'Invitations', href: href('invitations') });
	}
	return tabs;
}

/**
 * The tab a pathname names: the first segment after /orgs/{org}, whatever
 * {org} is (a slug or an id), else Details. An unknown segment selects
 * nothing (null).
 */
export function currentOrgTab(pathname: string): OrgTabKey | null {
	const rest = pathname.split('/').filter(Boolean).slice(2)[0] ?? '';
	const hit = (Object.keys(SEGMENT) as OrgTabKey[]).find((k) => SEGMENT[k] === rest);
	return hit ?? null;
}
