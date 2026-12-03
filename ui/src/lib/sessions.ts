import { folderPath, joinPath } from '$lib/files';
import type { ActivitySession, BackgroundTask } from '$lib/api';

/**
 * The Sessions dashboard's model (IMM-2496, epic IMM-2494): which of four
 * states an open session is in, the order the side panel lists them in, and
 * the URL that carries the selection. Kept out of the components so each
 * rule is tested on its own.
 */

/**
 * A row as the dashboard reads it. The listing's row, plus what is not in the
 * generated types yet and so is optional here: `unread` (IMM-2505, the
 * per-person unread flag; absent means not unread).
 */
export type DashboardSession = ActivitySession & {
	unread?: boolean;
};

/**
 * The states of a listed session, in the order the panel lists them: the four of an open one, then the two of one that
 * ended and still waits for its person to move it to History (IMM-2618), then a stopped one (IMM-2947: the sessions pane
 * lists the stopped history when the state filter asks for it).
 */
export const SESSION_STATES = ['needs-input', 'unread', 'working', 'starting', 'idle', 'interrupted', 'failed', 'stopped'] as const;
export type SessionState = (typeof SESSION_STATES)[number];

/**
 * The text of each state, always shown beside its glyph so colour and shape are
 * never the only cue, and read by a screen reader.
 */
export const SESSION_STATE_LABELS: Record<SessionState, string> = {
	'needs-input': 'Needs input',
	unread: 'Idle, unread',
	working: 'Working',
	starting: 'Starting',
	idle: 'Idle',
	interrupted: 'Interrupted',
	failed: 'Failed',
	stopped: 'Stopped'
};

/** A glyph for each state; the label carries the meaning, so the glyph is decorative. */
export const SESSION_STATE_GLYPHS: Record<SessionState, string> = {
	'needs-input': '?',
	unread: '●',
	working: '◐',
	starting: '◌',
	idle: '○',
	interrupted: '⏸',
	failed: '✕',
	stopped: '■'
};

/**
 * The state an open session shows. Needs input: the root agent waits on a
 * person (status running, state waiting) or a sub-agent does (`attention`),
 * unless the harness is lost or a stop is under way, when nobody can answer.
 * Idle with unread: idle and `unread` is true. Idle: idle. Everything else
 * that is open (running, queued, lost, stopping) is working, except one whose harness has not connected yet, which is
 * Starting (IMM-2722: the pod is scheduling, the image pulling or the harness booting); a lost or
 * stopping one says so in `sessionNote`. A failed or interrupted one is its own state: nobody can answer it.
 */
export function sessionState(s: DashboardSession): SessionState {
	if (s.status === 'failed') return 'failed';
	if (s.status === 'interrupted') return 'interrupted';
	if (s.status === 'stopped') return 'stopped';
	const stuck = s.state === 'lost' || s.state === 'stopping';
	if (!stuck && (s.state === 'waiting' || s.attention)) return 'needs-input';
	if (s.state === 'starting') return 'starting';
	if (s.state === 'idle') return s.unread === true ? 'unread' : 'idle';
	return 'working';
}

/** The extra word a working row carries when it is not simply working. */
export function sessionNote(s: DashboardSession): string {
	if (s.status === 'failed') return failureReason(s.detail);
	if (s.state === 'lost') return 'Not responding';
	if (s.state === 'stopping') return 'Stopping';
	if (s.state === 'queued') return 'Queued';
	return '';
}

/**
 * Why a session failed, in a few words, from the listing's `detail` (the first error its summary recorded). Only a
 * reason the UI can name is said: the pod's OOMKilled is "out of memory"; anything else is left to the log, where the
 * error is shown whole, so the row never repeats a long harness message. Empty when unknown.
 */
export function failureReason(detail: string | undefined | null): string {
	if (!detail) return '';
	if (/oom[ -]?killed|out of memory/i.test(detail)) return 'out of memory';
	return '';
}

/** The words of a state: "Failed: out of memory", "Failed", "Working, queued", "Idle, last turn failed". The row shows them beside the glyph. */
export function sessionStateText(s: DashboardSession): string {
	const state = sessionState(s);
	const note = sessionNote(s);
	if (!note) {
		const waiting = waitingOnBackground(s) ? `, ${backgroundWaitText(s.background_tasks ?? [])}` : '';
		return SESSION_STATE_LABELS[state] + (idleAfterFailedTurn(s) ? LAST_TURN_FAILED : '') + waiting;
	}
	return SESSION_STATE_LABELS[state] + (s.status === 'failed' ? ': ' : ', ') + note;
}

/** What an idle session says when its last turn failed (IMM-2867): the turn failed, the session did not. */
export const LAST_TURN_FAILED = ', last turn failed';

/**
 * An idle session (Idle, or Idle with unread) whose latest turn failed. The session is resumable, so it is not Failed
 * (that is a status of its own, sessionState); both are true and the words say which is which. A working or
 * needs-input session says nothing of it: its next turn is under way or asked for.
 */
export function idleAfterFailedTurn(s: DashboardSession): boolean {
	const state = sessionState(s);
	return (state === 'idle' || state === 'unread') && s.last_turn_failed === true;
}

/**
 * The same words for a row that has only a stored status (the project page's list, a Session): ", last turn failed"
 * for an idle one whose latest turn failed, else nothing. A failed or interrupted status is never this.
 */
export function lastTurnFailedSuffix(row: { status: string; last_turn_failed?: boolean }): string {
	return row.status === 'idle' && row.last_turn_failed === true ? LAST_TURN_FAILED : '';
}

/** Whether a session has its run: running, queued or idle (with the harness up or ready to launch). */
export function isOpen(s: DashboardSession): boolean {
	return s.status === 'running' || s.status === 'queued' || s.status === 'idle';
}

/** Whether a session ended badly and stays listed until its person moves it to History (IMM-2618). */
export function endedWithoutStop(s: Pick<DashboardSession, 'status'>): boolean {
	return s.status === 'failed' || s.status === 'interrupted';
}

/** How long a failed or interrupted session stays in the Sessions list (IMM-2647): 24 hours from its last update. */
export const FAILED_WINDOW_MS = 24 * 60 * 60 * 1000;

/**
 * The `updated_since` the Sessions list sends for its failed and interrupted read (IMM-2647). The server's column is
 * `updated_at`, which a status change sets, so for an ended session it is when it ended or was last touched.
 */
export function failedSince(now: number = Date.now()): string {
	return new Date(now - FAILED_WINDOW_MS).toISOString();
}

/** Whether an ended session is still inside the window; an open session has none. */
export function inFailedWindow(s: { status: string; updated_at: string }, now: number = Date.now()): boolean {
	if (s.status !== 'failed' && s.status !== 'interrupted') return true;
	const t = Date.parse(s.updated_at);
	// An unreadable time is NaN, and NaN >= x is false: such a row is outside the window.
	return t >= now - FAILED_WINDOW_MS;
}

/** Whether the Sessions list shows a session: an open one, or a failed or interrupted one nobody has dismissed. */
export function isListed(s: DashboardSession): boolean {
	return isOpen(s) || endedWithoutStop(s);
}

/** Needs input first, then unread, then working, then idle, then interrupted, then failed, each group by most recent activity, then by id. */
export function sortSessions(rows: readonly DashboardSession[]): DashboardSession[] {
	const rank = (s: DashboardSession) => SESSION_STATES.indexOf(sessionState(s));
	const at = (s: DashboardSession) => {
		const t = Date.parse(s.updated_at);
		return Number.isNaN(t) ? 0 : t;
	};
	return rows
		.filter(isListed)
		.sort((a, b) => rank(a) - rank(b) || at(b) - at(a) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

/** The name of the image a row ran on, or '' when the listing does not say. */
export function sessionImage(s: DashboardSession): string {
	return s.image_name?.trim() ?? '';
}

/** The query parameter that carries the selected session, so a reload or a pasted link opens it. */
export const SESSION_PARAM = 'session';

/** The selected session id of a URL's query, or '' when it names none or is not a uuid. */
export function selectedSessionID(q: URLSearchParams): string {
	const v = q.get(SESSION_PARAM) ?? '';
	return /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(v) ? v : '';
}

/** The query parameter of the open session's tab (IMM-2557): absent is Chat. */
export const TAB_PARAM = 'tab';
/** A session's own tabs. Files is not one (IMM-2779): files live on the project's page, so a file link never names a session. */
export type SessionTab = 'chat' | 'participants';

/** The open session's tab from a URL's query: Participants only when it says so, else Chat. */
export function selectedTab(q: URLSearchParams): SessionTab {
	return q.get(TAB_PARAM) === 'participants' ? 'participants' : 'chat';
}

/**
 * The folder and file of an old session Files URL, `/?session=<id>&tab=files[&path=][&file=]` (IMM-2557), or null
 * when the query is no such URL. The dashboard redirects these to the project's own Files tab (IMM-2779), so a link
 * shared before then keeps working.
 */
export function legacyFilesLink(q: URLSearchParams): { path: string; file: string } | null {
	if (q.get(TAB_PARAM) !== 'files' || selectedSessionID(q) === '') return null;
	// The old `file` was a name in `path`'s folder; the canonical one is the file's path from the root.
	const path = folderPath(q.get('path') ?? '');
	const name = q.get('file') ?? '';
	return { path, file: name === '' ? '' : joinPath(path, name) };
}

/** The path of a session's tab (IMM-2557): `/?session=<id>` for Chat, `&tab=participants` for Participants. */
export function sessionTabHref(id: string, tab: SessionTab): string {
	const base = sessionHref(id);
	return tab === 'participants' && id ? `${base}&${TAB_PARAM}=participants` : base;
}

/**
 * The query parameter that says a person asked for a new session (IMM-2792): `/` alone reopens the last session, so
 * the New session actions go to `/?new=1`, which always shows the form.
 */
export const NEW_PARAM = 'new';

/** The query parameter that preselects a project in the New session form (IMM-2795); the form consumes it once. */
export const PROJECT_PARAM = 'project';

/** The path of the New session form: always the form, never the remembered session; with a project, that one preselected. */
export function newSessionHref(projectID = ''): string {
	return projectID ? `/?${NEW_PARAM}=1&${PROJECT_PARAM}=${encodeURIComponent(projectID)}` : `/?${NEW_PARAM}=1`;
}

/**
 * The old Sessions page's list filters and where each one is kept on the merged page (IMM-2943): the same name, except the
 * project, which was `project` there and is `in` here (`project` is the New session form's preselect on `/`). The
 * names are those of `FILTER_QUERY` in sessionFilters.ts, which cannot be imported here (it imports this file).
 */
const LEGACY_FILTERS: readonly (readonly [string, string])[] = [
	['q', 'q'],
	['state', 'state'],
	['organization', 'organization'],
	['project', 'in'],
	['in', 'in'],
	['model', 'model'],
	['updated', 'updated'],
	['sort', 'sort'],
	['scope', 'scope']
];

/**
 * Where an old Sessions page address goes (IMM-2939): the Sessions page and the Session page are one page now, at `/`,
 * with the selection in `?session=<id>`. `/sessions` (and `/activity` through it) keeps a valid session and its tab,
 * and the list filters (IMM-2943: state, organization, project, model, updated, and IMM-2947's scope), so a shared filtered link and the
 * admin's "Sessions of <organization>" link land on `/` with the same filter applied by the pane's header.
 */
export function mergedSessionsTarget(search: string): string {
	const q = new URLSearchParams(search);
	const id = selectedSessionID(q);
	const out = new URLSearchParams();
	if (id !== '') {
		out.set(SESSION_PARAM, id);
		if (selectedTab(q) === 'participants') out.set(TAB_PARAM, 'participants');
	}
	for (const [from, to] of LEGACY_FILTERS) if (q.has(from) && !out.has(to)) out.set(to, q.get(from) ?? '');
	const rest = out.toString();
	return rest ? `/?${rest}` : '/';
}

/** The dashboard's path for a selection: `/` for none, else `/?session=<id>`. */
export function sessionHref(id: string): string {
	return id ? `/?${SESSION_PARAM}=${encodeURIComponent(id)}` : '/';
}

/**
 * What names a session in the open session's views (IMM-2669): its title, or its project's name when it has none.
 * Only the session page's bar and thread heading use this; the lists keep their own "Untitled".
 */
export function shownTitle(title: string, projectName: string): string {
	return title.trim() !== '' ? title : projectName;
}

/**
 * Whether an idle session still has background work live (IMM-2926): its turn ended with a shell command, a monitor, a
 * workflow or a background sub-agent running, so it has not gone quiet: the task's end may start a turn of its own.
 * Only an idle session (Idle, or Idle with unread) can be: a working or needs-input one is already shown as such, and
 * the server lists no task for a lost or stopping one or one that ended.
 */
export function waitingOnBackground(s: DashboardSession): boolean {
	const state = sessionState(s);
	return (state === 'idle' || state === 'unread') && (s.background_tasks?.length ?? 0) > 0;
}

/** How each kind of background task reads, singular and plural, after its count. */
const BACKGROUND_KIND_NOUNS: Record<BackgroundTask['kind'], [string, string]> = {
	shell: ['shell command', 'shell commands'],
	monitor: ['monitor', 'monitors'],
	agent: ['background agent', 'background agents'],
	workflow: ['workflow', 'workflows'],
	other: ['other task', 'other tasks']
};

/**
 * "Waiting on 3 background tasks (2 shell commands, 1 monitor)" (IMM-2926): the count, then each kind present in a
 * fixed order. A kind this client does not know reads as other.
 */
export function backgroundWaitText(tasks: readonly Pick<BackgroundTask, 'kind'>[]): string {
	const counts = new Map<BackgroundTask['kind'], number>();
	for (const t of tasks) {
		const kind = t.kind in BACKGROUND_KIND_NOUNS ? t.kind : 'other';
		counts.set(kind, (counts.get(kind) ?? 0) + 1);
	}
	const kinds = (Object.keys(BACKGROUND_KIND_NOUNS) as BackgroundTask['kind'][])
		.filter((k) => counts.has(k))
		.map((k) => `${counts.get(k)} ${BACKGROUND_KIND_NOUNS[k][counts.get(k) === 1 ? 0 : 1]}`);
	return `waiting on ${tasks.length} background ${tasks.length === 1 ? 'task' : 'tasks'} (${kinds.join(', ')})`;
}
