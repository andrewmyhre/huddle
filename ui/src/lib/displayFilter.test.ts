import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, it } from 'vitest';
import type { DisplaySettings } from '$lib/api';
import { sessionStream, type StreamEntry } from '$lib/agentEvent';
import { ALWAYS_SHOWN, DEFAULT_DISPLAY, KIND_FLAG, isVisible, visibleEntries, withToolSummary } from '$lib/displayFilter';

const SHOW_ALL: DisplaySettings = { messages: true, thoughts: true, tool_uses: true, hooks: true, timestamps: true };
const HIDE_ALL: DisplaySettings = { messages: false, thoughts: false, tool_uses: false, hooks: false, timestamps: false };

function event(kind: string, body: Record<string, unknown> = {}): StreamEntry {
	return {
		key: `e-${kind}`,
		source: 'event',
		at: '2026-11-13T00:00:00Z',
		type: kind,
		kind,
		detail: '',
		turn: null,
		fresh: false,
		attachments: 0,
		json: { kind, event: { agent_event: { agent_id: 'a', ...body } } }
	};
}

const sent: StreamEntry = {
	key: 'm1',
	source: 'message',
	at: '2026-11-13T00:00:00Z',
	type: 'user',
	kind: '',
	detail: 'hi',
	turn: 'ok',
	fresh: false,
	attachments: 0,
	json: { n: 1, message: 'hi' }
};

describe('display filter', () => {
	// The mapping in docs/user-settings.md, row for row.
	const table: [string, keyof DisplaySettings | null][] = [
		['message', 'messages'],
		['thought', 'thoughts'],
		['tool_started', 'tool_uses'],
		['tool_finished', 'tool_uses'],
		['progress', 'hooks'],
		['hook', 'hooks'],
		['hello', 'hooks'],
		['agent_started', 'hooks'],
		['state_changed', 'hooks'],
		['turn_started', 'hooks'],
		['turn_completed', 'hooks'],
		['compaction', 'hooks'],
		['workspace_changed', 'hooks'],
		['usage', 'hooks'],
		['context_usage', 'hooks'],
		['prompt_consumed', 'hooks'],
		['agent_model_changed', 'hooks'],
		['background_tasks_changed', 'hooks'],
		['snapshot', 'hooks'],
		['agent_finished', null],
		['provider_error', null],
		['task_updated', null],
		['permission_requested', null],
		['permission_resolved', null],
		['question_asked', null],
		['question_answered', null],
		['unknown', null]
	];

	it.each(table)('files %s under %s', (kind, flag) => {
		const x = event(kind);
		if (flag === null) {
			// A permission event is always shown only while Tool uses is on (IMM-2592, tests below).
			expect(isVisible(x, kind.startsWith('permission') ? { ...HIDE_ALL, tool_uses: true } : HIDE_ALL)).toBe(true);
			return;
		}
		// Hidden by its own switch alone, and by no other.
		expect(isVisible(x, { ...SHOW_ALL, [flag]: false })).toBe(false);
		for (const other of Object.keys(SHOW_ALL) as (keyof DisplaySettings)[]) {
			if (other !== flag) expect(isVisible(x, { ...SHOW_ALL, [other]: false })).toBe(true);
		}
	});

	it('covers every kind the table names and no more', () => {
		const mapped = table.filter(([, f]) => f !== null).map(([k]) => k).sort();
		expect(Object.keys(KIND_FLAG).sort()).toEqual(mapped);
	});

	it("always shows the user's own sent message: it carries the turn state", () => {
		expect(isVisible(sent, { ...SHOW_ALL, messages: false })).toBe(true);
		expect(isVisible(sent, HIDE_ALL)).toBe(true);
	});

	it('places every AgentEvent kind in the .proto file under a switch or in ALWAYS_SHOWN', () => {
		// The server stores an agent event under its proto field name
		// (TestLabEventKindIsTheProtoFieldName), so these are the stored kinds.
		// Tests run from ui/ (pnpm test).
		const proto = readFileSync(resolve(process.cwd(), '../proto/huddle/harness/v1/harness.proto'), 'utf8');
		const body = /message AgentEvent \{[\s\S]*?oneof kind \{([\s\S]*?)\n  \}/.exec(proto)?.[1] ?? '';
		const kinds = [...body.matchAll(/^\s+\w+ (\w+) = \d+;/gm)].map((m) => m[1]);
		// Positive control: the parse found the kinds it must.
		expect(kinds).toContain('thought');
		expect(kinds).toContain('usage');
		expect(kinds.length).toBeGreaterThanOrEqual(18);
		const placed = new Set([...Object.keys(KIND_FLAG), ...ALWAYS_SHOWN]);
		expect(kinds.filter((k) => !placed.has(k))).toEqual([]);
		// No kind is both hidden by a switch and listed as always shown.
		expect(ALWAYS_SHOWN.filter((k) => k in KIND_FLAG)).toEqual([]);
	});

	it('with Tool uses on, shows every permission event, by kind or by body', () => {
		const byBody = event('unknown', { permission_requested: { request_id: 'p1' } });
		const resolvedByBody = event('unknown', { permission_resolved: { request_id: 'p1' } });
		for (const x of [event('permission_requested'), event('permission_resolved'), byBody, resolvedByBody]) {
			expect(isVisible(x, { ...HIDE_ALL, tool_uses: true })).toBe(true);
		}
	});

	// IMM-2592: with Tool uses off a tool call is hidden whole, except a prompt still held.
	const asked = (id: string, kind = 'permission_requested') => event(kind, { permission_requested: { request_id: id } });
	const answered = (id: string) => event('permission_resolved', { permission_resolved: { request_id: id } });
	const NO_TOOLS = { ...SHOW_ALL, tool_uses: false };

	it('with Tool uses off, hides a settled prompt and its resolution, by kind or by body', () => {
		const held = new Set(['other']);
		for (const x of [asked('p1'), answered('p1'), asked('p1', 'unknown'), event('permission_requested')]) {
			expect(isVisible(x, NO_TOOLS, KIND_FLAG, held)).toBe(false);
			expect(isVisible(x, NO_TOOLS)).toBe(false);
		}
	});

	it('with Tool uses off, still shows the request of a prompt the live view holds, whatever else is hidden', () => {
		const held = new Set(['p1']);
		expect(isVisible(asked('p1'), NO_TOOLS, KIND_FLAG, held)).toBe(true);
		expect(isVisible(asked('p1', 'unknown'), HIDE_ALL, KIND_FLAG, held)).toBe(true);
		// Another request of the same call, settled, is hidden; so is a resolution, even of a held id.
		expect(isVisible(asked('p0'), NO_TOOLS, KIND_FLAG, held)).toBe(false);
		expect(isVisible(answered('p1'), NO_TOOLS, KIND_FLAG, held)).toBe(false);
	});

	it('hides the whole call: its start, result and settled prompts go, a held prompt and a question stay', () => {
		const entries = [
			asked('p0'),
			event('tool_started', { tool_started: { tool_call_id: 'c1' } }),
			answered('p0'),
			event('tool_finished', { tool_finished: { tool_call_id: 'c1' } }),
			asked('p1'),
			event('question_asked', { question_asked: { request_id: 'q1' } })
		];
		const out = visibleEntries(entries, NO_TOOLS, new Set(['p1']));
		expect(out.map((x) => x.kind)).toEqual(['permission_requested', 'question_asked']);
		expect(JSON.stringify(out[0].json)).toContain('p1');
	});

	it('shows a question whatever Tool uses says', () => {
		expect(isVisible(event('question_asked'), NO_TOOLS)).toBe(true);
		expect(isVisible(event('question_answered'), HIDE_ALL)).toBe(true);
	});

	it('never hides a question or its answer, by kind or by body (IMM-2015)', () => {
		const byBody = event('unknown', { question_asked: { request_id: 'q1' } });
		const answeredByBody = event('unknown', { question_answered: { request_id: 'q1' } });
		for (const x of [event('question_asked'), event('question_answered'), byBody, answeredByBody]) {
			expect(isVisible(x, HIDE_ALL)).toBe(true);
		}
		expect(isVisible(event('thought', { question_asked: { request_id: 'q2' } }), HIDE_ALL)).toBe(true);
		const mapped = { ...KIND_FLAG, question_asked: 'messages', question_answered: 'hooks' } as const;
		expect(isVisible(event('question_asked'), HIDE_ALL, mapped)).toBe(true);
		expect(isVisible(event('question_answered'), HIDE_ALL, mapped)).toBe(true);
		// The control: the same mapping does hide an ordinary kind.
		expect(isVisible(event('thought'), HIDE_ALL, mapped)).toBe(false);
	});

	it('gives two users with different settings different views of the same entries', () => {
		const entries = [sent, event('thought'), event('message'), event('hook'), event('tool_started')];
		const a = visibleEntries(entries, { ...SHOW_ALL, thoughts: false });
		const b = visibleEntries(entries, { ...SHOW_ALL, hooks: false, tool_uses: false, messages: false });
		expect(a.map((x) => x.key)).toEqual(['m1', 'e-message', 'e-hook', 'e-tool_started']);
		expect(b.map((x) => x.key)).toEqual(['m1', 'e-thought']);
		// Filtering leaves the entries themselves alone.
		expect(entries).toHaveLength(5);
	});

	it('shows the defaults before the settings arrive, with Lifecycle off (IMM-2702)', () => {
		const entries = [sent, event('thought'), event('hook')];
		expect(visibleEntries(entries, null)).toEqual(visibleEntries(entries, DEFAULT_DISPLAY));
		expect(visibleEntries(entries, null).map((x) => x.key)).toEqual(['m1', 'e-thought']);
	});

	it('pins the UI default, with Lifecycle hidden (IMM-2702)', () => {
		// The same values as DefaultUserSettings in server/usersettings.go, which
		// TestDefaultUserSettingsLifecycleOff pins on the Go side.
		expect(DEFAULT_DISPLAY).toEqual({ messages: true, thoughts: true, tool_uses: true, hooks: false, timestamps: false });
		expect(isVisible(event('hook'), DEFAULT_DISPLAY)).toBe(false);
	});

	it('a saved hooks true still shows Lifecycle over the default (IMM-2702)', () => {
		const saved = { ...DEFAULT_DISPLAY, hooks: true };
		expect(isVisible(event('hook'), saved)).toBe(true);
		expect(visibleEntries([event('hook')], saved)).toHaveLength(1);
		expect(visibleEntries([event('hook')], DEFAULT_DISPLAY)).toHaveLength(0);
	});

	it('reads a stored usage event as one line and hides it under Lifecycle', () => {
		const stored = {
			kind: 'usage',
			seq: 1,
			received_at: '2026-11-13T00:00:00Z',
			event: { agent_event: { agent_id: 'main', usage: { input_tokens: '10', output_tokens: '2', cost_usd: 0.0012, model: 'm' } } }
		};
		const [x] = sessionStream([], [stored]);
		expect(x.detail).toBe('m, 10 in, 2 out, $0.0012');
		expect(isVisible(x, { ...SHOW_ALL, hooks: false })).toBe(false);
		expect(isVisible(x, { ...HIDE_ALL, hooks: true })).toBe(true);
	});
});

const summarized = (e: StreamEntry[], d: DisplaySettings | null) => withToolSummary(e, visibleEntries(e, d), d);

describe('tool use summary (IMM-2864)', () => {
	const NO_TOOLS: DisplaySettings = { ...SHOW_ALL, tool_uses: false, hooks: false };
	const at = (e: StreamEntry, key: string): StreamEntry => ({ ...e, key });
	const stream = [
		at(sent, 'm1'),
		at(event('tool_started'), 'e1'),
		at(event('tool_finished'), 'e2'),
		at(event('progress'), 'e3'),
		at(event('tool_started'), 'e4'),
		at(event('tool_finished'), 'e5'),
		at(event('message'), 'e6'),
		at(event('tool_started'), 'e7')
	];

	it('replaces each run of hidden calls with one line, where the run began', () => {
		const out = summarized(stream, NO_TOOLS);
		expect(out.map((x) => x.key)).toEqual(['m1', 'tse1', 'e6', 'tse7']);
		expect(out.filter((x) => x.kind === 'tool_summary').map((x) => x.detail)).toEqual(['Ran 2 tools', 'Ran 1 tool']);
	});

	it('is the same for a history load and a live stream that grows into it', () => {
		const live = stream.slice(0, 3);
		expect(summarized(live, NO_TOOLS)[1].detail).toBe('Ran 1 tool');
		const grown = summarized(stream.slice(0, 5), NO_TOOLS);
		expect(grown[1].key).toBe('tse1');
		expect(grown[1].detail).toBe('Ran 2 tools');
	});

	it('shows the real tool events, and no summary, with Tool uses on', () => {
		const out = summarized(stream, { ...SHOW_ALL, hooks: false });
		expect(out.map((x) => x.key)).toEqual(['m1', 'e1', 'e2', 'e4', 'e5', 'e6', 'e7']);
		expect(out.some((x) => x.kind === 'tool_summary')).toBe(false);
	});

	it('keeps progress lines out of Tool uses: on, they stay hidden; under Lifecycle they show', () => {
		const p = [at(event('progress'), 'p1')];
		expect(summarized(p, { ...SHOW_ALL, hooks: false })).toEqual([]);
		expect(summarized(p, SHOW_ALL).map((x) => x.key)).toEqual(['p1']);
	});

	it('a shown entry (a held prompt) splits the run', () => {
		const s = [at(event('tool_started'), 'a'), at(sent, 'm2'), at(event('tool_started'), 'b')];
		expect(summarized(s, NO_TOOLS).map((x) => x.detail)).toEqual(['Ran 1 tool', 'hi', 'Ran 1 tool']);
	});

	it('a turn boundary splits a run, shown or hidden: two tool-only turns are two lines', () => {
		const s = [
			at(event('turn_started'), 't1'),
			at(event('tool_started'), 'a'),
			at(event('tool_started'), 'b'),
			at(event('turn_completed'), 't1e'),
			at(event('turn_started'), 't2'),
			at(event('tool_started'), 'c')
		];
		// Lifecycle off: the boundaries are hidden and still split.
		expect(summarized(s, NO_TOOLS).map((x) => x.detail)).toEqual(['Ran 2 tools', 'Ran 1 tool']);
	});
});

describe('tool use summary members (IMM-2896)', () => {
	const NO_TOOLS: DisplaySettings = { ...SHOW_ALL, tool_uses: false, hooks: false };
	const call = (k: string, id: string, kind = 'tool_started'): StreamEntry => ({ ...event(kind), key: k, toolCallID: id });
	const summaryOf = (e: StreamEntry[]) => withToolSummary(e, visibleEntries(e, NO_TOOLS), NO_TOOLS).filter((x) => x.kind === 'tool_summary');
	const membersOf = (e: StreamEntry[]) => summaryOf(e).map((x) => x.members?.map((m) => m.key));

	it("carries the run's starts and results in stream order", () => {
		expect(membersOf([call('a', '1'), call('b', '2'), call('a2', '1', 'tool_finished'), call('b2', '2', 'tool_finished')])).toEqual([['a', 'b', 'a2', 'b2']]);
	});

	it('a result that arrives after a shown entry closed the run still joins its call', () => {
		expect(membersOf([call('a', '1'), { ...sent, key: 'm2' }, call('a2', '1', 'tool_finished'), call('b', '2')])).toEqual([['a', 'a2'], ['b']]);
	});

	it('a turn boundary splits the members, whichever boundary it is', () => {
		expect(membersOf([call('a', '1'), event('turn_started'), call('b', '2')])).toEqual([['a'], ['b']]);
		expect(membersOf([call('a', '1'), event('turn_completed'), call('b', '2')])).toEqual([['a'], ['b']]);
	});

	it('carries a hidden permission request and its decision with its call', () => {
		const req = { ...event('permission_requested', { permission_requested: { request_id: 'r1', tool_call_id: '1' } }), key: 'pr' };
		const res = { ...event('permission_resolved', { permission_resolved: { request_id: 'r1' } }), key: 'ps' };
		expect(membersOf([call('a', '1'), req, res, call('a2', '1', 'tool_finished')])).toEqual([['a', 'pr', 'ps', 'a2']]);
	});

	it('a request after a shown entry closed the run joins the run of its own call', () => {
		const req = { ...event('permission_requested', { permission_requested: { request_id: 'r1', tool_call_id: '1' } }), key: 'pr' };
		expect(membersOf([call('a', '1'), { ...sent, key: 'm2' }, call('b', '2'), req])).toEqual([['a', 'pr'], ['b']]);
	});

	it('leaves the key and the count as they were', () => {
		const [s] = summaryOf([call('a', '1'), call('a2', '1', 'tool_finished'), call('b', '2')]);
		expect(s.key).toBe('tsa');
		expect(s.detail).toBe('Ran 2 tools');
	});
});
