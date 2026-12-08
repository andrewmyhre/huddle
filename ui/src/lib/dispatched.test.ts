import { describe, expect, it } from 'vitest';
import type { ActivitySession, DispatchedChild, LabAgent, LabView } from '$lib/api';
import { dispatchedChildOf, foldDispatched, sessionIDOfTab } from './dispatched';

const row = (id: string, extra: Record<string, unknown> = {}) =>
	({ id, title: id, model: 'm', state: 'running', waiting: false, attention: false, state_since: 't', detail: 'd', sub_agents: [], ...extra }) as unknown as ActivitySession;

describe('foldDispatched (IMM-2899)', () => {
	it('moves a child onto its listed parent as a sub-agent that keeps its state and wait', () => {
		const out = foldDispatched([row('p'), row('k', { parent_session_id: 'p', state: 'waiting', waiting: true, title: 'coder' })]);
		expect(out.map((r) => r.id)).toEqual(['p']);
		expect(out[0].sub_agents).toEqual([{ id: 'k', parent_id: 'p', name: 'coder', model: 'm', state: 'waiting', state_since: 't', waiting: true, detail: 'd' }]);
		expect(out[0].attention).toBe(true);
	});

	it('maps each row state to a sub-agent state', () => {
		const states = ['lost', 'stopping', 'failed', 'interrupted', 'idle', 'stopped', 'running', 'starting'];
		const out = foldDispatched([row('p'), ...states.map((s) => row(s, { parent_session_id: 'p', state: s }))]);
		expect(out[0].sub_agents.map((a) => a.state)).toEqual(['lost', 'stopping', 'failed', 'failed', 'done', 'done', 'running', 'running']);
	});

	it('keeps a child whose parent is not listed, and returns the rows untouched when none is a child', () => {
		const rows = [row('k', { parent_session_id: 'gone' }), row('r')];
		expect(foldDispatched(rows)).toBe(rows);
		const solo = [row('p'), row('k', { parent_session_id: 'gone' })];
		expect(foldDispatched([...solo, row('k2', { parent_session_id: 'p' })]).map((r) => r.id)).toEqual(['p', 'k']);
	});

	it('does not add a child the parent already lists', () => {
		const out = foldDispatched([row('p', { sub_agents: [{ id: 'k' }] }), row('k', { parent_session_id: 'p' })]);
		expect(out[0].sub_agents.map((a) => a.id)).toEqual(['k']);
	});

	it('leaves the parent\'s own sub-agents and its attention alone', () => {
		const own = { id: 'x' };
		const out = foldDispatched([row('p', { sub_agents: [own], attention: true }), row('k', { parent_session_id: 'p' })]);
		expect(out[0].sub_agents[0]).toBe(own);
		expect(out[0].attention).toBe(true);
	});
});

const agent = (id: string, extra: Record<string, unknown> = {}, children: LabAgent[] = []) => ({ id, children, ...extra }) as unknown as LabAgent;
const view = { roots: [agent('main', {}, [agent('k', { session_id: 'k', parent_tool_call_id: 't1' }), agent('ip', { parent_tool_call_id: 't2' })])] } as unknown as LabView;

describe('dispatched sub-agent lookups', () => {
	it('names the session behind a tab only for a dispatched agent', () => {
		expect(sessionIDOfTab(view, 'k')).toBe('k');
		expect(sessionIDOfTab(view, 'ip')).toBeUndefined();
		expect(sessionIDOfTab(null, 'k')).toBeUndefined();
	});

	it('falls back to the session\'s dispatched_children when the parent has no live view', () => {
		const kids: DispatchedChild[] = [{ id: 'k9', name: 'coder', status: 'stopped', parent_tool_call_id: 't9' }];
		expect(sessionIDOfTab(null, 'k9', kids)).toBe('k9');
		expect(sessionIDOfTab(null, 'other', kids)).toBeUndefined();
		expect(dispatchedChildOf(null, 't9', kids)).toBe('k9');
		expect(dispatchedChildOf(null, 'tx', kids)).toBeUndefined();
		expect(dispatchedChildOf(null, '', kids)).toBeUndefined();
	});

	it('finds no child once the sweep deleted it, so the dispatch call renders as plain text (IMM-3115)', () => {
		// A swept child is gone from dispatched_children and from the grafted live view alike; its dispatch call and
		// result stay in the parent's own events, with no Open button.
		const kept: DispatchedChild[] = [{ id: 'k8', name: 'coder', status: 'stopped', parent_tool_call_id: 't8' }];
		expect(dispatchedChildOf(null, 't9', kept)).toBeUndefined();
		expect(sessionIDOfTab(null, 'k9', kept)).toBeUndefined();
		expect(dispatchedChildOf({ roots: [], lost: false } as never, 't9', [])).toBeUndefined();
	});

	it('finds the child a tool call dispatched, not an in-process agent of the same call', () => {
		expect(dispatchedChildOf(view, 't1')).toBe('k');
		expect(dispatchedChildOf(view, 't2')).toBeUndefined();
		expect(dispatchedChildOf(view, '')).toBeUndefined();
	});
});
