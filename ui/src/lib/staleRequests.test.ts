import { describe, expect, it } from 'vitest';
import type { LabEvent, LabView } from '$lib/api';
import { foldToolCalls } from '$lib/foldToolCalls';
import { sessionStream } from '$lib/agentEvent';
import { GRACE_MS, staleRequests, staleToolCalls, type StaleCtx } from '$lib/staleRequests';

const ev = (seq: number, kind: string, body: Record<string, unknown>, agent = 'a', at?: string): LabEvent =>
	({ seq, kind, received_at: at ?? new Date(Date.UTC(2026, 10, 18, 0, 0, 0) + seq * 1000).toISOString(), event: { agent_event: { agent_id: agent, [kind]: body } } }) as unknown as LabEvent;
const requested = (seq: number, req = 'r1', agent = 'a', call = `c${req}`) => ev(seq, 'permission_requested', { request_id: req, tool_call_id: call, tool_name: 'Bash', input_json: '{"command":"ls"}' }, agent);
const resolved = (seq: number, req = 'r1') => ev(seq, 'permission_resolved', { request_id: req, outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' });
const started = (seq: number, call: string, agent = 'a') => ev(seq, 'tool_started', { tool_call_id: call, name: 'Bash', input_summary: 'ls' }, agent);
const finished = (seq: number, call: string, agent = 'a') => ev(seq, 'tool_finished', { tool_call_id: call, status: 'TOOL_STATUS_SUCCEEDED' }, agent);
const thought = (seq: number, agent = 'a') => ev(seq, 'thought', { text: 'x' }, agent);

const held = (id: string, answered = false) => ({ request_id: id, tool_call_id: `c${id}`, tool_name: 'Bash', input_json: '{}', input_truncated: false, answered, suggestions: [], always_allow: [] });
const agent = (id: string, over: Record<string, unknown> = {}) => ({ id, state: 'AGENT_STATE_WORKING', terminal: false, children: [], permission_requests: [], question_requests: [], ...over });
const view = (roots: unknown[], lost = false) => ({ lost, roots }) as unknown as LabView;
const ctx = (over: Partial<StaleCtx> = {}): StaleCtx => ({ view: view([agent('a')]), live: true, loaded: true, windowStart: 0, ...over });

describe('staleRequests (IMM-2588)', () => {
	it('never marks a request the view holds, whoever its agent is and whatever came after', () => {
		const events = [requested(1), thought(2), thought(3, 'b')];
		const c = ctx({ view: view([agent('a', { state: 'AGENT_STATE_STOPPED', terminal: true, permission_requests: [held('r1')] })]) });
		expect(staleRequests(events, c).size).toBe(0);
		// An answered request still held (waiting for the harness) is held too.
		expect(staleRequests(events, ctx({ view: view([agent('a', { permission_requests: [held('r1', true)] })]) })).size).toBe(0);
	});

	it('never marks a request that has a resolution', () => {
		expect(staleRequests([requested(1), resolved(2), thought(3)], ctx({ view: null, live: false })).size).toBe(0);
	});

	it('marks an unheld request of a stopped or failed agent, with no other evidence needed', () => {
		const v = view([agent('a', { state: 'AGENT_STATE_STOPPED', terminal: true })]);
		expect([...staleRequests([requested(1)], ctx({ view: v })).values()]).toEqual(['agent stopped']);
		const f = view([agent('a', { state: 'AGENT_STATE_FAILED' })]);
		expect(staleRequests([requested(1)], ctx({ view: f })).get('r1')).toBe('agent stopped');
	});

	it('marks a request of a swept sub-agent (absent from the tree) once something later shows it is not coming back', () => {
		const c = ctx({ view: view([agent('a')]) });
		// Just arrived from an agent the view has not listed yet: unknown, not stale.
		expect(staleRequests([requested(1, 'r1', 'sub')], c).size).toBe(0);
		// Its own later event, or a much later event of anyone, proves it.
		expect(staleRequests([requested(1, 'r1', 'sub'), thought(2, 'sub')], c).get('r1')).toBe('agent stopped');
		expect(staleRequests([requested(1, 'r1', 'sub'), thought(1 + GRACE_MS / 1000, 'a')], c).get('r1')).toBe('agent stopped');
		// A sibling request in the same burst is not evidence.
		expect(staleRequests([requested(1, 'r1', 'sub'), requested(2, 'r2', 'sub')], c).size).toBe(0);
	});

	it('does not mark a request that has only just arrived and is not in the view yet', () => {
		expect(staleRequests([requested(1)], ctx()).size).toBe(0);
		expect(staleRequests([requested(1), requested(2, 'r2')], ctx()).size).toBe(0);
	});

	it('marks a request of a live agent the view does not hold once the agent has gone on', () => {
		expect(staleRequests([requested(1), thought(2)], ctx()).get('r1')).toBe('no longer waiting');
		// Another agent's event is not evidence for this one, within the grace.
		expect(staleRequests([requested(1), thought(2, 'b')], ctx()).size).toBe(0);
	});

	it('says nothing on a reconnect: a live session with no view yet, or before the first read', () => {
		const events = [requested(1), thought(2), thought(3 + GRACE_MS / 1000)];
		expect(staleRequests(events, ctx({ view: null, live: true })).size).toBe(0);
		expect(staleRequests(events, ctx({ loaded: false })).size).toBe(0);
		expect(staleRequests(events, ctx({ view: null, live: true, loaded: false })).size).toBe(0);
	});

	it('marks everything once the session is not in flight, or gone', () => {
		expect(staleRequests([requested(1)], ctx({ view: null, live: false })).get('r1')).toBe('agent stopped');
		expect(staleRequests([requested(1)], ctx({ gone: true })).get('r1')).toBe('agent stopped');
	});

	it('marks a lost harness reversibly: the request returns when the view holds it again', () => {
		expect(staleRequests([requested(1)], ctx({ view: view([agent('a')], true) })).get('r1')).toBe('lost contact');
		expect(staleRequests([requested(1)], ctx({ view: view([agent('a', { permission_requests: [held('r1')] })]) })).size).toBe(0);
	});

	it('marks a loaded older request the view does not hold (history paging), but not a held one', () => {
		const events = [requested(5), thought(6)];
		const windowed = ctx({ windowStart: 100 });
		expect(staleRequests(events, windowed).get('r1')).toBe('no longer waiting');
		expect(staleRequests([requested(5)], windowed).get('r1')).toBe('no longer waiting');
		const heldNow = ctx({ windowStart: 100, view: view([agent('a', { permission_requests: [held('r1')] })]) });
		expect(staleRequests([requested(5)], heldNow).size).toBe(0);
		// A request inside the opening stretch gets no such shortcut.
		expect(staleRequests([requested(150)], windowed).size).toBe(0);
	});
});

describe('staleToolCalls (IMM-2588)', () => {
	it('marks a started tool with no result once its agent is gone, never one still running', () => {
		const stopped = ctx({ view: view([agent('a', { state: 'AGENT_STATE_STOPPED', terminal: true })]) });
		expect(staleToolCalls([started(1, 'c1')], stopped).get('c1')).toBe('agent stopped');
		expect(staleToolCalls([started(1, 'c1'), finished(2, 'c1')], stopped).size).toBe(0);
		expect(staleToolCalls([started(1, 'c1')], ctx()).size).toBe(0);
		expect(staleToolCalls([started(1, 'c1')], ctx({ view: null, live: true })).size).toBe(0);
		expect(staleToolCalls([started(1, 'c1')], ctx({ view: null, live: false })).get('c1')).toBe('agent stopped');
	});
});

describe('foldToolCalls with stale requests (IMM-2588)', () => {
	const run = (events: LabEvent[], c: StaleCtx) =>
		foldToolCalls(sessionStream([], events, false), { requests: staleRequests(events, c), calls: staleToolCalls(events, c) });

	it('folds a lone stale request into one line with the reason, and an unheld fresh one stays whole', () => {
		const stopped = ctx({ view: null, live: false });
		const out = run([requested(1)], stopped);
		expect(out).toHaveLength(1);
		expect(out[0].fold?.decision).toBe('agent stopped');
		expect(out[0].fold?.failed).toBe(false);
		expect(run([requested(1)], ctx()).some((x) => x.fold)).toBe(false);
	});

	it('folds a request, its started tool and no result when the agent ended', () => {
		const out = run([requested(1), started(2, 'cr1')], ctx({ view: null, live: false }));
		expect(out).toHaveLength(1);
		expect(out[0].fold?.decision).toBe('agent stopped');
		expect(out[0].fold?.parts).toHaveLength(2);
	});

	it('folds a started tool that never finished when its agent ended, with the reason', () => {
		const out = run([started(1, 'c9'), thought(2)], ctx({ view: null, live: false }));
		expect(out.filter((x) => x.fold)).toHaveLength(1);
		expect(out[0].fold?.decision).toBe('agent stopped');
		expect(out[0].fold?.name).toBe('Bash');
		expect(out[0].fold?.state).toBe('stopped');
		// Still running (agent up): a running row, not a stopped one (IMM-2681).
		expect(run([started(1, 'c9'), thought(2)], ctx())[0].fold?.state).toBe('running');
	});

	it('never folds a held request', () => {
		const c = ctx({ view: view([agent('a', { permission_requests: [held('r1')] })]) });
		expect(run([requested(1), thought(2)], c).some((x) => x.fold)).toBe(false);
	});
});
