import { describe, it, expect } from 'vitest';
import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { addStep, allRows, bodyOf, NO_SETTINGS, settingsOf, steps as flowSteps, updateStep, type Flow, type StepSettings } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, fromServer, planSave, type Ids, type Op, type Saved } from './serverFlow';
import { hasSettings, settingsProblem, settingsSummary, SKILL_AND_PROFILE, validStepName } from './settings';

// IMM-3243: a prompt step's skill, profile and pod limits: loaded, saved as the fields that changed, checked as the
// server checks them, and the fake server's rules.

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null) => ({ id, from_step_id: from, to_step_id: to, answer_id: null }) as WorkflowStepLink;

const set = { skill: 'review', profile: '', memory_limit: '4Gi', memory_request: '', cpu_limit: '2' };
const ab = () => [step('a', 0, set), step('b', 1)];
const chain = [link('l1', 'a', 'b')];

function loaded(steps: WorkflowStep[] = ab(), links = chain): { flow: Flow; ids: Ids; saved: Saved } {
	const { flow, ids } = fromServer(steps, links);
	return { flow, ids, saved: { steps, links } };
}
const opsOf = (flow: Flow, saved: Saved, ids: Ids): Op[] => {
	const plan = planSave(flow, saved, ids);
	if ('problem' in plan) throw new Error(plan.problem);
	return plan.ops;
};
const withSettings = (flow: Flow, id: string, change: Partial<StepSettings>) => updateStep(flow, id, { settings: { ...settingsOf(flowSteps(flow).find((s) => s.id === id)!), ...change } });

describe('settings checks (IMM-3243)', () => {
	it('takes a name as skills.ValidateName does', () => {
		expect(validStepName('review')).toBe(true);
		expect(validStepName('code-review-2')).toBe(true);
		for (const bad of ['Review', 'a--b', '-a', 'a-', 'a b', 'x'.repeat(65)]) expect(validStepName(bad)).toBe(false);
	});

	it('says the first problem: a bad name, then the limits as the classic editor checks them', () => {
		expect(settingsProblem({ ...NO_SETTINGS })).toBeNull();
		expect(settingsProblem({ ...NO_SETTINGS, skill: 'Bad Name' })).toMatch(/skill name is 1 to 64/);
		expect(settingsProblem({ ...NO_SETTINGS, profile: 'a--b' })).toMatch(/profile name is 1 to 64/);
		expect(settingsProblem({ ...NO_SETTINGS, cpu_limit: '5' })).toBe('CPU limit “5” is over the most allowed, 4.');
		expect(settingsProblem({ ...NO_SETTINGS, memory_limit: '9Gi' })).toBe('Memory limit “9Gi” is over the most allowed, 8Gi.');
		expect(settingsProblem({ ...NO_SETTINGS, memory_limit: 'lots' })).toMatch(/is not a Kubernetes quantity/);
		expect(settingsProblem({ ...NO_SETTINGS, memory_limit: '1Gi', memory_request: '2Gi' })).toMatch(/over the memory limit/);
		// The server holds a field to the larger of its ceiling and the driver default (2 CPU).
		expect(settingsProblem({ ...NO_SETTINGS, cpu_limit: '2' }, { memory_limit: '', memory_request: '', cpu_limit: '1' })).toBeNull();
		expect(settingsProblem({ ...NO_SETTINGS, cpu_limit: '3' }, { memory_limit: '', memory_request: '', cpu_limit: '1' })).toMatch(/on this install, 2/);
		// A skill beside a profile saves: the warning is not a problem.
		expect(settingsProblem({ ...NO_SETTINGS, skill: 'review', profile: 'coder' })).toBeNull();
		expect(SKILL_AND_PROFILE).toMatch(/fails when it runs/);
	});

	it('sums up what is set for the card', () => {
		expect(settingsSummary(undefined)).toBe('');
		expect(hasSettings({ ...NO_SETTINGS })).toBe(false);
		expect(settingsSummary(set)).toBe('skill: review · 4Gi / 2 CPU');
		expect(settingsSummary({ ...NO_SETTINGS, profile: 'coder', memory_request: '1Gi' })).toBe('profile: coder · 1Gi requested');
	});
});

describe('loading and saving settings (IMM-3243)', () => {
	it('loads a prompt step’s settings and leaves a step with none without them', () => {
		const { flow } = loaded();
		const [a, b] = flowSteps(flow);
		expect(a.settings).toEqual(set);
		expect(b.settings).toBeUndefined();
	});

	it('a no-edit save writes nothing', () => {
		const { flow, saved, ids } = loaded();
		expect(planSave(flow, saved, ids)).toEqual({ ops: [] });
		// Settings set back to what the server holds, trimmed, write nothing either.
		expect(planSave(withSettings(flow, 'a', { skill: ' review ' }), saved, ids)).toEqual({ ops: [] });
		expect(planSave(withSettings(flow, 'b', {}), saved, ids)).toEqual({ ops: [] });
	});

	it('patches only the fields that changed: a set value, a cleared skill as empty and a cleared limit as null', () => {
		const { flow, saved, ids } = loaded();
		expect(opsOf(withSettings(flow, 'b', { profile: 'coder' }), saved, ids)).toEqual([{ op: 'patch', stepId: 'b', body: { profile: 'coder' }, fieldNames: [] }]);
		expect(opsOf(withSettings(flow, 'a', { skill: '', cpu_limit: '' }), saved, ids)).toEqual([{ op: 'patch', stepId: 'a', body: { skill: '', cpu_limit: null }, fieldNames: [] }]);
		expect(opsOf(withSettings(flow, 'a', { memory_request: '1Gi' }), saved, ids)).toEqual([{ op: 'patch', stepId: 'a', body: { memory_request: '1Gi' }, fieldNames: [] }]);
	});

	it('pauses saving on a value the server would refuse, naming the step', () => {
		const { flow, saved, ids } = loaded();
		expect(planSave(withSettings(flow, 'a', { cpu_limit: '8' }), saved, ids)).toEqual({ problem: '“A”: CPU limit “8” is over the most allowed, 4.' });
		expect(planSave(withSettings(flow, 'b', { skill: 'Not OK' }), saved, ids)).toEqual({ problem: '“B”: A skill name is 1 to 64 lowercase letters, digits and single hyphens.' });
	});

	it('creates a new step with the settings it was given', () => {
		const { flow, saved, ids } = loaded();
		const added = addStep(flow);
		const id = flowSteps(added).at(-1)!.id;
		const create = opsOf(withSettings(added, id, { skill: 'review', memory_limit: '2Gi' }), saved, ids).find((o) => o.op === 'create');
		expect(create).toMatchObject({ body: { kind: 'prompt', skill: 'review', memory_limit: '2Gi' } });
		expect(Object.keys((create as Extract<Op, { op: 'create' }>).body)).not.toContain('profile');
	});

	it('saves round trip on the fake server, and the reload holds them', async () => {
		const steps = ab();
		// Step a's 4Gi is over a bare install's 2Gi, so this install has a ceiling.
		const server = workflowStepsServer(steps, chain, [], { resourceBounds: { ceiling: { memory_limit: '4Gi', memory_request: '', cpu_limit: '' } } });
		const { flow, saved, ids } = loaded(steps);
		const next = withSettings(withSettings(flow, 'a', { skill: '', profile: 'coder', cpu_limit: '' }), 'b', { memory_limit: '1Gi', memory_request: '512Mi' });
		await applyPlan(opsOf(next, saved, ids), saved, ids, server.steps, server.links);
		const held = server.state().steps;
		expect(held[0]).toMatchObject({ skill: '', profile: 'coder', memory_limit: '4Gi', cpu_limit: '' });
		expect(held[1]).toMatchObject({ memory_limit: '1Gi', memory_request: '512Mi' });
		const again = loaded(held, server.state().links);
		expect(flowSteps(again.flow).map((s) => s.settings)).toEqual([
			{ ...NO_SETTINGS, profile: 'coder', memory_limit: '4Gi' },
			{ ...NO_SETTINGS, memory_limit: '1Gi', memory_request: '512Mi' }
		]);
		expect(planSave(again.flow, again.saved, again.ids)).toEqual({ ops: [] });
	});

	it('works for a step in a for-each body', async () => {
		const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
		const steps = [
			step('a', 0, { output_fields: [items] }),
			step('fe', 1, { name: 'For each', kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 1, call_workflow_id: null, input_map: {} }),
			step('b', 2, { parent_step_id: 'fe', skill: 'review' }),
			step('c', 3, { parent_step_id: 'fe' })
		];
		const links = [link('l1', 'a', 'fe'), link('l2', 'b', 'c')];
		const server = workflowStepsServer(steps, links);
		const { flow, saved, ids } = loaded(steps, links);
		const fe = allRows(flow.rows).find((r) => r.forEach)!.forEach!;
		expect(bodyOf(fe)[0].steps[0].settings).toMatchObject({ skill: 'review' });
		expect(planSave(flow, saved, ids)).toEqual({ ops: [] });
		const ops = opsOf(withSettings(flow, 'c', { cpu_limit: '1500m' }), saved, ids);
		expect(ops).toEqual([{ op: 'patch', stepId: 'c', body: { cpu_limit: '1500m' }, fieldNames: [] }]);
		await applyPlan(ops, saved, ids, server.steps, server.links);
		expect(server.state().steps.find((s) => s.id === 'c')).toMatchObject({ cpu_limit: '1500m', parent_step_id: 'fe' });
	});
});

describe('the fake server’s settings rules (IMM-3243)', () => {
	const refused = async (p: Promise<unknown>) => {
		const e = await p.catch((x) => x);
		expect(e).toBeInstanceOf(ApiError);
		expect((e as ApiError).status).toBe(422);
		return ((e as ApiError).problem as { detail?: string } | undefined)?.detail ?? (e as Error).message;
	};

	it('refuses a bad skill or profile name in the server’s words, and stores a good one trimmed', async () => {
		const server = workflowStepsServer([step('a', 0)]);
		expect(await refused(server.steps.patch('a', { skill: 'Bad' }))).toContain('skill must be a skill name: 1 to 64 lowercase letters, digits and single hyphens, or empty for none');
		expect(await refused(server.steps.patch('a', { profile: 'a--b' }))).toContain('profile must be a profile name: 1 to 64 lowercase letters, digits and single hyphens, or empty for the project default');
		await server.steps.patch('a', { skill: ' review ' });
		expect(server.state().steps[0].skill).toBe('review');
	});

	it('checks pod limits as checkResources does', async () => {
		const server = workflowStepsServer([step('a', 0)]);
		expect(await refused(server.steps.patch('a', { cpu_limit: '5' }))).toContain(`the step's resources are invalid: cpu limit "5" is over the most a harness may have, 4`);
		expect(await refused(server.steps.patch('a', { memory_limit: '9Gi' }))).toContain(`memory limit "9Gi" is over the most a harness may have, 8Gi`);
		expect(await refused(server.steps.patch('a', { memory_limit: 'big' }))).toContain(`memory limit "big" is not a Kubernetes quantity (for example 4Gi or 1500m)`);
		expect(await refused(server.steps.patch('a', { memory_limit: '0' }))).toContain(`memory limit "0" must be more than zero`);
		expect(await refused(server.steps.patch('a', { memory_limit: '1Gi', memory_request: '2Gi' }))).toContain(`memory request "2Gi" is over the memory limit 1Gi`);
		await server.steps.patch('a', { memory_limit: '2Gi', cpu_limit: '1' });
		await server.steps.patch('a', { memory_limit: null });
		expect(server.state().steps[0]).toMatchObject({ memory_limit: '', cpu_limit: '1' });
	});

	it('gives only a prompt step a skill, a profile or pod limits; a skill beside a profile saves', async () => {
		const gate = step('g', 1, { kind: 'approval', prompt: 'ok?', answers: [{ id: '00000000-0000-4000-8000-0000000000a1', label: 'Approve', condition: '' }] });
		const server = workflowStepsServer([step('a', 0), gate]);
		expect(await refused(server.steps.patch('g', { skill: 'review' }))).toContain('a approval step has no skill');
		expect(await refused(server.steps.patch('g', { profile: 'coder' }))).toContain('a approval step has no profile');
		expect(await refused(server.steps.patch('g', { cpu_limit: '1' }))).toContain('a approval step has no pod limits');
		await server.steps.patch('a', { skill: 'review', profile: 'coder' });
		expect(server.state().steps[0]).toMatchObject({ skill: 'review', profile: 'coder' });
	});
});

describe('undo back to no settings (IMM-3243)', () => {
	it('a step loaded with none and undone back to that clears what the edit saved', () => {
		const { flow, ids } = loaded();
		const edited = withSettings(flow, 'b', { profile: 'coder' });
		// The server now holds the edit; the flow goes back to b with no settings at all.
		const held: Saved = { steps: [step('a', 0, set), step('b', 1, { profile: 'coder' })], links: chain };
		expect(flowSteps(flow)[1].settings).toBeUndefined();
		expect(opsOf(flow, held, ids)).toEqual([{ op: 'patch', stepId: 'b', body: { profile: '' }, fieldNames: [] }]);
		expect(planSave(edited, held, ids)).toEqual({ ops: [] });
	});
});
