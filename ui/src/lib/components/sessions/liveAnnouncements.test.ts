import { describe, expect, it } from 'vitest';
import type { StreamEntry } from '$lib/agentEvent';
import { Announcer, firstSentence, linesFor, MAX_ANNOUNCED, SENTENCE_MAX } from './liveAnnouncements.svelte';

function ev(seq: number, kind: string, agent: object = {}, text?: string): StreamEntry {
	return {
		key: `e${seq}`,
		source: 'event',
		at: '2026-01-01T00:00:00Z',
		type: kind === 'message' ? 'assistant' : kind,
		kind,
		detail: '',
		turn: null,
		fresh: false,
		attachments: 0,
		json: { seq, kind, event: { agent_event: agent } },
		text
	};
}
const reply = (seq: number, text: string) => ev(seq, 'message', { message: { text } }, text);
const done = (seq: number, success: boolean, error = '') => ev(seq, 'turn_completed', { turn_completed: { success, error } });

describe('live announcements stay friendly-only (IMM-2751)', () => {
	it('does not read the raw provider text, even when the entry carries it', () => {
		const raw = 'API Error: 500 image input is not supported';
		const e = { ...ev(1, 'provider_error', { provider_error: { message: raw } }), rawError: raw };
		const out = linesFor([e], 'Kit');
		expect(out).toEqual(["Provider error: This model can't read images. Remove the image, or change the session's model."]);
		expect(out[0]).not.toContain('API Error');
	});
});

describe('firstSentence', () => {
	it('takes the first sentence of plain text', () => expect(firstSentence('Done. I also fixed the test.')).toBe('Done.'));
	it('strips markdown: fences, headings, emphasis, links, code', () => {
		expect(firstSentence('## Result\n\n```go\nfmt.Println(1)\n```\n**All** green, see [the log](http://x). More.')).toBe('Result All green, see the log.');
		expect(firstSentence('Use `make test` now')).toBe('Use make test now');
	});
	it('does not read a long sentence whole', () => {
		const s = firstSentence('word '.repeat(100));
		expect(s.length).toBeLessThanOrEqual(SENTENCE_MAX);
		expect(s.endsWith('…')).toBe(true);
	});
	it('truncates a sentence one over the limit', () => {
		expect(firstSentence('a'.repeat(SENTENCE_MAX + 1)).endsWith('…')).toBe(true);
	});
	it('keeps a sentence of exactly the limit whole', () => {
		const exact = 'a'.repeat(SENTENCE_MAX);
		expect(firstSentence(exact)).toBe(exact);
	});
});

describe('linesFor', () => {
	it('announces a reply with the agent and its first sentence, not the whole text', () => {
		expect(linesFor([reply(1, 'Fixed it. Details follow below.')], 'Kit')).toEqual(['Reply from Kit: Fixed it.']);
	});
	it('skips empty replies and non-event entries', () => {
		const m = { ...reply(2, 'x'), source: 'message' as const };
		expect(linesFor([reply(1, '  '), m], 'Kit')).toEqual([]);
	});
	it('announces turn completion and failure', () => {
		expect(linesFor([done(1, true)], 'Kit')).toEqual(['Turn completed']);
		expect(linesFor([done(1, false, 'boom')], 'Kit')).toEqual(['Turn failed: boom']);
		expect(linesFor([done(1, false)], 'Kit')).toEqual(['Turn failed']);
		// The API omits a false success, so a missing one is a failure, as in the stream's own detail line.
		expect(linesFor([ev(1, 'turn_completed', { turn_completed: {} })], 'Kit')).toEqual(['Turn failed']);
	});
	it('announces a provider error that is not being retried only', () => {
		expect(linesFor([ev(1, 'provider_error', { provider_error: { message: 'down', retrying: false } })], 'Kit')).toEqual(['Provider error: down']);
		expect(linesFor([ev(1, 'provider_error', { provider_error: { message: 'down', retrying: true } })], 'Kit')).toEqual([]);
	});
	it('ignores tools, thoughts and heartbeat-like noise', () => {
		expect(linesFor([ev(1, 'tool_started'), ev(2, 'thought'), ev(3, 'state_changed')], 'Kit')).toEqual([]);
	});
	it('summarises a burst of replies instead of reading each, keeping the turn line', () => {
		const burst = Array.from({ length: MAX_ANNOUNCED + 1 }, (_, i) => reply(i, `Reply ${i}.`));
		expect(linesFor([...burst, done(99, true)], 'Kit')).toEqual([`${MAX_ANNOUNCED + 1} new replies from Kit`, 'Turn completed']);
		expect(linesFor(burst.slice(0, MAX_ANNOUNCED), 'Kit')).toHaveLength(MAX_ANNOUNCED);
	});
});

describe('Announcer', () => {
	it('says nothing about what was there when the session opened', () => {
		const a = new Announcer();
		a.observe([reply(1, 'Old.'), done(2, true)], 'Kit');
		expect(a.message).toBe('');
	});
	it('announces only entries that arrive after that', () => {
		const a = new Announcer();
		a.observe([reply(1, 'Old.')], 'Kit');
		a.observe([reply(1, 'Old.'), reply(2, 'New one. More.')], 'Kit');
		expect(a.message).toBe('Reply from Kit: New one.');
	});
	it('does not repeat itself on a poll of an unchanged stream', () => {
		const a = new Announcer();
		a.observe([], 'Kit');
		const all = [reply(1, 'Hello.')];
		a.observe(all, 'Kit');
		expect(a.message).toBe('Reply from Kit: Hello.');
		a.message = 'sentinel';
		a.observe([...all], 'Kit');
		a.observe([...all], 'Kit');
		expect(a.message).toBe('sentinel');
	});
	it('does not announce an entry again after a filter hides it and shows it again', () => {
		const a = new Announcer();
		a.observe([], 'Kit');
		a.observe([reply(1, 'Hello.')], 'Kit');
		a.message = 'sentinel';
		a.observe([reply(1, 'Hello.')], 'Kit');
		expect(a.message).toBe('sentinel');
	});
	it('joins several lines of one poll', () => {
		const a = new Announcer();
		a.observe([], 'Kit');
		a.observe([reply(1, 'Done.'), done(2, true)], 'Kit');
		expect(a.message).toBe('Reply from Kit: Done.. Turn completed');
	});
	it('reset makes the next stream silent again', () => {
		const a = new Announcer();
		a.observe([], 'Kit');
		a.observe([reply(1, 'Hi.')], 'Kit');
		a.reset();
		expect(a.message).toBe('');
		a.observe([reply(1, 'Hi.')], 'Kit');
		expect(a.message).toBe('');
	});
	it('say changes the text even for the same words twice, so it is announced again', () => {
		const a = new Announcer();
		a.say('Request 3 sent now');
		const first = a.message;
		a.say('Request 3 sent now');
		expect(a.message).not.toBe(first);
		expect(a.message.replace(/​/g, '')).toBe('Request 3 sent now');
	});
});

describe('Announcer on a session open for a day (IMM-2823)', () => {
	it('remembers only the keys of the stream it was last given, once the oldest have been dropped', () => {
		const a = new Announcer();
		const window = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => reply(from + i, `R ${from + i}.`));
		a.observe(window(1, 100), 'Kit');
		// The stream slides: the newest 100 held, as trimHeld keeps them, for 10,000 events.
		for (let end = 110; end <= 10_000; end += 10) a.observe(window(end - 99, end), 'Kit');
		expect(a.remembered).toBeLessThanOrEqual(200);
		expect(a.message.replace('\u200b', '')).toBe('10 new replies from Kit');
	});

	it('a dropped entry loaded again as older history is not news', () => {
		const a = new Announcer();
		a.observe([reply(1, 'One.'), reply(2, 'Two.')], 'Kit');
		for (let n = 3; n <= 10; n++) a.observe([reply(n, `N ${n}.`)], 'Kit');
		a.message = 'sentinel';
		// Scrolled up: 1 and 2 are back, before windowStart 10.
		a.observe([reply(1, 'One.'), reply(2, 'Two.'), reply(10, 'N 10.')], 'Kit', (x) => (x.json as { seq: number }).seq < 10);
		expect(a.message).toBe('sentinel');
	});
});
