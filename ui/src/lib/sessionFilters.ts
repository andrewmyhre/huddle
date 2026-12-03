import { CHIPS, LIVE_CHIPS, UPDATED_WINDOWS, passesChips, resolveRef, sessionLabel, updatedWithin, type Chip } from '$lib/activity';
import { filtersFromTuples, tuplesFromFilters, type Tuple } from '$lib/activityTuples';
import { SESSION_SORTS, type SessionSort } from '$lib/sessionSort';
import type { DashboardSession } from '$lib/sessions';

/**
 * The sessions pane's search and filters (IMM-2943, step F of IMM-2937). They live in the page's URL, so a filtered
 * view can be linked and Back steps through the changes. The filters are the old Sessions page's (IMM-2156, IMM-2785:
 * state, organization, project, model, updated), with the same query names, so an old link or the admin's
 * "Sessions of <org>" link keeps its meaning; the one exception is the project, whose name `project` is the New
 * session form's preselect on this page (`/?new=1&project=<id>`), so the project filter is `in`.
 *
 * Where each filter is applied (IMM-2947, step H). The scope, the state (stopped history included, paged) and the
 * updated window are the SERVER's: they change what the pane's own list reads (sessionsPaneList.svelte.ts), because
 * history is too large to hold. The organization, project and model are sent to the server too. The search is the
 * browser's, over the rows read, as are the states only the live view knows (waiting, lost, stopping), which the server
 * stores as running or idle. Every filter is also checked here over the rows held, so a change shows at once rather than
 * at the next answer.
 *
 * `scope` is `all` for "Everyone I can see" and absent for Mine (the default): the old page's team view, back.
 */
export const FILTER_QUERY = {
	search: 'q',
	state: 'state',
	org: 'organization',
	project: 'in',
	model: 'model',
	updated: 'updated',
	sort: 'sort',
	scope: 'scope'
} as const;

/** Whose sessions the pane lists: the caller's own, or every one the caller may read (the old page's team view). */
export type ListScope = 'mine' | 'all';

export type ListFilters = {
	/** What the user typed in the search box, as typed (matching trims and ignores case). */
	search: string;
	/** The states shown, or null for no state filter (every listed session, failed ones included). */
	state: Set<Chip> | null;
	/** An organization id or slug; empty for any. */
	org: string;
	/** A project id or slug; empty for any. */
	project: string;
	model: string;
	/** One of UPDATED_WINDOWS' values; empty for any. */
	updated: string;
	/** The sort named by the URL, or null to use the viewer's remembered one. */
	sort: SessionSort | null;
	/** Mine, the default, or `all` for everyone the caller may read (IMM-2947). */
	scope: ListScope;
};

const isChip = (v: string): v is Chip => (CHIPS as readonly string[]).includes(v);

/** The filters a URL's query asks for. Anything unknown (a state, a window, a sort) is dropped, as the old page did. */
export function parseListFilters(q: URLSearchParams): ListFilters {
	const named = (q.get(FILTER_QUERY.state) ?? '')
		.split(',')
		.map((c) => c.trim())
		.filter((c) => c !== '');
	const known = named.filter(isChip);
	// Present and empty is "no state"; naming only states the page does not know is an old or mistyped link, so no filter.
	const state = !q.has(FILTER_QUERY.state) || (named.length > 0 && known.length === 0) ? null : new Set(known);
	const updated = q.get(FILTER_QUERY.updated) ?? '';
	const sort = q.get(FILTER_QUERY.sort) ?? '';
	return {
		search: q.get(FILTER_QUERY.search) ?? '',
		state,
		org: q.get(FILTER_QUERY.org) ?? '',
		project: q.get(FILTER_QUERY.project) ?? '',
		model: q.get(FILTER_QUERY.model) ?? '',
		updated: UPDATED_WINDOWS.some((w) => w.value === updated) ? updated : '',
		sort: (SESSION_SORTS as readonly string[]).includes(sort) ? (sort as SessionSort) : null,
		scope: q.get(FILTER_QUERY.scope) === 'all' ? 'all' : 'mine'
	};
}

/**
 * The URL after `change`: the query with the filter params replaced and every other param (the selected session, its
 * tab, `new`) left as it was. A state set is always written when there is one, even the live states, because here
 * an absent state is "no filter" and not the old page's default of live.
 */
export function withListFilters(url: URL, current: ListFilters, change: Partial<ListFilters>): string {
	const f = { ...current, ...change };
	const q = new URLSearchParams(url.search);
	for (const k of Object.values(FILTER_QUERY)) q.delete(k);
	if (f.search.trim() !== '') q.set(FILTER_QUERY.search, f.search);
	if (f.state) q.set(FILTER_QUERY.state, CHIPS.filter((c) => f.state!.has(c)).join(','));
	if (f.org) q.set(FILTER_QUERY.org, f.org);
	if (f.project) q.set(FILTER_QUERY.project, f.project);
	if (f.model) q.set(FILTER_QUERY.model, f.model);
	if (f.updated) q.set(FILTER_QUERY.updated, f.updated);
	if (f.sort) q.set(FILTER_QUERY.sort, f.sort);
	if (f.scope === 'all') q.set(FILTER_QUERY.scope, 'all');
	const s = q.toString();
	return `${url.pathname}${s ? `?${s}` : ''}`;
}

/**
 * `href` with the search, filter and sort parameters of `from` added: opening a session from the list, or the page
 * choosing one, keeps the view the viewer set up, so the list does not reset when a row is clicked.
 */
export function withFilterParams(href: string, from: URLSearchParams): string {
	const at = href.indexOf('?');
	const path = at < 0 ? href : href.slice(0, at);
	const q = new URLSearchParams(at < 0 ? '' : href.slice(at + 1));
	for (const k of Object.values(FILTER_QUERY)) if (from.has(k) && !q.has(k)) q.set(k, from.get(k) ?? '');
	const s = q.toString();
	return s ? `${path}?${s}` : path;
}

/** The filter panel's tuples: one per filter in force (none for no filters; the search box is not a filter). */
export function tuplesOf(f: ListFilters): Tuple[] {
	const all = tuplesFromFilters({ chips: f.state ?? new Set(LIVE_CHIPS), orgID: f.org, projectID: f.project, model: f.model, updated: f.updated });
	return f.state ? all : all.filter((t) => t.field !== 'state');
}

/** The filters the panel's tuples mean, to put in the URL. No state tuple is no state filter. */
export function changeOf(tuples: readonly Tuple[]): Pick<ListFilters, 'state' | 'org' | 'project' | 'model' | 'updated'> {
	const f = filtersFromTuples(tuples);
	return { state: tuples.some((t) => t.field === 'state') ? f.chips : null, org: f.orgID, project: f.projectID, model: f.model, updated: f.updated };
}

/** How many filters are in force: the number the filter button shows. The scope counts when it is not the default. */
export const activeCount = (f: ListFilters): number => tuplesOf(f).length + (f.scope === 'all' ? 1 : 0);

/** What the search matches against: the name and the details a row can show, whether or not the row shows them. */
const haystack = (s: DashboardSession) => `${s.title || 'Untitled'}\n${s.organization.name}\n${s.project.name}\n${sessionLabel(s).model}`.toLocaleLowerCase();

/** A session matches a search when every word of it is somewhere in the name or details. */
export function matchesSearch(s: DashboardSession, search: string): boolean {
	const words = search.toLocaleLowerCase().split(/\s+/).filter((w) => w !== '');
	if (words.length === 0) return true;
	const text = haystack(s);
	return words.every((w) => text.includes(w));
}

/** Whether a session is in the organization or project a filter names (an id, or the slug a link may carry). */
const named = (ref: { id: string; slug: string }, value: string) => ref.id === value || ref.slug === value;

/** Whether a session passes the search and the filters (the scope is the server's: the rows read are already of it). */
export function passes(s: DashboardSession, f: ListFilters, now: number): boolean {
	return (
		matchesSearch(s, f.search) &&
		(!f.state || passesChips(s, f.state)) &&
		(!f.org || named(s.organization, f.org)) &&
		(!f.project || named(s.project, f.project)) &&
		(!f.model || s.model === f.model) &&
		updatedWithin(s.updated_at, f.updated, now)
	);
}

/** The rows the search and filters let through, in the order given. */
export function filterRows(rows: readonly DashboardSession[], f: ListFilters, now: number = Date.now()): DashboardSession[] {
	return rows.filter((s) => passes(s, f, now));
}

export type OrgChoice = { id: string; name: string; slug: string };
export type ProjectChoice = { id: string; name: string; slug: string; orgID: string; orgName: string };

/**
 * What the panel offers for organization, project and model: the lists the page has (the organizations and projects
 * the caller may read) and whatever the listed sessions name, so a choice with no session yet is still offered.
 */
export function filterChoices(
	rows: readonly DashboardSession[],
	orgs: readonly OrgChoice[],
	projects: readonly { id: string; name: string; slug: string; organization_id: string; organization_slug: string }[]
): { orgs: OrgChoice[]; projects: ProjectChoice[]; models: string[] } {
	const o = new Map<string, OrgChoice>(orgs.map((x) => [x.id, { id: x.id, name: x.name, slug: x.slug }]));
	const p = new Map<string, ProjectChoice>();
	const models = new Set<string>();
	for (const r of rows) {
		if (!o.has(r.organization.id)) o.set(r.organization.id, { id: r.organization.id, name: r.organization.name, slug: r.organization.slug });
		if (r.model) models.add(r.model);
	}
	for (const x of projects) p.set(x.id, { id: x.id, name: x.name, slug: x.slug, orgID: x.organization_id, orgName: o.get(x.organization_id)?.name ?? x.organization_slug });
	for (const r of rows) if (!p.has(r.project.id)) p.set(r.project.id, { id: r.project.id, name: r.project.name, slug: r.project.slug, orgID: r.organization.id, orgName: r.organization.name });
	const byName = <T extends { name: string }>(a: T, b: T) => a.name.localeCompare(b.name);
	return { orgs: [...o.values()].sort(byName), projects: [...p.values()].sort(byName), models: [...models].sort() };
}

/** What the pane asks the server for, from the filters the address carries and the lists the page has loaded. */
export type ListRefs = {
	/** The organization id to send, or '' for none. */
	orgID: string;
	/** The project id to send, or '' for none. */
	projectID: string;
	/** A slug is still being looked up: the list holds rather than reading every project's sessions as the filtered ones. */
	pending: boolean;
	/** The filters to drop because nothing they name exists, or null. */
	drop: Partial<Pick<ListFilters, 'org' | 'project'>> | null;
	/** Why they were dropped, for the notice above the list; '' when nothing was. */
	notice: string;
};

/**
 * The organization and project a link names, by id or slug (IMM-2947, from the old page's lookup): the listing takes
 * only ids, so a slug is looked up in the organizations and projects the page loaded (the ones the caller may read).
 * A slug nothing is called is dropped with a notice, "no such organization", as the old page said it; one project slug
 * in several organizations needs the organization too. A project is looked up within the organization when there is one.
 */
export function resolveListRefs(
	f: Pick<ListFilters, 'org' | 'project'>,
	orgs: readonly { id: string; slug: string }[],
	projects: readonly { id: string; slug: string; organization_id: string }[],
	loaded: boolean
): ListRefs {
	const org = resolveRef(f.org, orgs, loaded);
	const orgID = org.state === 'ok' ? org.id : '';
	const project = resolveRef(f.project, orgID ? projects.filter((p) => p.organization_id === orgID) : projects, loaded);
	const drop: NonNullable<ListRefs['drop']> = {};
	const why: string[] = [];
	if (org.state === 'unknown') (drop.org = ''), why.push(`There is no organization "${f.org}" you can see`);
	if (org.state === 'ambiguous') (drop.org = ''), why.push(`More than one organization is called "${f.org}"; choose one by its id`);
	if (project.state === 'unknown') (drop.project = ''), why.push(`There is no project "${f.project}" you can see`);
	if (project.state === 'ambiguous') (drop.project = ''), why.push(`More than one organization has a project "${f.project}"; choose the organization too`);
	return {
		orgID,
		projectID: project.state === 'ok' ? project.id : '',
		pending: org.state === 'pending' || project.state === 'pending',
		drop: why.length > 0 ? drop : null,
		notice: why.length > 0 ? `${why.join('. ')}, so that filter was dropped.` : ''
	};
}
