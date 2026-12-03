import type { StreamEntry } from '$lib/agentEvent';
import { providerErrorText } from '$lib/providerError';
import { waitingAnnouncement, waitingIDs, type Waiting } from './sessionState';

/**
 * What the thread says to a screen reader (IMM-2402): a short line per new
 * assistant reply, per finished or failed turn, and per queue action. It
 * never reads the whole markdown, never speaks for what was already on the
 * screen when the session opened, and never repeats an entry.
 */

/** More replies than this arriving in one poll are announced as a count. */
export const MAX_ANNOUNCED = 3;
/** A reply's first sentence is cut here, so one long sentence is not read out. */
export const SENTENCE_MAX = 140;

/** The first sentence of a reply's markdown, as plain text and bounded. */
export function firstSentence(markdown: string): string {
	const plain = markdown
		.replace(/```[\s\S]*?```/g, ' ')
		.replace(/`([^`]*)`/g, '$1')
		.replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
		.replace(/^[\s>#*\-+\d.]+/gm, ' ')
		.replace(/[*_~]/g, '')
		.replace(/\s+/g, ' ')
		.trim();
	const m = /^(.+?[.!?])(\s|$)/.exec(plain);
	const s = m ? m[1] : plain;
	return s.length > SENTENCE_MAX ? s.slice(0, SENTENCE_MAX - 1).trimEnd() + '…' : s;
}

type TurnCompleted = { success?: boolean; error?: string };
type ProviderError = { message?: string; retrying?: boolean };

function agentEventOf(x: StreamEntry): { turn_completed?: TurnCompleted; provider_error?: ProviderError } | undefined {
	return ((x.json as { event?: { agent_event?: object } } | null)?.event?.agent_event ?? undefined) as never;
}

/** The lines the entries that are new deserve, in order. */
export function linesFor(fresh: StreamEntry[], agent: string): string[] {
	const out: string[] = [];
	let replies = 0;
	for (const x of fresh) {
		if (x.source !== 'event') continue;
		if (x.type === 'assistant' && x.text && x.text.trim() !== '') {
			replies++;
			out.push(`Reply from ${agent}: ${firstSentence(x.text)}`);
		} else if (x.kind === 'turn_completed') {
			const t = agentEventOf(x)?.turn_completed;
			out.push(!t?.success ? `Turn failed${t?.error ? `: ${providerErrorText(t.error)}` : ''}` : 'Turn completed');
		} else if (x.kind === 'provider_error') {
			const p = agentEventOf(x)?.provider_error;
			if (p && p.retrying !== true) out.push(`Provider error${p.message ? `: ${providerErrorText(p.message)}` : ''}`);
		}
	}
	if (replies > MAX_ANNOUNCED) {
		const kept = out.filter((l) => !l.startsWith('Reply from '));
		return [`${replies} new replies from ${agent}`, ...kept];
	}
	return out;
}

export class Announcer {
	/** The text of the live region; changes only when there is something new to say. */
	message = $state('');
	private seen = new Set<string>();
	/** How many entry keys are remembered as seen (IMM-2823); for tests. */
	get remembered(): number {
		return this.seen.size;
	}
	private primed = false;
	private waitingSeen = new Set<string>();

	/** A new session was opened: what is on screen is not news. */
	reset() {
		this.seen = new Set();
		this.primed = false;
		this.waitingSeen = new Set();
		this.message = '';
	}

	/**
	 * What the agents wait on the owner for (IMM-2576): each request is said
	 * once, the first time it is seen, including one already waiting when the
	 * session opens (that is news, unlike history). Said apart from the
	 * stream's own lines, which a poll in the same moment may replace.
	 */
	observeWaiting(w: Waiting) {
		const fresh = new Set(waitingIDs(w).filter((id) => !this.waitingSeen.has(id)));
		for (const id of fresh) this.waitingSeen.add(id);
		const line = waitingAnnouncement(w, fresh);
		if (line) this.say(line);
	}

	/** The session's whole stream after a poll. */
	observe(all: StreamEntry[], agent: string, history: (x: StreamEntry) => boolean = () => false) {
		// `history` entries (older stretches loaded on scroll, IMM-2585) are marked seen like the rest but never read out.
		const fresh = all.filter((x) => !this.seen.has(x.key));
		for (const x of fresh) this.seen.add(x.key);
		// The keys of entries no longer in the stream (dropped as the session went on, IMM-2823) are forgotten, so the
		// set is bounded by the stream rather than growing for as long as the session is open. A dropped entry that
		// comes back is older history (trimHeld moves windowStart past it), so it is not news either way.
		if (this.seen.size > 2 * all.length) this.seen = new Set(all.map((x) => x.key));
		const news = fresh.filter((x) => !history(x));
		if (!this.primed) {
			this.primed = true;
			return;
		}
		const lines = linesFor(news, agent);
		if (lines.length > 0) this.say(lines.join('. '));
	}

	/** Say one line (a queue action's result). */
	say(text: string) {
		// The same words twice in a row would not be announced again: a trailing zero-width mark changes the text.
		this.message = text === this.message ? text + '\u200b' : text;
	}
}
