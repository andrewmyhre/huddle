import { describe, it, expect } from 'vitest';
import { groupByRun, runHeading, runHref, type SessionRun } from './workflowSessionGroups';

const run = (id: string, seq: number, status = 'running', name = 'Issue flow'): SessionRun => ({ run_id: id, workflow_name: name, status: status as SessionRun['status'], step_name: `step ${seq}`, seq });
const row = (id: string, workflow_run?: SessionRun) => ({ id, workflow_run });

describe('groupByRun (IMM-3173)', () => {
	it('puts a run under one entry at its first session, steps in run order', () => {
		const out = groupByRun([row('a'), row('s2', run('r1', 2)), row('b'), row('s0', run('r1', 0)), row('s1', run('r1', 1))]);
		expect(out.map((e) => (e.kind === 'run' ? `run:${e.rows.map((r) => r.id).join(',')}` : e.row.id))).toEqual(['a', 'run:s0,s1,s2', 'b']);
	});

	it('keeps two runs apart', () => {
		const out = groupByRun([row('x', run('r1', 0)), row('y', run('r2', 0)), row('z', run('r1', 1))]);
		expect(out.map((e) => e.kind)).toEqual(['run', 'run']);
	});

	it('leaves a session with no run, a reader who cannot read runs, as it was', () => {
		const out = groupByRun([row('a'), row('b')]);
		expect(out).toEqual([
			{ kind: 'session', row: { id: 'a', workflow_run: undefined } },
			{ kind: 'session', row: { id: 'b', workflow_run: undefined } }
		]);
	});

	it('words the line and links to the run page', () => {
		expect(runHeading(run('r1', 0, 'failed'))).toBe('Issue flow - Failed');
		expect(runHeading(run('r1', 0, 'waiting'))).toBe('Issue flow - Waiting for approval');
		expect(runHref(run('r1', 0), { slug: 'web', organization_slug: 'acme' })).toBe('/projects/web?tab=workflows&run=r1&org=acme');
	});

	it('groups a child run\'s step sessions under the top run, in the order they started (IMM-3181)', () => {
		const top = (seq: number, at: string) => ({ ...run('top', seq, 'running', 'Deliver'), at });
		const kid = (seq: number, at: string) => ({ ...run('top', seq, 'running', 'Deliver'), step_run_id: 'kid', step_workflow_name: 'Issue flow', at });
		const out = groupByRun([row('child-1', kid(0, '2026-12-09T10:02:00Z')), row('plan', top(0, '2026-12-09T10:01:00Z')), row('child-2', kid(1, '2026-12-09T10:03:00Z')), row('other', run('r2', 0))]);
		expect(out).toHaveLength(2);
		const e = out[0];
		expect(e.kind === 'run' && e.run.run_id).toBe('top');
		expect(e.kind === 'run' && e.rows.map((r) => r.id)).toEqual(['plan', 'child-1', 'child-2']);
	});

	it('orders by parsed time, so a fractional second sorts after the whole second', () => {
		const at = (t: string) => ({ ...run('top', 0), at: t });
		const out = groupByRun([row('late', at('2026-12-09T10:00:00.5Z')), row('early', at('2026-12-09T10:00:00Z'))]);
		expect(out[0].kind === 'run' && out[0].rows.map((r) => r.id)).toEqual(['early', 'late']);
	});
});
