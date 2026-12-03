import { describe, it, expect } from 'vitest';
import {
	PANEL_EVENTS_CAP,
	PANEL_EVENTS_SLACK,
	firstReadAfter,
	keepNewest,
	atEnd,
	sessionLive,
	eventsOfAgent,
	fullViewHref,
	sessionPageHref,
	onNewEntries,
	sameSelection,
	selectedRow,
	showsStop,
	sessionStopping,
	subAgentOf,
	maybeClipped,
	subAgentTask
} from './activityPanel';
import { canStopSession, type ActivitySession, type SessionDetail, type LabEvent, type Me } from '$lib/api';

const row = (id: string, over: Partial<ActivitySession> = {}): ActivitySession =>
	({
		id,
		organization: { id: 'org-a', slug: 'acme', name: 'Acme' },
		project: { id: 'p-hg', slug: 'huddle-go', name: 'huddle-go' },
		title: id,
		status: 'running',
		state: 'running',
		sub_agents: [],
		...over
	}) as ActivitySession;

const detail = (status: string, view: unknown): SessionDetail =>
	({ session: { status }, messages: [], view }) as unknown as SessionDetail;

const ev = (seq: number, agentID?: string): LabEvent =>
	({ seq, kind: 'tool_started', received_at: '', event: agentID ? { agent_event: { agent_id: agentID } } : { hello: {} } }) as LabEvent;

const me = (roles: { role: string; domain: string }[]): Me => ({ id: 'u', roles }) as unknown as Me;

describe('selection', () => {
	it('names the same row only with the same session and agent', () => {
		expect(sameSelection({ sessionID: 'a' }, { sessionID: 'a' })).toBe(true);
		expect(sameSelection({ sessionID: 'a' }, { sessionID: 'a', agentID: undefined })).toBe(true);
		expect(sameSelection({ sessionID: 'a' }, { sessionID: 'a', agentID: 's1' })).toBe(false);
		expect(sameSelection({ sessionID: 'a', agentID: 's1' }, { sessionID: 'b', agentID: 's1' })).toBe(false);
		expect(sameSelection(null, null)).toBe(true);
		expect(sameSelection(null, { sessionID: 'a' })).toBe(false);
	});

	it('finds the selected session in a fresh listing by id, wherever it sorts', () => {
		const fresh = row('a', { state: 'waiting' });
		expect(selectedRow([row('b'), fresh], { sessionID: 'a' }, row('a'))).toBe(fresh);
	});

	it('keeps the last row seen when the listing no longer has the session', () => {
		const last = row('a');
		expect(selectedRow([row('b')], { sessionID: 'a' }, last)).toBe(last);
		// The last row of another session is not reused.
		expect(selectedRow([row('b')], { sessionID: 'a' }, row('c'))).toBeNull();
		expect(selectedRow([row('a')], null, last)).toBeNull();
	});

	it('finds a sub-agent of the row by id', () => {
		const r = row('a', { sub_agents: [{ id: 's1' }, { id: 's2' }] as ActivitySession['sub_agents'] });
		expect(subAgentOf(r, 's2')?.id).toBe('s2');
		expect(subAgentOf(r, 'gone')).toBeUndefined();
		expect(subAgentOf(r, undefined)).toBeUndefined();
	});
});

describe('Stop', () => {
	it('is live with a view, or running before the harness has launched; not when ended', () => {
		expect(sessionLive(detail('idle', { roots: [] }))).toBe(true);
		expect(sessionLive(detail('running', null))).toBe(true);
		// Queued (IMM-2413): the run is alive, its next turn waits for a provider slot.
		expect(sessionLive(detail('queued', null))).toBe(true);
		expect(sessionLive(detail('idle', null))).toBe(false);
		expect(sessionLive(detail('stopped', null))).toBe(false);
		expect(sessionLive(null)).toBe(false);
	});

	it('shows only on a live session the caller may stop, never on a sub-agent', () => {
		const live = detail('running', { roots: [] });
		expect(showsStop({ detail: live, canStop: true })).toBe(true);
		expect(showsStop({ detail: live, canStop: false })).toBe(false);
		expect(showsStop({ detail: detail('stopped', null), canStop: true })).toBe(false);
		expect(showsStop({ detail: null, canStop: true })).toBe(false);
		expect(showsStop({ agentID: 's1', detail: live, canStop: true })).toBe(false);
	});

	it('mirrors the stop route: a Contributor-derived role bound in the organization or in the project, never the global Admin alone (IMM-2254)', () => {
		expect(canStopSession(me([{ role: 'Admin', domain: 'global' }]), 'p-hg', 'org-a')).toBe(false);
		expect(canStopSession(me([{ role: 'Admin', domain: 'global' }, { role: 'Organization Owner', domain: 'org:org-a' }]), 'p-hg', 'org-a')).toBe(true);
		expect(canStopSession(me([{ role: 'Contributor', domain: 'global' }]), 'p-hg', 'org-a')).toBe(false);
		expect(canStopSession(me([{ role: 'Contributor', domain: 'p-hg' }]), 'p-hg', 'org-a')).toBe(true);
		expect(canStopSession(me([{ role: 'Organization Manager', domain: 'org:org-a' }]), 'p-hg', 'org-a')).toBe(true);
		// Another project or organization, or a role without AgentMessages: Create.
		expect(canStopSession(me([{ role: 'Contributor', domain: 'p-other' }]), 'p-hg', 'org-a')).toBe(false);
		expect(canStopSession(me([{ role: 'Organization Admin', domain: 'org:org-b' }]), 'p-hg', 'org-a')).toBe(false);
		expect(canStopSession(me([{ role: 'Workflow Manager', domain: 'global' }]), 'p-hg', 'org-a')).toBe(false);
		expect(canStopSession(me([{ role: 'Secrets Manager', domain: 'p-hg' }]), 'p-hg', 'org-a')).toBe(false);
		expect(canStopSession(null, 'p-hg', 'org-a')).toBe(false);
	});
});

describe('stream', () => {
	it("keeps a sub-agent's own events only", () => {
		const all = [ev(1, 'root'), ev(2, 's1'), ev(3), ev(4, 's1'), ev(5, 's2')];
		expect(eventsOfAgent(all, 's1').map((e) => e.seq)).toEqual([2, 4]);
	});

	it('counts within 40px of the end as at the end', () => {
		expect(atEnd({ scrollHeight: 1000, clientHeight: 400, scrollTop: 600 })).toBe(true);
		expect(atEnd({ scrollHeight: 1000, clientHeight: 400, scrollTop: 561 })).toBe(true);
		expect(atEnd({ scrollHeight: 1000, clientHeight: 400, scrollTop: 560 })).toBe(false);
		expect(atEnd({ scrollHeight: 300, clientHeight: 400, scrollTop: 0 })).toBe(true);
	});

	it('follows when it was at the end, else shows the pill only for added entries', () => {
		expect(onNewEntries(true, 5, 6)).toBe('follow');
		expect(onNewEntries(false, 5, 6)).toBe('pill');
		expect(onNewEntries(false, 5, 5)).toBe('stay');
		expect(onNewEntries(false, 6, 5)).toBe('stay');
	});
});

describe('Open full view', () => {
	it('points under the project, with the organization only when there are several', () => {
		expect(fullViewHref(row('c1'), false)).toBe('/huddle-go/activity/c1');
		expect(fullViewHref(row('c1'), true)).toBe('/acme/huddle-go/activity/c1');
		expect(fullViewHref(row('c1'), true, 's 1')).toBe('/acme/huddle-go/activity/c1/agents/s%201');
	});
});

describe('Open session (IMM-2401)', () => {
	it('points at the Sessions page with the session selected (IMM-2554)', () => {
		expect(sessionPageHref(row('c1'))).toBe('/?session=c1');
	});
});

describe('subAgentTask (IMM-2207)', () => {
	const started = (seq: number, agent: string, tool: string): LabEvent =>
		({ seq, kind: 'agent_started', event: { agent_event: { agent_id: agent, agent_started: { parent_agent_id: 'root', parent_tool_call_id: tool } } } }) as unknown as LabEvent;
	const tool = (seq: number, id: string, input: string): LabEvent =>
		({ seq, kind: 'tool_started', event: { agent_event: { agent_id: 'root', tool_started: { tool_call_id: id, name: 'Agent', input_summary: input } } } }) as unknown as LabEvent;

	it('is the prompt of the spawning call, preferred to its description', () => {
		const evs = [tool(1, 'tc1', JSON.stringify({ description: 'Find handlers', prompt: 'Find every "wheel" handler.\nList them.', subagent_type: 'Explore' })), started(2, 's1', 'tc1')];
		expect(subAgentTask(evs, 's1').text).toBe('Find every "wheel" handler.\nList them.');
	});

	it('says which field it read', () => {
		expect(subAgentTask([tool(1, 'tc1', '{"description":"d","prompt":"p"}'), started(2, 's1', 'tc1')], 's1').source).toBe('prompt');
		expect(subAgentTask([tool(1, 'tc1', '{"description":"d"}'), started(2, 's1', 'tc1')], 's1').source).toBe('description');
		expect(subAgentTask([], 's1').source).toBe('');
	});

	it('treats an empty or blank prompt as none and falls back to the description', () => {
		for (const prompt of ['', '   ', '\n\t']) {
			const r = subAgentTask([tool(1, 'tc1', JSON.stringify({ description: 'Run tests', prompt })), started(2, 's1', 'tc1')], 's1');
			expect(r).toEqual({ text: 'Run tests', source: 'description' });
		}
		expect(subAgentTask([tool(1, 'tc1', '{"description":"  ","prompt":""}'), started(2, 's1', 'tc1')], 's1').text).toBe('');
	});

	it('falls back to the description when the call has no prompt', () => {
		expect(subAgentTask([tool(1, 'tc1', '{"description":"Run tests"}'), started(2, 's1', 'tc1')], 's1').text).toBe('Run tests');
	});

	it('reads a summary cut at 500 characters, and marks the cut', () => {
		const evs = [tool(1, 'tc1', '{"description":"d","prompt":"Check the \\u00e9 case \\"x\\" and then...'), started(2, 's1', 'tc1')];
		expect(subAgentTask(evs, 's1').text).toBe('Check the \u00e9 case "x" and then...');
		expect(subAgentTask([tool(1, 'tc1', '{"prompt":"abc'), started(2, 's1', 'tc1')], 's1').text).toBe('abc...');
	});

	it('reads only a top-level key, not one of a nested object', () => {
		const input = JSON.stringify({ meta: { prompt: 'nested' }, description: 'top' });
		expect(subAgentTask([tool(1, 'tc1', input), started(2, 's1', 'tc1')], 's1').text).toBe('top');
	});

	it('is empty with no agent, no spawning call, a call not read, or an input without either field', () => {
		const call = tool(1, 'tc1', '{"prompt":"x"}');
		expect(subAgentTask([call, started(2, 's1', 'tc1')], undefined).text).toBe('');
		expect(subAgentTask([call, started(2, 's1', '')], 's1').text).toBe('');
		// A call with no id of its own is not the one an agent with no call id names.
		expect(subAgentTask([tool(1, '', '{"prompt":"x"}'), started(2, 's1', '')], 's1').text).toBe('');
		expect(subAgentTask([started(2, 's1', 'tc1')], 's1').text).toBe('');
		expect(subAgentTask([call, started(2, 's2', 'tc1')], 's1').text).toBe('');
		expect(subAgentTask([tool(1, 'tc1', '{"subagent_type":"x"}'), started(2, 's1', 'tc1')], 's1').text).toBe('');
		expect(subAgentTask([tool(1, 'tc1', ''), started(2, 's1', 'tc1')], 's1').text).toBe('');
	});
});

describe('maybeClipped', () => {
	it('is the text-only guess: long, or more than three lines', () => {
		expect(maybeClipped('short')).toBe(false);
		expect(maybeClipped('a\nb\nc')).toBe(false);
		expect(maybeClipped('a\nb\nc\nd')).toBe(true);
		expect(maybeClipped('x'.repeat(150))).toBe(false);
		expect(maybeClipped('x'.repeat(151))).toBe(true);
	});
});

describe('sessionStopping (IMM-2263)', () => {
	const detail = (stopping: boolean) => ({ view: { stopping } }) as unknown as SessionDetail;

	it('is true when the row says stopping or the live view does', () => {
		expect(sessionStopping({ state: 'stopping' }, null)).toBe(true);
		expect(sessionStopping({ state: 'running' }, detail(true))).toBe(true);
	});

	it('is false otherwise, with no detail or a view that is not stopping', () => {
		expect(sessionStopping({ state: 'running' }, null)).toBe(false);
		expect(sessionStopping({ state: 'running' }, detail(false))).toBe(false);
		expect(sessionStopping({ state: 'waiting' }, { view: null } as unknown as SessionDetail)).toBe(false);
	});
});

describe('the bound on the events held (IMM-2823)', () => {
	it('the first read starts about PANEL_EVENTS_CAP back from the newest, or at 0', () => {
		expect(PANEL_EVENTS_CAP).toBe(1000);
		expect(firstReadAfter(undefined)).toBe(0);
		expect(firstReadAfter(PANEL_EVENTS_CAP)).toBe(0);
		expect(firstReadAfter(PANEL_EVENTS_CAP + 7)).toBe(7);
	});

	it('keeps the same array up to cap + slack, then the newest PANEL_EVENTS_CAP', () => {
		const at = Array.from({ length: PANEL_EVENTS_CAP + PANEL_EVENTS_SLACK }, (_, i) => i);
		expect(keepNewest(at)).toBe(at);
		const over = [...at, at.length];
		const kept = keepNewest(over);
		expect(kept).toHaveLength(PANEL_EVENTS_CAP);
		expect(kept[kept.length - 1]).toBe(at.length);
		expect(kept[0]).toBe(at.length - PANEL_EVENTS_CAP + 1);
	});
});
