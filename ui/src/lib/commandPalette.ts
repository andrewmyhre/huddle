import type { SideMenuItem } from '@andrewmyhre/web-base-ui';
import type { Organization, Project } from '$lib/api';
import { orgLabel } from '$lib/orgLabel';
import { organizationHref, projectPageHref } from '$lib/routing';
import { SESSION_STATE_GLYPHS, SESSION_STATE_LABELS, sessionHref, sessionState, type DashboardSession, type SessionState } from '$lib/sessions';

/**
 * The "Go to" palette's model (IMM-2800, docs/design/nav-review.md B1): one list of everywhere the person can go,
 * filtered by what they type or dictate. Kept out of the component so ordering, filtering and the shortcut are each
 * tested on their own.
 *
 * Order, with nothing typed: the most recent session first, then the sessions of every organization newest first, then
 * projects, organizations and pages. A typed query keeps the groups in that order and puts the rows whose own name matches
 * ahead of the rows only their context (project, organization, state) matches.
 */
export type PaletteKind = 'session' | 'project' | 'org' | 'page';

export type PaletteEntry = {
	/** Unique in the list: the kind and the thing's id (or href for a page). */
	key: string;
	kind: PaletteKind;
	label: string;
	/** Where it is: a session's project and organization, a project's organization. Matched by the filter too. */
	detail: string;
	href: string;
	/** The organization choosing the row selects, when the row belongs to one. */
	organizationID?: string;
	/** A session's state, for its glyph and text. */
	state?: SessionState;
	/** The first row with nothing typed: the most recently updated session. */
	recent?: boolean;
};

export const KIND_LABELS: Record<PaletteKind, string> = { session: 'Session', project: 'Project', org: 'Organization', page: 'Page' };
/** The most rows the palette draws. */
export const MAX_ROWS = 50;
const KIND_ORDER: PaletteKind[] = ['session', 'project', 'org', 'page'];

export type PaletteInput = {
	sessions: readonly DashboardSession[];
	projects: readonly Project[];
	organizations: readonly Organization[];
	/** The pages (goToPages in goToPages.ts): sections and their menu items. */
	pages: readonly SideMenuItem[];
	userID: string | null;
	ownerName: (subject: string) => string;
};

const time = (iso: string) => {
	const t = Date.parse(iso);
	return Number.isNaN(t) ? 0 : t;
};
const byName = (a: string, b: string) => a.localeCompare(b, undefined, { sensitivity: 'base' });

/** Every place the person can go, in the palette's order with nothing typed. */
export function buildEntries(input: PaletteInput): PaletteEntry[] {
	const { organizations, userID, ownerName } = input;
	const several = organizations.length > 1;
	const orgName = (id: string, fallback: string) => {
		const o = organizations.find((x) => x.id === id);
		return o ? orgLabel(o, userID, ownerName) : fallback;
	};
	const sessions = [...input.sessions].sort((a, b) => time(b.updated_at) - time(a.updated_at) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
	const sessionRows: PaletteEntry[] = sessions.map((s) => {
		const state = sessionState(s);
		return {
			key: `session:${s.id}`,
			kind: 'session',
			label: s.title || 'Untitled',
			detail: several ? `${s.project.name} · ${orgName(s.organization.id, s.organization.name)}` : s.project.name,
			href: sessionHref(s.id),
			organizationID: s.organization.id,
			state
		};
	});
	if (sessionRows.length > 0) sessionRows[0].recent = true;
	const projects: PaletteEntry[] = [...input.projects]
		.sort((a, b) => byName(a.name, b.name) || byName(a.slug, b.slug))
		.map((p) => ({
			key: `project:${p.id}`,
			kind: 'project',
			label: p.name,
			detail: several ? orgName(p.organization_id, p.organization_slug) : '',
			href: projectPageHref(p),
			organizationID: p.organization_id
		}));
	const orgs: PaletteEntry[] = [...organizations]
		.map((o) => ({ o, name: orgLabel(o, userID, ownerName) }))
		.sort((a, b) => byName(a.name, b.name))
		.map(({ o, name }) => ({ key: `org:${o.id}`, kind: 'org', label: name, detail: '', href: organizationHref(o), organizationID: o.id }));
	const pages: PaletteEntry[] = input.pages
		.filter((p) => p.visible !== false)
		.map((p) => ({ key: `page:${p.href}`, kind: 'page', label: p.label, detail: p.group ?? '', href: p.href }));
	return [...sessionRows, ...projects, ...orgs, ...pages];
}

const norm = (s: string) => s.toLowerCase();

/**
 * The entries the query keeps: every whitespace-separated word of it must appear in the row's text (name, detail, kind and a
 * session's state), in any order, so "billing alpha" finds Billing in project Alpha. With nothing typed, all of them.
 * The groups keep their order; within the list, rows whose own name matches come before rows only the context matches.
 */
export function filterEntries(entries: readonly PaletteEntry[], query: string): PaletteEntry[] {
	const words = norm(query).split(/\s+/).filter(Boolean);
	if (words.length === 0) return [...entries];
	const scored: { e: PaletteEntry; own: boolean; group: number; at: number }[] = [];
	entries.forEach((e, at) => {
		const own = norm(e.label);
		const text = norm([e.label, e.detail, KIND_LABELS[e.kind], e.state ? SESSION_STATE_LABELS[e.state] : ''].join(' '));
		if (!words.every((w) => text.includes(w))) return;
		scored.push({ e, own: words.every((w) => own.includes(w)), group: KIND_ORDER.indexOf(e.kind), at });
	});
	// A typed query is a search, not a recency list: the most-recent marker only means something with nothing typed.
	return scored
		.sort((a, b) => Number(b.own) - Number(a.own) || a.group - b.group || a.at - b.at)
		.map(({ e }) => (e.recent ? { ...e, recent: false } : e));
}

/** The glyph of a session row's state; its text is shown beside it, so the glyph is decorative. */
export const stateGlyph = (s: SessionState) => SESSION_STATE_GLYPHS[s];

/** Whether this is an Apple platform, where Ctrl-K is kill-line in text fields and Cmd is the command key. */
export function isMacPlatform(): boolean {
	return typeof navigator !== 'undefined' && /Mac|iPhone|iPad|iPod/.test(navigator.platform ?? '');
}

/**
 * The palette's shortcut: Cmd-K on a Mac (Ctrl-K is left alone there, it kills the line in a text field), Ctrl-K
 * elsewhere (Meta-K is the OS's). Shift and Alt make it another shortcut, and a held key (`repeat`) does not fire it
 * again. It is taken everywhere, in a textarea or contenteditable too: that is the point of a palette.
 */
export function isPaletteShortcut(
	e: Pick<KeyboardEvent, 'key' | 'metaKey' | 'ctrlKey' | 'shiftKey' | 'altKey'> & { repeat?: boolean },
	mac: boolean = isMacPlatform()
): boolean {
	if (e.repeat || e.shiftKey || e.altKey || e.key.toLowerCase() !== 'k') return false;
	return mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
}
