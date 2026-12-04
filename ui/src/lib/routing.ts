import { ApiError, type Me, type Organization, type Project } from '$lib/api';
import { sessionHref } from '$lib/sessions';

/**
 * Where a project lives in the UI (IMM-2185, epic decision 2): with one
 * organization at `/{project}/...`, with more than one at
 * `/{org}/{project}/...`, the organization part then required. Old
 * `/projects/{id}/...` links redirect to the current form.
 *
 * The form is the instance's, the same for every user: GET /api/v1/me says
 * whether the instance has more than one organization
 * (`multiple_organizations`), whichever of them the caller is in. A link in
 * the other form still resolves: with one organization `/{org}/{project}/...`
 * redirects to `/{project}/...`; with several, `/{project}/...` (a bookmark
 * from before the second organization) redirects to `/{org}/{project}/...`
 * when exactly one project the caller can read has that slug, and offers the
 * matches when several do.
 */

/**
 * The tabs of a session's bar (IMM-2412, IMM-2557), in the order they show: Chat, Files and Participants (IMM-2607). The Sessions page
 * links Chat and Participants in place (`/?session=<id>[&tab=participants]`, sessions.ts); Files links the project's page (projectFilesHref). `icon` is the
 * tab's SVG path data on a 24px grid (stroked, decorative). The old project page and its History tab are gone
 * (IMM-2554): its URLs redirect (resolvePath).
 */
/** The participants glyph (24px grid, stroked): the Participants tab's icon, and the mark of a shared session in every list (IMM-2713). */
export const PARTICIPANTS_ICON =
	'M16 20v-1.5a3.5 3.5 0 0 0-3.5-3.5h-5A3.5 3.5 0 0 0 4 18.5V20M10 12a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7zM20 20v-1.5a3.5 3.5 0 0 0-2.5-3.35M15.5 5.2a3.5 3.5 0 0 1 0 6.6';

export const PROJECT_TABS = [
	{ id: 'chat', label: 'Chat', icon: 'M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12z' },
	{ id: 'files', label: 'Files', icon: 'M3 6.5A1.5 1.5 0 0 1 4.5 5H9l2 2.5h8.5A1.5 1.5 0 0 1 21 9v9.5a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 18.5z' },
	{ id: 'participants', label: 'Participants', icon: PARTICIPANTS_ICON }
] as const;
export type ProjectPage = (typeof PROJECT_TABS)[number]['id'];

/** Whether project paths carry the organization: the instance has more than one (from /me). */
export function isMultiOrg(me: Pick<Me, 'multiple_organizations'> | null): boolean {
	return me?.multiple_organizations === true;
}

/**
 * Whether a slug is a personal organization's (IMM-2736): `u-` and random hex, the shape the
 * server mints (db.PersonalOrganizationSlugPrefix) and no page name can have.
 */
export function isPersonalOrgSlug(slug: string | undefined): boolean {
	return slug !== undefined && /^u-[0-9a-f]{12,36}$/.test(slug);
}

/** Whether an organization of the caller's is personal: the API's flag, else the slug's shape. */
function isPersonalOrg(o: Pick<Organization, 'slug'> & { personal?: boolean }): boolean {
	return o.personal === true || isPersonalOrgSlug(o.slug);
}

/**
 * Whether a project's path carries its organization (IMM-2736): always for a project of a personal
 * organization, because the instance count leaves personal organizations out, so a project there
 * would otherwise sit at `/{project}` beside the shared organization's own.
 */
export function usesOrgPath(project: Pick<Project, 'organization_slug'>, multiOrg: boolean): boolean {
	return multiOrg || isPersonalOrgSlug(project.organization_slug);
}

/** The UI path of a project's page. */
export function projectHref(
	project: Pick<Project, 'slug' | 'organization_slug'>,
	multiOrg: boolean,
	page: string = ''
): string {
	const base = usesOrgPath(project, multiOrg) ? `/${project.organization_slug}/${project.slug}` : `/${project.slug}`;
	return page === '' ? base : `${base}/${page}`;
}

/** The projects page's edit view of a project (IMM-2670): `?edit=` names it, as that page's own Edit button does. */
export function projectEditHref(project: Pick<Project, 'id'>): string {
	return `/projects?edit=${encodeURIComponent(project.id)}`;
}

/**
 * A project path's rest as one session under its old name (IMM-2401): the legacy
 * `conversations/{id}` (links saved before sessions were named session, IMM-2662),
 * the id as the router decoded it. Null for anything else. The old page's URL:
 * it redirects to the Sessions page (IMM-2554). Kept deliberately: bookmarks outlive renames.
 */
export function legacySessionOf(rest: readonly string[]): string | null {
	return rest.length === 2 && rest[0] === 'conversations' && rest[1] ? rest[1] : null;
}

/** A session's full view (IMM-2187), or one of its sub-agents' (agentID). */
export type ActivityTarget = { sessionID: string; agentID?: string };

/**
 * A project path's rest as a full view: `activity/{session}` or
 * `activity/{session}/agents/{agent}`, the ids as the router decoded them.
 * Null for anything else.
 */
export function activityOf(rest: readonly string[]): ActivityTarget | null {
	if (rest[0] !== 'activity' || !rest[1]) return null;
	if (rest.length === 2) return { sessionID: rest[1] };
	if (rest.length === 4 && rest[2] === 'agents' && rest[3]) return { sessionID: rest[1], agentID: rest[3] };
	return null;
}

/** The project page part of a full view's path, each id encoded when `encode` (an href) and as decoded otherwise (comparing with a path). */
function activityPage(t: ActivityTarget, encode: boolean): string {
	const e = encode ? encodeURIComponent : (s: string) => s;
	const page = `activity/${e(t.sessionID)}`;
	return t.agentID ? `${page}/agents/${e(t.agentID)}` : page;
}

/**
 * The UI path of a session's full view, or a sub-agent's: under its project,
 * `/{project}/activity/{session}[/agents/{agent}]`, with the organization
 * first when the instance has several.
 */
export function activityHref(
	project: Pick<Project, 'slug' | 'organization_slug'>,
	multiOrg: boolean,
	target: ActivityTarget
): string {
	return projectHref(project, multiOrg, activityPage(target, true));
}

/**
 * The full view a path names when it is under `project`'s own path in the
 * form in use, else null: the full view page switches agents in place for
 * such a path rather than resolving the project again.
 */
export function activityUnder(
	segments: readonly string[],
	project: Pick<Project, 'slug' | 'organization_slug'>,
	multiOrg: boolean
): ActivityTarget | null {
	const prefix = usesOrgPath(project, multiOrg) ? [project.organization_slug, project.slug] : [project.slug];
	if (prefix.some((s, i) => segments[i] !== s)) return null;
	return activityOf(segments.slice(prefix.length));
}

/** The UI path of an organization's page. */
export function organizationHref(org: Pick<Organization, 'slug'>): string {
	return `/orgs/${org.slug}`;
}

/** The UI path of an organization's providers (IMM-2243). */
export function organizationProvidersHref(org: Pick<Organization, 'slug'>): string {
	return `${organizationHref(org)}/providers`;
}

/** What a path names. */
export type Resolution =
	| { kind: 'activity'; project: Project; target: ActivityTarget }
	| { kind: 'redirect'; to: string }
	| { kind: 'not-found'; candidates: Project[] };

/** The calls the resolver needs, injected so it is tested without a server. */
export type ResolverDeps = {
	/** GET /api/v1/projects/{ref}, the slug resolved in `organization` when given. */
	getProject: (ref: string, organization?: string) => Promise<Project>;
	/** GET /api/v1/projects: every project the caller can read. */
	listProjects: () => Promise<Project[]>;
};

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** A project, or null when the API says there is none the caller can read (404 or 403). */
async function find(deps: ResolverDeps, ref: string, organization?: string): Promise<Project | null> {
	try {
		return await deps.getProject(ref, organization);
	} catch (e) {
		if (e instanceof ApiError && (e.status === 404 || e.status === 403)) return null;
		throw e;
	}
}

/**
 * Land on a project path (IMM-2554: the old project page is gone, so every path it served redirects):
 *
 * - `activity/{session}[/agents/{agent}]`: the full view, at its canonical path;
 * - `conversations/{id}`: the Sessions page with that session, `/?session={id}`;
 * - the project's own path, `files`, `history` and the old `conversations` list: the project's page (IMM-2779). A Files link names no session (the folder was the page's own);
 * - anything else: not found.
 */
function land(project: Project, rest: string[], multiOrg: boolean, path: string): Resolution {
	const target = activityOf(rest);
	if (target) {
		// Compared decoded, as the path is; the redirect is an href, encoded.
		if (projectHref(project, multiOrg, activityPage(target, false)) === path) return { kind: 'activity', project, target };
		return { kind: 'redirect', to: activityHref(project, multiOrg, target) };
	}
	const sessionID = legacySessionOf(rest);
	if (sessionID) return { kind: 'redirect', to: sessionHref(sessionID) };
	const moved = rest.length === 0 || (rest.length === 1 && ['files', 'history', 'conversations'].includes(rest[0]));
	if (moved) return { kind: 'redirect', to: projectPageHref(project) };
	return { kind: 'not-found', candidates: [] };
}

/**
 * Resolve a path's segments (already split, without empty ones). `multiOrg`
 * is the instance's (isMultiOrg); `organizations` are the caller's (GET
 * /api/v1/orgs), for reading an organization slug in the path. Errors other
 * than 403 and 404 are thrown for the page to show.
 */
export async function resolvePath(
	segments: string[],
	context: { multiOrg: boolean; organizations: readonly Organization[] },
	deps: ResolverDeps
): Promise<Resolution> {
	const { multiOrg, organizations } = context;
	const notFound: Resolution = { kind: 'not-found', candidates: [] };
	const path = '/' + segments.join('/');
	if (segments.length === 0) return notFound;

	// An old link: /projects/{id}/... The id works in any organization.
	if (segments[0] === 'projects' && segments.length >= 2 && UUID.test(segments[1])) {
		const p = await find(deps, segments[1]);
		return p ? land(p, segments.slice(2), multiOrg, path) : notFound;
	}

	const orgNamed = (ref: string) => organizations.find((o) => o.slug === ref || o.id === ref);

	if (multiOrg) {
		const org = orgNamed(segments[0]);
		if (org) {
			if (segments.length === 1) return { kind: 'redirect', to: organizationHref(org) };
			const p = await find(deps, segments[1], org.slug);
			const r = p ? land(p, segments.slice(2), multiOrg, path) : notFound;
			// An organization slug can also be a project's: a bookmark from
			// before the second organization, /{project}/conversations, whose
			// project shares its slug with an organization. So a path that is
			// no project of the organization is read as a short link too.
			if (r.kind !== 'not-found') return r;
		}
		// A single-organization link, /{project}/...: unambiguous only if one
		// project the caller can read has that slug.
		const matches = (await deps.listProjects()).filter((p) => p.slug === segments[0]);
		if (matches.length === 1) return land(matches[0], segments.slice(1), multiOrg, path);
		return { kind: 'not-found', candidates: matches };
	}

	// A personal organization's own path, /{u-slug}/{project}/...: the instance count leaves it out (IMM-2736).
	const personal = organizations.find((o) => isPersonalOrg(o) && o.slug === segments[0]);
	if (personal) {
		if (segments.length === 1) return { kind: 'redirect', to: organizationHref(personal) };
		const q = await find(deps, segments[1], personal.slug);
		if (q) return land(q, segments.slice(2), multiOrg, path);
	}

	// One organization in the instance: the caller's, if it is in it at all. A personal one is not
	// the instance's organization.
	const only = organizations.find((o) => !isPersonalOrg(o));
	const p = await find(deps, segments[0], only?.slug);
	if (p) {
		const r = land(p, segments.slice(1), multiOrg, path);
		// A project may share the organization's slug: then /{org}/{project}/...
		// is no page of that project, and is read as the long form below.
		if (r.kind !== 'not-found') return r;
	}
	// A multi-organization link for the caller's one organization: /{org}/{project}/...
	if (only && orgNamed(segments[0])) {
		if (segments.length === 1) return { kind: 'redirect', to: organizationHref(only) };
		const q = await find(deps, segments[1], only.slug);
		if (q) return land(q, segments.slice(2), multiOrg, path);
	}
	return notFound;
}

/**
 * The UI path of a project's page (IMM-2779): `/projects/<slug>`, whose Sessions tab lists every session of the
 * project, active and closed (IMM-2553). By slug, which is unique within an organization, so the page resolves it in
 * the selected organization (resolveProjectSlug). The old `/projects/{id}` and `/projects/{id}/sessions` redirect here.
 */
export function projectPageHref(project: Pick<Project, 'slug'> & { organization_slug?: string }): string {
	const base = `/projects/${encodeURIComponent(project.slug)}`;
	return project.organization_slug ? `${base}?${ORG_PARAM}=${encodeURIComponent(project.organization_slug)}` : base;
}

/**
 * The query parameter that names a project's organization in a generated link (IMM-2779). Slugs are unique only
 * within an organization (every personal organization has a `general`), so a link to a project of another organization
 * carries it: the page selects it when it is one of the caller's. A link without it resolves in the selected one.
 */
export const ORG_PARAM = 'org';

/**
 * THE link to a folder or a file of a project (IMM-2779): `/projects/<slug>?tab=files&path=<folder>&file=<path>`,
 * then `&org=<organization slug>` when the caller knows it. Breadcrumbs, the viewer, Copy link, the log's attachments
 * and the links agents write all use it, and no link to a file names a session. `file` is the file's path from the
 * project's root; `path` is its folder (`path` alone is a folder). Both are left out when empty.
 */
export function projectFilesHref(
	project: Pick<Project, 'slug'> & { organization_slug?: string },
	at: { path?: string; file?: string } = {}
): string {
	let h = `/projects/${encodeURIComponent(project.slug)}?tab=files`;
	if (at.path) h += `&path=${encodeURIComponent(at.path)}`;
	if (at.file) h += `&file=${encodeURIComponent(at.file)}`;
	if (project.organization_slug) h += `&${ORG_PARAM}=${encodeURIComponent(project.organization_slug)}`;
	return h;
}

/**
 * A project's Workflows tab (IMM-3036): `/projects/<slug>?tab=workflows`, and `&run=<id>` for one run's view,
 * then `&org=<organization slug>` when the caller knows it.
 */
export function projectWorkflowsHref(project: Pick<Project, 'slug'> & { organization_slug?: string }, at: { run?: string } = {}): string {
	let h = `/projects/${encodeURIComponent(project.slug)}?tab=workflows`;
	if (at.run) h += `&run=${encodeURIComponent(at.run)}`;
	if (project.organization_slug) h += `&${ORG_PARAM}=${encodeURIComponent(project.organization_slug)}`;
	return h;
}

/** What a slug names, read from the caller's projects (resolveProjectSlug). */
export type SlugResolution =
	| { kind: 'found'; project: Project }
	/** No project of the selected organization has the slug, but exactly one project elsewhere does: the page switches to its organization. */
	| { kind: 'switch'; project: Project }
	| { kind: 'not-found' };

/**
 * Resolve a project page's slug (IMM-2779). Slugs are unique per organization, so the selected organization's project
 * wins. With none there, exactly one project of another organization the caller can read is that page's, and the page
 * switches to its organization; several or none is not found. With no organization selected the same one-match rule
 * applies to all of them.
 */
export function resolveProjectSlug(projects: readonly Project[], slug: string, selectedOrganizationID: string | null): SlugResolution {
	const named = projects.filter((p) => p.slug === slug);
	const mine = selectedOrganizationID === null ? [] : named.filter((p) => p.organization_id === selectedOrganizationID);
	if (mine.length > 0) return { kind: 'found', project: mine[0] };
	if (named.length === 1) return { kind: selectedOrganizationID === null ? 'found' : 'switch', project: named[0] };
	return { kind: 'not-found' };
}

/** Whether a path segment is a project id (an old link), not a slug. */
export function isProjectID(segment: string): boolean {
	return UUID.test(segment);
}
