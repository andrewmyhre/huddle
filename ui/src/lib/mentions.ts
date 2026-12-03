import { escapeHTML } from '$lib/markdown';
import { ApiError } from '$lib/api';

/**
 * @mentions in a composer (IMM-2608). The server does not read the text for mentions: a message carries the
 * mentioned people's ids in `mentions` (docs/participants.md), so the text is free. The composer writes `@Name `
 * where the person chose a suggestion, remembers which id that was, and sends the ids whose `@Name` is still in
 * the text when the message goes. The stream marks `@Name` in a message that carries that id.
 */

/** A person the composer can mention, and where they stand in the session. */
export type MentionCandidate = {
	id: string;
	name: string;
	/** `joined` (a participant, or the owner): notified. `invited`: already invited, notified. `none`: will be invited. */
	state: 'joined' | 'invited' | 'none';
};

/** A suggestion the person picked: `@name` is in the text. */
export type Mention = { id: string; name: string };

/** The server takes at most this many mentions on one message. */
export const MAX_MENTIONS = 20;

/** The longest query that keeps a suggestion list open: a longer one is prose, not a name. */
const MAX_QUERY = 30;

/** The most suggestions shown at once. */
export const MAX_SUGGESTIONS = 8;

/** The `@` the caret is in: where it starts and the text typed after it. */
export type Trigger = { start: number; query: string };

const WORD = /[\p{L}\p{N}_]/u;

/**
 * The mention being typed at the caret, or null. An `@` starts one only at the start of the text or after
 * whitespace (so an email address does not), and the text after it holds no line break and no second `@`.
 * Spaces are allowed, since names have them.
 */
export function mentionTrigger(text: string, caret: number): Trigger | null {
	for (let i = caret - 1; i >= 0; i--) {
		const c = text[i];
		if (c === '\n') break;
		if (c === '@') {
			if (i > 0 && !/\s/.test(text[i - 1])) return null;
			const query = text.slice(i + 1, caret);
			if (query.length > MAX_QUERY) return null;
			return { start: i, query };
		}
		if (caret - i > MAX_QUERY + 1) return null;
	}
	return null;
}

/** The suggestions for a query: people whose name contains it, the session's people before the ones to invite. */
export function suggest(all: MentionCandidate[], query: string): MentionCandidate[] {
	const q = query.trim().toLowerCase();
	const rank = { joined: 0, invited: 1, none: 2 } as const;
	return all
		.filter((c) => c.name.toLowerCase().includes(q))
		.sort((a, b) => rank[a.state] - rank[b.state] || a.name.localeCompare(b.name))
		.slice(0, MAX_SUGGESTIONS);
}

/** Replace the typed `@query` with `@name ` and say where the caret goes. */
export function insertMention(text: string, t: Trigger, caret: number, name: string): { text: string; caret: number } {
	const token = `@${name} `;
	const after = text.slice(caret);
	return { text: text.slice(0, t.start) + token + after, caret: t.start + token.length };
}

/** Whether the character at `end` ends a name that stops there: the end, whitespace, or punctuation. A `.`, `-` or `'` run into a word is part of a longer name. */
function nameEnds(text: string, end: number): boolean {
	if (end >= text.length) return true;
	const c = text[end];
	if (/\s/.test(c)) return true;
	if (WORD.test(c)) return false;
	if ((c === '.' || c === '-' || c === "'" || c === '\u2019') && end + 1 < text.length && WORD.test(text[end + 1])) return false;
	return true;
}

/**
 * The names that stand in the text as whole mentions. At each `@` that starts a word the longest known name that fits
 * wins and the scan moves past it, so `@Ann Lee` is Ann Lee's, not Ann's, when Ann Lee is a known name.
 */
function namesInText(text: string, names: string[]): Set<string> {
	const sorted = [...new Set(names)].filter((n) => n !== '').sort((a, b) => b.length - a.length);
	const won = new Set<string>();
	for (let at = text.indexOf('@'); at !== -1; at = text.indexOf('@', at + 1)) {
		if (at > 0 && !/\s/.test(text[at - 1])) continue;
		const hit = sorted.find((n) => text.startsWith(n, at + 1) && nameEnds(text, at + 1 + n.length));
		if (hit !== undefined) won.add(hit);
	}
	return won;
}

/**
 * The picked mentions whose `@name` is still in the text, once each, at most MAX_MENTIONS: what the message sends.
 * Someone whose name was deleted or edited after picking them is not mentioned. `known` is every name the composer
 * could have offered: a longer one that fits at the same `@` takes the mention from a shorter pick.
 */
export function liveMentions(text: string, picked: Mention[], known: string[] = []): Mention[] {
	const won = namesInText(text, [...picked.map((m) => m.name), ...known]);
	const seen = new Set<string>();
	const out: Mention[] = [];
	for (const m of picked) {
		if (seen.has(m.id) || !won.has(m.name)) continue;
		seen.add(m.id);
		out.push(m);
		if (out.length === MAX_MENTIONS) break;
	}
	return out;
}

/** Add a pick; a person picked twice stays once, with the newest name. */
export function addPick(picked: Mention[], m: Mention): Mention[] {
	return [...picked.filter((p) => p.id !== m.id), m];
}

/**
 * Wrap `@name` in already-sanitised HTML in a mention span, in text only (never inside a tag, a link or code).
 * The names are escaped as the sanitiser escaped the text. Add the markup after sanitising: the sanitiser drops classes.
 */
export function markMentions(html: string, names: string[]): string {
	const wanted = [...new Set(names.map((n) => n.trim()).filter((n) => n !== ''))].sort((a, b) => b.length - a.length);
	if (wanted.length === 0) return html;
	// The sanitised HTML writes a quote raw in text; the no-DOM fallback writes &quot;. Match either.
	const tokens = [...new Set(wanted.flatMap((n) => [`@${n.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')}`, `@${escapeHTML(n)}`]))].sort((a, b) => b.length - a.length);
	let skip = 0;
	return html
		.split(/(<[^>]*>)/)
		.map((part) => {
			if (part.startsWith('<')) {
				const m = /^<(\/?)(a|code|pre)\b/i.exec(part);
				if (m) skip = Math.max(0, skip + (m[1] ? -1 : 1));
				return part;
			}
			if (skip > 0) return part;
			let out = '';
			let i = 0;
			while (i < part.length) {
				const hit = part[i] === '@' && (i === 0 || /\s|\(/.test(part[i - 1]) ? tokens.find((t) => part.startsWith(t, i) && !WORD.test(part[i + t.length] ?? ' ')) : undefined);
				if (hit) {
					out += `<span class="mention">${hit}</span>`;
					i += hit.length;
				} else {
					out += part[i];
					i++;
				}
			}
			return out;
		})
		.join('');
}

/**
 * What to tell the person when the server refused a message that carried mentions, or null when the refusal is not about
 * them. A 422 on `body.mentions` carries the index of the mention it refused (`value`) into the ids sent, which `sent`
 * names; a 403 means the sender may not invite. The draft and the picks are kept either way.
 */
export function mentionFailure(e: unknown, sent: Mention[]): string | null {
	if (sent.length === 0 || !(e instanceof ApiError)) return null;
	if (e.status === 403) return "You can't mention people in this session.";
	if (e.status !== 422 || !e.problem) return null;
	const errs = Array.isArray(e.problem.errors) ? e.problem.errors : [];
	const hit = errs.find((x) => x?.location === 'body.mentions');
	if (!hit) return null;
	const at = typeof hit.value === 'number' ? sent[hit.value] : undefined;
	return at ? `${at.name} can't be mentioned here.` : "A mention couldn't be sent; remove it and try again.";
}
