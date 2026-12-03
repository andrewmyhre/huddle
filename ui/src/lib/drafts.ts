/**
 * Unsent message drafts (IMM-2596), kept in this browser only: one localStorage entry holds a map from a draft key
 * to its text and last-saved time. A key names the user and either a session (the follow-up box) or a project
 * (the new-session form), so two users of one browser, or two sessions, never share a draft.
 *
 * Only the text is kept. Files attached to a draft are staged on the server and discarded when the session is left,
 * so they are not restored; the draft text is.
 *
 * The store is bounded: a draft longer than MAX_CHARS is cut, a draft older than MAX_AGE_MS is dropped when read or
 * written, and only the MAX_ENTRIES most recent drafts are kept. Every access is wrapped: a blocked, full or absent
 * store means a draft is not remembered, never an error.
 */
export const DRAFTS_KEY = 'huddle.drafts.v1';
export const MAX_CHARS = 20000;
export const MAX_ENTRIES = 50;
export const MAX_AGE_MS = 30 * 24 * 60 * 60 * 1000;

/** A person picked from the @ suggestions (the same shape as `Mention` in mentions.ts, kept here so drafts depends on nothing). */
type Picked = { id: string; name: string };
type Entry = { t: string; at: number; m?: Picked[] };
type Store = Record<string, Entry>;

/** The key of a session's follow-up draft; null when the user is unknown (nothing is kept then). */
export function followUpKey(userID: string | undefined, sessionID: string): string | null {
	return userID ? `${userID}/s/${sessionID}` : null;
}

/**
 * The key a follow-up draft was saved under before sessions were named session (IMM-2662): `/c/` for conversation.
 * Drafts already in a browser's localStorage are under it, so a read, a drop and a delete look there too, and a save
 * moves the draft to the new key. Null for any other key (a new-session draft was never renamed).
 */
function legacyKey(key: string): string | null {
	const m = /^(.*)\/s\/([^/]+)$/.exec(key);
	return m ? `${m[1]}/c/${m[2]}` : null;
}

/** The key of a project's new-session draft. */
export function newSessionKey(userID: string | undefined, projectID: string): string | null {
	return userID ? `${userID}/p/${projectID}` : null;
}

function read(now: number): Store {
	try {
		const raw = localStorage.getItem(DRAFTS_KEY);
		if (!raw) return {};
		const parsed: unknown = JSON.parse(raw);
		if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) return {};
		const out: Store = {};
		for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
			const e = v as Partial<Entry> | null;
			if (e && typeof e.t === 'string' && typeof e.at === 'number' && now - e.at <= MAX_AGE_MS && e.t !== '') {
				// Mentions are optional: a draft saved before they were kept loads as it did.
				const m = Array.isArray(e.m) ? e.m.filter((x): x is Picked => !!x && typeof x.id === 'string' && typeof x.name === 'string').slice(0, 20) : [];
				out[k] = m.length > 0 ? { t: e.t, at: e.at, m } : { t: e.t, at: e.at };
			}
		}
		return out;
	} catch {
		return {};
	}
}

function write(store: Store): void {
	try {
		const keys = Object.keys(store);
		if (keys.length === 0) {
			localStorage.removeItem(DRAFTS_KEY);
			return;
		}
		if (keys.length > MAX_ENTRIES) {
			keys.sort((a, b) => store[b].at - store[a].at);
			for (const k of keys.slice(MAX_ENTRIES)) delete store[k];
		}
		localStorage.setItem(DRAFTS_KEY, JSON.stringify(store));
	} catch {
		/* a blocked or full store: the draft lasts until the page is left */
	}
}

/** The saved draft, or '' when there is none, it is too old, or the store is blocked. */
export function loadDraft(key: string | null, now = Date.now()): string {
	if (!key) return '';
	const store = read(now);
	const legacy = legacyKey(key);
	return store[key]?.t ?? (legacy ? store[legacy]?.t : undefined) ?? '';
}

/** The people picked from the @ suggestions when the draft was saved (IMM-2951), or none. The caller keeps only those whose `@name` is still in the text. */
export function loadDraftMentions(key: string | null, now = Date.now()): Picked[] {
	if (!key) return [];
	const store = read(now);
	const legacy = legacyKey(key);
	return store[key]?.m ?? (legacy ? store[legacy]?.m : undefined) ?? [];
}

/** Save the draft, and with it the people picked from the @ suggestions; an empty (or blank) text drops it. */
export function saveDraft(key: string | null, text: string, now = Date.now(), mentions: Picked[] = []): void {
	if (!key) return;
	const store = read(now);
	const legacy = legacyKey(key);
	if (legacy) delete store[legacy];
	if (text.trim() === '') delete store[key];
	else {
		const t = text.length > MAX_CHARS ? text.slice(0, MAX_CHARS) : text;
		store[key] = mentions.length > 0 ? { t, at: now, m: mentions.map((x) => ({ id: x.id, name: x.name })) } : { t, at: now };
	}
	write(store);
}

/** Drop the draft. With `only`, drop it only when it still holds exactly that text (a draft typed since stays). */
export function dropDraft(key: string | null, only?: string, now = Date.now()): void {
	if (!key) return;
	const store = read(now);
	// The draft may still sit under its old key (see legacyKey); the new key wins when both exist.
	const legacy = legacyKey(key);
	const at = key in store ? key : legacy && legacy in store ? legacy : null;
	if (at === null) return;
	if (only !== undefined && store[at].t !== (only.length > MAX_CHARS ? only.slice(0, MAX_CHARS) : only)) return;
	delete store[key];
	if (legacy) delete store[legacy];
	write(store);
}

/** Drop every user's follow-up draft of a session, under its new key and its old one: it was deleted, so nothing can be sent to it. */
export function dropSessionDrafts(sessionID: string, now = Date.now()): void {
	const store = read(now);
	const suffixes = [`/s/${sessionID}`, `/c/${sessionID}`];
	const doomed = Object.keys(store).filter((k) => suffixes.some((s) => k.endsWith(s)));
	if (doomed.length === 0) return;
	for (const k of doomed) delete store[k];
	write(store);
}
