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
});
