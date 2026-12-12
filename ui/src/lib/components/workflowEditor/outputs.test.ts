import { describe, it, expect } from 'vitest';
import type { GraphWarning } from '$lib/api/workflowLinks';
import type { WorkflowDeclaredOutput } from '$lib/api/workflows';
import type { Flow, StepNode } from './flow';
import { fromServerOutputs, newOutput, outputProblems, outputSources, outputsKey, outputWarning, renameOutputSources, toServerOutputs, type OutputDraft } from './outputs';
import { updateRow, updateStep } from './flow';

/** IMM-3246: the new editor's outputs model. */
const stepOf = (id: string, title: string, fields: { id: string; label: string; type: 'text' | 'number'; list?: boolean }[] = [], extra: Partial<StepNode> = {}): StepNode => ({
	id,
	title,
	prompt: '',
	outcomes: [{ id: `${id}-o`, label: null, fields }],
	...extra
});
const out = (name: string, from: string, extra: Partial<OutputDraft> = {}): OutputDraft => ({ id: `id-${name}`, name, label: name, description: '', from, ...extra });
const none = () => undefined;

/** Plan (a summary and a list of ids), a for-each over the ids with a body step Fix, and Ship after it. */
function flow(): Flow {
	return {
		rows: [
			{ id: 'r1', steps: [stepOf('a', 'Plan', [{ id: 'a-f1', label: 'Summary', type: 'text' }, { id: 'a-f2', label: 'Ids', type: 'text', list: true }])] },
			{
				id: 'fe',
				steps: [],
				forEach: { stepId: 'a', fieldId: 'a-f2', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each id', body: [{ id: 'b1', steps: [stepOf('x', 'Fix', [{ id: 'x-f', label: 'Patch', type: 'text' }])] }] }
			},
			{ id: 'r2', steps: [stepOf('c', 'Ship')] }
		]
	};
}

describe('the outputs of the new editor (IMM-3246)', () => {
	it('offers the top-level steps’ answers and fields and a for-each’s counts; never a body step, a whole output or the yields', () => {
		const paths = outputSources(flow(), none).map((o) => o.path);
		expect(paths).toEqual([
			'steps.plan.answer',
			'steps.plan.output.summary',
			'steps.plan.output.ids',
			'steps.each_id.answer',
			'steps.each_id.output.count',
			'steps.each_id.output.finished',
			'steps.each_id.output.failed',
			'steps.each_id.output.skipped',
			'steps.ship.answer'
		]);
		expect(paths.some((p) => p.startsWith('steps.fix.'))).toBe(false);
		expect(outputSources(flow(), none).find((o) => o.path === 'steps.plan.output.ids')?.type).toBe('text_list');
	});

	it('uses a field’s saved name where it has one', () => {
		const paths = outputSources(flow(), (id) => (id === 'a-f1' ? 'short' : undefined)).map((o) => o.path);
		expect(paths).toContain('steps.plan.output.short');
		expect(paths).not.toContain('steps.plan.output.summary');
	});

	it('offers a Workflow step’s called workflow’s outputs once read, and does not flag one before', () => {
		const f: Flow = { rows: [{ id: 'r', steps: [stepOf('w', 'Child', [], { kind: 'workflow', callWorkflowId: 'wf-1', inputMap: {} })] }] };
		const callees = new Map<string, WorkflowDeclaredOutput[]>([['wf-1', [{ name: 'merged', label: 'Merged', type: 'number', description: '', from: 'steps.x.answer' }]]]);
		const with_ = outputSources(f, none, callees);
		expect(with_.map((o) => [o.path, o.type])).toEqual([
			['steps.child.answer', 'text'],
			['steps.child.output.merged', 'number']
		]);
		const unread = outputSources(f, none);
		expect(outputProblems(f, [out('m', 'steps.child.output.merged')], unread)).toEqual([null]);
		expect(outputProblems(f, [out('m', 'steps.child.output.gone')], with_, callees)).toEqual(['Its source no longer exists: choose another.']);
	});

	it('says what stops an output saving, in the classic form’s words', () => {
		const f = flow();
		const s = outputSources(f, none);
		expect(outputProblems(f, [out('a', '')], s)).toEqual(['Choose where this output is taken from.']);
		expect(outputProblems(f, [out('a', 'steps.fix.output.patch')], s)).toEqual(['Its source no longer exists: choose another.']);
		expect(outputProblems(f, [out('a', 'steps.plan.answer', { label: ' ' })], s)).toEqual(['Give it a label.']);
		expect(outputProblems(f, [out('Bad', 'steps.plan.answer')], s)[0]).toContain('lowercase letter');
		expect(outputProblems(f, [out('a', 'steps.plan.answer'), out('a', 'steps.ship.answer', { id: 'other' })], s)).toEqual(['Another output is already called a.', 'Another output is already called a.']);
		expect(outputProblems(f, [out('a', 'steps.plan.answer')], s)).toEqual([null]);
	});

	it('sends each with the type its source shows, none when unknown', () => {
		const f = flow();
		const s = outputSources(f, none);
		expect(toServerOutputs([out('ids', 'steps.plan.output.ids', { label: ' Ids ', description: ' d ' }), out('m', 'steps.child.output.x')], s)).toEqual([
			{ name: 'ids', label: 'Ids', description: 'd', from: 'steps.plan.output.ids', type: 'text_list' },
			{ name: 'm', label: 'm', description: '', from: 'steps.child.output.x' }
		]);
	});

	it('names a new output output, then output_2, with a label from the name', () => {
		const a = newOutput([]);
		expect([a.name, a.label, a.from]).toEqual(['output', 'Output', '']);
		expect(newOutput([a]).name).toBe('output_2');
	});

	it('compares what the server would hold, not the editor’s ids', () => {
		const loaded = fromServerOutputs([{ name: 'a', label: 'A', description: '', from: 'steps.plan.answer', type: 'text' }]);
		expect(outputsKey(loaded)).toBe(outputsKey(fromServerOutputs([{ name: 'a', label: 'A', from: 'steps.plan.answer', type: 'text' } as never])));
		expect(outputsKey(loaded)).not.toBe(outputsKey([{ ...loaded[0], description: 'x' }]));
	});

	it('shows the server’s missing_output_source warning while the output still has that name and source', () => {
		const warnings = [{ kind: 'missing_output_source', message: 'the workflow output "a" is taken from "steps.gone.answer", which is gone (the workflow has no step "gone"): choose its source again' }] as GraphWarning[];
		expect(outputWarning(warnings, out('a', 'steps.gone.answer'))).toContain('choose its source again');
		expect(outputWarning(warnings, out('a', 'steps.plan.answer'))).toBe('');
		expect(outputWarning(warnings, out('b', 'steps.gone.answer'))).toBe('');
	});
});

describe('a step rename and the outputs (IMM-3249)', () => {
	const outs = [out('summary', 'steps.plan.output.summary'), out('done', 'steps.each_id.output.count'), out('shipped', 'steps.ship.answer')];

	it('rewrites the sources on a renamed top-level step and for-each, and leaves the others alone', () => {
		const f = flow();
		const renamed = updateStep(f, 'a', { title: 'Design' });
		expect(renameOutputSources(outs, f, renamed).map((o) => o.from)).toEqual(['steps.design.output.summary', 'steps.each_id.output.count', 'steps.ship.answer']);
		const fe = f.rows[1].forEach!;
		const each = updateRow(f, 'fe', { forEach: { ...fe, name: 'Every id' } });
		expect(renameOutputSources(outs, f, each).map((o) => o.from)).toEqual(['steps.plan.output.summary', 'steps.every_id.output.count', 'steps.ship.answer']);
	});

	it('returns the same list when no source moves: no rename, a name to the same slug, or an ambiguous slug', () => {
		const f = flow();
		expect(renameOutputSources(outs, f, updateStep(f, 'c', { prompt: 'x' }))).toBe(outs);
		expect(renameOutputSources(outs, f, updateStep(f, 'a', { title: 'PLAN' }))).toBe(outs);
		// Ship renamed onto Plan's name: two steps are called plan, so neither is followed.
		expect(renameOutputSources(outs, f, updateStep(f, 'c', { title: 'Plan' }))).toBe(outs);
	});
});

describe('an approval gate’s comment as a source (IMM-3249)', () => {
	it('offers steps.<gate>.output.comment after the gate’s answer, for a top-level gate only', () => {
		const f = flow();
		f.rows.push({ id: 'r3', steps: [stepOf('g', 'Sign off', [], { kind: 'approval' })] });
		const paths = outputSources(f, none).map((o) => o.path);
		expect(paths.slice(paths.indexOf('steps.sign_off.answer'), paths.indexOf('steps.sign_off.answer') + 2)).toEqual(['steps.sign_off.answer', 'steps.sign_off.output.comment']);
		expect(paths.filter((p) => p.endsWith('.output.comment'))).toEqual(['steps.sign_off.output.comment']);
		expect(toServerOutputs([out('c', 'steps.sign_off.output.comment')], outputSources(f, none))[0].type).toBe('text');
	});
});
