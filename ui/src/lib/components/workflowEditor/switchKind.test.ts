import { describe, it, expect } from 'vitest';
import { GATE_ANSWERS, newField, newOutcome, steps, switchKind, type Flow, type StepNode } from './flow';

// IMM-3252: switchKind, what each direction keeps and drops in the editor's model.

const field = (label: string, extra = {}) => ({ ...newField(), label, ...extra });
const pass = { ...newOutcome('Pass'), fields: [field('Score', { type: 'number' as const, variable: true, name: 'score' })], then: { loop: 'a' } as const };
const fail = { ...newOutcome('Fail'), fields: [field('Reason')] };
const prompt: StepNode = { id: 'b', title: 'Review', prompt: 'Check it', outcomes: [pass, fail], settings: { skill: 'review', profile: '', memory_limit: '', memory_request: '', cpu_limit: '' } };
const flowOf = (b: StepNode, extra: Partial<Flow['rows'][number]> = {}): Flow => ({
	rows: [{ id: 'row-1', steps: [{ id: 'a', title: 'Plan', prompt: '', outcomes: [] }] }, { id: 'row-2', steps: [b], ...extra }, { id: 'row-3', steps: [{ id: 'c', title: 'Ship', prompt: '', outcomes: [] }] }]
});
const b = (f: Flow) => steps(f).find((s) => s.id === 'b')!;

describe('switchKind (IMM-3252)', () => {
	it('prompt to approval: the title, message, answers with their targets, and every field as a shared one; no settings', () => {
		const g = b(switchKind(flowOf(prompt), 'b', 'approval'));
		expect(g).toEqual({ id: 'b', title: 'Review', prompt: 'Check it', kind: 'approval', outcomes: [{ ...pass, fields: [] }, { ...fail, fields: [] }], showOutputs: [], gateFields: [...pass.fields, ...fail.fields] });
	});

	it('approval to workflow: the answers, no message, fields or shown outputs; workflow to prompt: no call or mapping', () => {
		const gate = b(switchKind(flowOf(prompt), 'b', 'approval'));
		const wf = b(switchKind(flowOf({ ...gate, showOutputs: ['steps.plan.output'] }), 'b', 'workflow'));
		expect(wf).toEqual({ id: 'b', title: 'Review', prompt: '', kind: 'workflow', outcomes: [{ ...pass, fields: [] }, { ...fail, fields: [] }], callWorkflowId: null, inputMap: {} });
		const back = b(switchKind(flowOf({ ...wf, callWorkflowId: 'w', inputMap: { x: '{{item}}' } }), 'b', 'prompt'));
		expect(back).toEqual({ id: 'b', title: 'Review', prompt: '', outcomes: [{ ...pass, fields: [] }, { ...fail, fields: [] }] });
	});

	it('approval to prompt: the gate’s fields go on its first answer; with none they are its only (implicit) output', () => {
		const gate: StepNode = { id: 'b', title: 'Review', prompt: 'Ok?', kind: 'approval', outcomes: [newOutcome('Yes'), newOutcome('No')], showOutputs: [], gateFields: [field('Note')] };
		const p = b(switchKind(flowOf(gate), 'b', 'prompt'));
		expect(p.prompt).toBe('Ok?');
		expect(p.outcomes.map((o) => [o.label, o.fields.map((f) => f.label)])).toEqual([['Yes', ['Note']], ['No', []]]);
		expect(p.kind).toBeUndefined();
	});

	it('a step with no answers becomes a gate with Approve and Request changes, each taking the step’s own target', () => {
		const plain: StepNode = { id: 'b', title: 'Review', prompt: '', outcomes: [{ ...newOutcome(null), fields: [field('Note')] }], then: 'end' };
		const g = b(switchKind(flowOf(plain), 'b', 'approval'));
		expect(g.outcomes.map((o) => [o.label, o.then])).toEqual(GATE_ANSWERS.map((l) => [l, 'end']));
		expect(g.then).toBeUndefined();
		expect(g.gateFields!.map((f) => f.label)).toEqual(['Note']);
		// To a Workflow step, the implicit output goes with its fields; the own target stays.
		const wf = b(switchKind(flowOf(plain), 'b', 'workflow'));
		expect([wf.outcomes, wf.then]).toEqual([[], 'end']);
	});

	it('keeps yield and place, and a Repeat whose until has gone takes the first answer', () => {
		const looped: StepNode = { id: 'b', title: 'Review', prompt: '', outcomes: [], yield: true };
		const f = switchKind(flowOf(looped, { repeat: { untilOutcomeId: null } }), 'b', 'approval');
		expect(f.rows.map((r) => r.steps.map((s) => s.id))).toEqual([['a'], ['b'], ['c']]);
		expect(b(f).yield).toBe(true);
		expect(f.rows[1].repeat).toEqual({ untilOutcomeId: b(f).outcomes[0].id });
	});

	it('changes nothing for the kind it is already, or an unknown step', () => {
		const f = flowOf(prompt);
		expect(switchKind(f, 'b', 'prompt')).toBe(f);
		expect(switchKind(f, 'zz', 'approval')).toBe(f);
	});
});
