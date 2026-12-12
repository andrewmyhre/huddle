import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import FlowGraph, { type GraphRun } from './FlowGraph.svelte';
import { runGraph } from './runGraph';
import { joinKey } from './serverFlow';
import type { Flow } from './flow';
import type { ForEachCalls } from './ForEachBody.svelte';

const step = (id: string) => ({ id, title: id, prompt: '', outcomes: [] });
const flow = (mode?: 'parallel' | 'sequential'): Flow => ({ rows: [{ id: 'row-1', steps: [step('a')] }, { id: 'row-2', steps: [step('b'), step('c')], mode }] });

function setup(f: Flow) {
	const onrowchange = vi.fn();
	render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange, onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() });
	return { onrowchange };
}

describe('group controls (IMM-3184)', () => {
	afterEach(cleanup);

	it('shows a parallel group with fork and join lines and a fan-in rule, and switches it to sequential', async () => {
		const { onrowchange } = setup(flow());
		const group = screen.getByRole('listitem', { name: 'Parallel group of 2 steps' });
		expect(group.querySelectorAll('.fork')).toHaveLength(2);
		expect(group.querySelectorAll('.join')).toHaveLength(2);
		expect(screen.getByRole('button', { name: 'Parallel' }).getAttribute('aria-pressed')).toBe('true');
		// IMM-3193: the fan-in rule is a picker, All succeed by default.
		expect(within(group).getByRole('combobox', { name: 'Continue when' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Sequential' }));
		// A sequential group has no fan-in, so the rule goes with the switch.
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { mode: 'sequential', waitFor: undefined });
	});

	it('offers All succeed, All finish and First to finish, each with what it does, and picks one (IMM-3193)', async () => {
		const { onrowchange } = setup(flow());
		const group = screen.getByRole('listitem', { name: 'Parallel group of 2 steps' });
		expect(group.textContent).toContain('Continue when:');
		const picker = within(group).getByRole('combobox', { name: 'Continue when' }) as HTMLSelectElement;
		expect(picker.value).toBe('all_succeed');
		const options = within(picker).getAllByRole('option') as HTMLOptionElement[];
		expect(options.map((o) => [o.value, o.textContent, o.title])).toEqual([
			['all_succeed', 'All succeed', 'Wait for every step; fail if any step failed'],
			['all_finish', 'All finish', 'Wait for every step; carry on even if some failed (fails only if every step failed)'],
			['first', 'First to finish', 'Carry on with the first step to succeed; cancel the rest']
		]);
		// The picker's own tooltip says what the picked rule does.
		expect(picker.title).toBe('Wait for every step; fail if any step failed');
		// IMM-3193: the same hint is the select's description, for a keyboard and a screen reader.
		expect(document.getElementById(picker.getAttribute('aria-describedby')!)?.textContent).toBe('Wait for every step; fail if any step failed');
		await fireEvent.change(picker, { target: { value: 'first' } });
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { waitFor: 'first' });
	});

	it('shows a group’s picked rule, and only reads it when read-only (IMM-3193)', () => {
		const f = flow();
		f.rows[1].waitFor = 'all_finish';
		render(FlowGraph, { flow: f, readonly: true, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() });
		const picker = screen.getByRole('combobox', { name: 'Continue when' }) as HTMLSelectElement;
		expect(picker.value).toBe('all_finish');
		expect(picker.title).toBe('Wait for every step; carry on even if some failed (fails only if every step failed)');
		expect(picker.disabled).toBe(true);
	});

	it('shows a sequential group without fork, join or a fan-in rule', () => {
		setup(flow('sequential'));
		const group = screen.getByRole('listitem', { name: 'Sequential group of 2 steps' });
		expect(group.querySelector('.fork, .join')).toBeNull();
		expect(group.textContent).not.toContain('Continue when');
		expect(screen.getByRole('button', { name: 'Sequential' }).getAttribute('aria-pressed')).toBe('true');
	});

	it('gives a single step no group controls', () => {
		setup({ rows: [{ id: 'row-1', steps: [step('a')] }] });
		expect(screen.queryByRole('group', { name: 'How this group runs' })).toBeNull();
	});
});

describe('for-each containers (IMM-3184, IMM-3191)', () => {
	afterEach(cleanup);
	const src = { id: 'q', title: 'Find issues', prompt: '', outcomes: [{ id: 'o1', label: null, fields: [{ id: 'issues', label: 'Issues', type: 'text' as const, list: true }] }] };
	const fixWorkflows = [
		{ id: 'w1', name: 'Fix one issue', inputs: [{ name: 'issue' }] },
		{ id: 'w2', name: 'Triage', inputs: [{ name: 'a' }, { name: 'b' }] }
	];

	function setupFE(workflowId: string | null = null, extra: Partial<ForEachCalls> = {}, inputMap: Record<string, string> = {}) {
		const onrowchange = vi.fn();
		const onremoveforeach = vi.fn();
		const calls: ForEachCalls = {
			workflows: vi.fn().mockResolvedValue(fixWorkflows),
			steps: vi.fn().mockResolvedValue(['Read the issue', 'Fix it']),
			href: (id) => `/orgs/acme/workflows/${id}/editor?parent=p1`,
			open: vi.fn().mockResolvedValue(null),
			create: vi.fn().mockResolvedValue(null),
			...extra
		};
		const fe = { stepId: 'q', fieldId: 'issues', concurrency: 1, workflowId, inputMap, name: 'For each Issues' };
		const f: Flow = { rows: [{ id: 'row-1', steps: [src] }, { id: 'row-2', steps: [], forEach: fe }] };
		render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange, onforeach: vi.fn(), onremoveforeach, ongiveoutcomes: vi.fn(), calls });
		return { onrowchange, onremoveforeach, calls, fe };
	}

	it('names the list, sets how many run at once, says it continues when all succeed, and can be removed', async () => {
		const { onrowchange, onremoveforeach, fe } = setupFE();
		const container = screen.getByRole('listitem', { name: 'For each item of Issues' });
		expect(container.textContent).toContain('For each');
		await fireEvent.change(screen.getByRole('combobox', { name: 'Items at a time' }), { target: { value: '3' } });
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { forEach: { ...fe, concurrency: 3 } });
		// IMM-3191: the engine's only fan-in, with no picker.
		expect(container.textContent).toContain('Continue when all succeed');
		expect(screen.queryByRole('combobox', { name: /Continue when/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Remove for each over Issues' }));
		expect(onremoveforeach).toHaveBeenCalledWith('row-2');
	});

	it('picks a workflow from the organization’s, giving a single input the item, and offers New workflow…', async () => {
		const { onrowchange, calls, fe } = setupFE();
		const choices = screen.getByRole('list', { name: 'Workflows to run for each item' });
		expect(screen.getByRole('listitem', { name: 'For each item of Issues' }).querySelector('[data-into]')).toBeNull();
		await fireEvent.click(await within(choices).findByRole('button', { name: 'Fix one issue' }));
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { forEach: { ...fe, workflowId: 'w1', inputMap: { issue: '{{item}}' } } });
		await fireEvent.click(within(choices).getByRole('button', { name: 'New workflow…' }));
		expect(calls.create).toHaveBeenCalledWith('row-2');
		expect(screen.queryByRole('searchbox')).toBeNull();
	});

	it('searches a long list of workflows', async () => {
		const many = Array.from({ length: 8 }, (_, i) => ({ id: `w${i}`, name: i === 5 ? 'Deploy' : `Flow ${i}`, inputs: [] }));
		setupFE(null, { workflows: vi.fn().mockResolvedValue(many) });
		const search = await screen.findByRole('searchbox', { name: 'Search workflows' });
		await fireEvent.input(search, { target: { value: 'dep' } });
		const choices = screen.getByRole('list', { name: 'Workflows to run for each item' });
		expect(within(choices).getAllByRole('button').map((b) => b.textContent)).toEqual(['Deploy', 'New workflow…']);
	});

	it('shows a picked workflow by name with its steps as a nested preview, opening it through the page', async () => {
		const { calls, onrowchange, fe } = setupFE('w1', {}, { issue: '{{item}}' });
		const preview = await screen.findByRole('list', { name: 'Steps of Fix one issue' });
		expect(within(preview).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Read the issue', 'Fix it']);
		expect(calls.steps).toHaveBeenCalledWith('w1');
		const open = screen.getByRole('link', { name: 'Open' });
		expect(open.getAttribute('href')).toBe('/orgs/acme/workflows/w1/editor?parent=p1');
		await fireEvent.click(open);
		expect(calls.open).toHaveBeenCalledWith('w1');
		await fireEvent.click(screen.getByRole('link', { name: 'Open Fix one issue' }));
		expect(calls.open).toHaveBeenCalledTimes(2);
		expect(screen.queryByText(/map inputs in the classic editor/)).toBeNull();
		// IMM-3227: Change keeps the mapping for the next pick.
		await fireEvent.click(screen.getByRole('button', { name: 'Change' }));
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { forEach: { ...fe, workflowId: null, inputMap: { issue: '{{item}}' } } });
	});

	it('maps the inputs on the card, with no link to the classic editor (IMM-3227)', async () => {
		const { onrowchange, fe } = setupFE('w2', {}, { a: '{{item}}' });
		const mapping = await screen.findByRole('region', { name: 'Inputs' });
		await waitFor(() => expect(within(mapping).getAllByTestId('map-row').map((r) => r.dataset.input)).toEqual(['a', 'b']));
		expect(screen.queryByRole('link', { name: /classic editor/ })).toBeNull();
		await fireEvent.click(within(mapping).getByRole('button', { name: /^Value of b:/ }));
		const box = mapping.querySelector('textarea')!;
		await fireEvent.input(box, { target: { value: '{{item_index}}' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { forEach: { ...fe, inputMap: { a: '{{item}}', b: '{{item_index}}' } } });
	});

	it('shows why opening did not happen', async () => {
		setupFE('w1', { open: vi.fn().mockResolvedValue("Groups aren't saved yet") }, { issue: '{{item}}' });
		await fireEvent.click(await screen.findByRole('link', { name: 'Open' }));
		expect((await screen.findByRole('alert')).textContent).toContain("Groups aren't saved yet");
	});
});

describe('outcomes in the graph (IMM-3196)', () => {
	afterEach(cleanup);

	it('offers no for-each over a named outcome’s list, and warns on a for-each over one (IMM-3191)', async () => {
		const onforeach = vi.fn();
		const src = {
			id: 'q',
			title: 'Find issues',
			prompt: '',
			outcomes: [
				{ id: 'o1', label: 'Found', fields: [{ id: 'issues', label: 'Issues', type: 'text' as const, list: true }] },
				{ id: 'o2', label: 'None', fields: [] }
			]
		};
		const f: Flow = { rows: [{ id: 'row-1', steps: [src] }, { id: 'row-2', steps: [], forEach: { stepId: 'q', fieldId: 'issues', concurrency: 1, workflowId: null, inputMap: {}, name: 'For each Issues' } }] };
		render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach, onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() });
		const container = screen.getByRole('listitem', { name: 'For each item of Issues' });
		expect(within(container).getByRole('alert').textContent).toContain('“Issues” only exists when “Found” is chosen.');
		expect(screen.queryByRole('button', { name: 'For each item of Issues' })).toBeNull();
		expect(onforeach).not.toHaveBeenCalled();
	});
});

describe('Repeat containers (IMM-3194)', () => {
	afterEach(cleanup);
	const named = (id: string, labels: string[]) => ({ ...step(id), outcomes: labels.map((label, i) => ({ id: `${id}-o${i}`, label, fields: [] })) });

	function setupR(f: Flow, readonly = false) {
		const props = { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), onrepeat: vi.fn(), ongiveoutcomes: vi.fn(), readonly };
		render(FlowGraph, props);
		return props;
	}

	it('draws a Repeat with its steps in sequence, the way back, its until picker and the cap', async () => {
		const p = setupR({ rows: [{ id: 'row-1', steps: [step('a'), named('b', ['Done', 'Again'])], repeat: { untilOutcomeId: 'b-o0' } }] });
		const box = screen.getByRole('listitem', { name: 'Repeat of 2 steps until Done, then back to a' });
		expect(box.classList.contains('sequential')).toBe(true);
		expect(box.querySelector('.return')).toBeTruthy();
		expect(box.textContent).toContain('at most 3 times');
		expect(box.textContent).toContain('A fourth time fails the run');
		const picker = within(box).getByRole('combobox', { name: 'Repeat until' }) as HTMLSelectElement;
		expect([...picker.options].map((o) => o.textContent)).toEqual(['Done', 'Again']);
		await fireEvent.change(picker, { target: { value: 'b-o1' } });
		expect(p.onrowchange).toHaveBeenLastCalledWith('row-1', { repeat: { untilOutcomeId: 'b-o1' } });
		await fireEvent.click(within(box).getByRole('button', { name: 'Stop repeating these 2 steps' }));
		expect(p.onrowchange).toHaveBeenLastCalledWith('row-1', { repeat: undefined, mode: 'sequential' });
	});

	it('asks for outcomes when the last step has none, and the button gives it Done and Try again with Done picked', async () => {
		const p = setupR({ rows: [{ id: 'row-1', steps: [step('a')], repeat: { untilOutcomeId: null } }] });
		const box = screen.getByRole('listitem', { name: 'Repeat of 1 step until an output is picked, then back to a' });
		expect(box.textContent).toContain('give a outputs');
		await fireEvent.click(within(box).getByRole('button', { name: 'Give a the outputs Done and Try again' }));
		// IMM-3194: one flow-level edit, not a step change and a row change.
		expect(p.ongiveoutcomes).toHaveBeenCalledExactlyOnceWith('row-1');
		expect(p.onchange).not.toHaveBeenCalled();
		expect(p.onrowchange).not.toHaveBeenCalled();
	});

	it('names the one-step stop button after its step', () => {
		setupR({ rows: [{ id: 'row-1', steps: [named('a', ['Done'])], repeat: { untilOutcomeId: 'a-o0' } }] });
		expect(screen.getByRole('button', { name: 'Stop repeating a' })).toBeTruthy();
	});

	it('offers Repeat in the menu of a plain row’s step only', async () => {
		const p = setupR({ rows: [{ id: 'row-1', steps: [step('a')] }, { id: 'row-2', steps: [step('b'), step('c')] }, { id: 'row-3', steps: [step('d')], repeat: { untilOutcomeId: null } }] });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for a' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Repeat' }));
		expect(p.onrepeat).toHaveBeenCalledWith('a');
		for (const id of ['b', 'd']) {
			await fireEvent.click(screen.getByRole('button', { name: `More actions for ${id}` }));
			expect(screen.queryByRole('menuitem', { name: 'Repeat' })).toBeNull();
		}
	});

	it('shows a Repeat read-only: the picker disabled, no buttons', () => {
		setupR({ rows: [{ id: 'row-1', steps: [named('a', ['Done'])], repeat: { untilOutcomeId: 'a-o0' } }] }, true);
		const box = screen.getByRole('listitem', { name: 'Repeat of 1 step until Done, then back to a' });
		expect((within(box).getByRole('combobox', { name: 'Repeat until' }) as HTMLSelectElement).disabled).toBe(true);
		expect(within(box).queryByRole('button', { name: /Stop repeating|Give/ })).toBeNull();
	});
});

describe('container pills in run mode (IMM-3213)', () => {
	afterEach(cleanup);

	const node = (id: string) => ({ id, title: id.toUpperCase(), prompt: `do ${id}`, outcomes: [] });
	/** Plan; a parallel group of Left and Right; a Repeat of Draft and Review; a for-each. */
	const runFlow: Flow = {
		rows: [
			{ id: 'row-1', steps: [node('a')] },
			{ id: 'row-2', steps: [node('d'), node('e')], mode: 'parallel' },
			{ id: 'row-3', steps: [node('b'), node('c')], repeat: { untilOutcomeId: 'saved-answer-ok' } },
			{ id: 'row-4', steps: [], forEach: { stepId: 'a', fieldId: 'saved-a-items', concurrency: 2, workflowId: 'w-2', inputMap: {}, name: 'Each item' } }
		]
	};
	const server = new Map<string, string>([['a', 'a'], ['b', 'b'], ['c', 'c'], ['d', 'd'], ['e', 'e'], [joinKey('row-2'), 'j'], ['row-4', 'fe']]);
	const snapshot = { steps: ['a', 'd', 'e', 'j', 'b', 'c', 'fe'].map((id, i) => ({ id, name: id, position: i, kind: id === 'j' ? 'join' : id === 'fe' ? 'for_each' : 'prompt' })), links: [] } as unknown as WorkflowRunDetail['snapshot'];
	let seq = 0;
	const exec = (step: string, status: WorkflowRunStep['status']) =>
		({ id: `x-${seq}`, seq: seq++, step_id: step, step_name: step, step_kind: step === 'j' ? 'join' : step === 'fe' ? 'for_each' : 'prompt', status, answer: '', error: '', branch: '', created_at: '' }) as WorkflowRunStep;
	const menu = createRawSnippet(() => ({ render: () => '<p>menu</p>' }));

	function show(status: WorkflowRunDetail['status'], steps: WorkflowRunStep[], children: unknown[] = []) {
		const graph = runGraph(runFlow, (id) => server.get(id), { status, snapshot, steps, children } as unknown as WorkflowRunDetail);
		const run: GraphRun = { graph, now: 0, menu, runHref: (id) => `/runs/${id}` };
		render(FlowGraph, { flow: runFlow, readonly: true, run, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() });
		return { pills: screen.getAllByTestId('frame-run') };
	}

	it("shows a parallel group's branches done of all with its join's state", () => {
		const running = show('running', [exec('a', 'finished'), exec('d', 'finished'), exec('e', 'running')]);
		const group = running.pills.find((p) => p.textContent?.includes('of 2 done'))!;
		expect(group.textContent?.replace(/\s+/g, ' ').trim()).toBe('1 of 2 done·join not started');
		expect(group.dataset.runState).toBe('pending');
		cleanup();

		const done = show('running', [exec('a', 'finished'), exec('d', 'finished'), exec('e', 'finished'), exec('j', 'finished')]);
		const joined = done.pills.find((p) => p.textContent?.includes('of 2 done'))!;
		expect(joined.textContent?.replace(/\s+/g, ' ').trim()).toBe('2 of 2 done·join done');
		expect(joined.dataset.runState).toBe('finished');
	});

	it("shows a for-each's items done, and links an item that needs an answer to its child run", () => {
		const fe = exec('fe', 'running');
		const children = [0, 1, 2].map((i) => ({ id: `child-${i}`, parent_step_execution_id: fe.id, item_index: i, status: ['finished', 'failed', 'running'][i], workflow_name: 'Each', error: '' }));
		const { pills } = show('running', [exec('a', 'finished'), fe], children);
		const items = pills.find((p) => p.textContent?.includes('items done'))!;
		expect(items.textContent?.replace(/\s+/g, ' ').trim()).toBe('1 of 3 items done·1 failed');
		expect(items.dataset.runState).toBe('running');
		expect(screen.queryByTestId('frame-run-waiting')).toBeNull();
		cleanup();

		const fe2 = exec('fe', 'running');
		const waiting = [0, 1].map((i) => ({ id: `child-${i}`, parent_step_execution_id: fe2.id, item_index: i, status: i === 0 ? 'finished' : 'waiting', workflow_name: 'Each', error: '' }));
		show('waiting', [exec('a', 'finished'), fe2], waiting);
		const link = screen.getByRole('link', { name: 'Item 2 needs an answer' });
		expect(link.getAttribute('href')).toBe('/runs/child-1');
	});

	it("shows a finished for-each's yields count from its output (IMM-3228)", () => {
		const output = { answer: 'Any', output: { count: 2, finished: 2, failed: 0, skipped: 0, yields: [{ item_index: 0 }, { item_index: 1 }, { item_index: 1 }] } };
		const fe = { ...exec('fe', 'finished'), output } as WorkflowRunStep;
		const children = [0, 1].map((i) => ({ id: `child-${i}`, parent_step_execution_id: fe.id, item_index: i, status: 'finished', workflow_name: 'Each', error: '' }));
		const { pills } = show('running', [exec('a', 'finished'), fe], children);
		const items = pills.find((p) => p.textContent?.includes('items done'))!;
		expect(items.textContent?.replace(/\s+/g, ' ').trim()).toBe('2 of 2 items done·3 yields');
		expect(screen.getByTestId('frame-run-yields').textContent).toBe('3 yields');
		cleanup();

		// Still running: no count yet.
		const live = exec('fe', 'running');
		show('running', [exec('a', 'finished'), live], [{ id: 'child-0', parent_step_execution_id: live.id, item_index: 0, status: 'finished', workflow_name: 'Each', error: '' }]);
		expect(screen.queryByTestId('frame-run-yields')).toBeNull();
	});

	it("shows a Repeat's round in the state of the step that ran last", () => {
		const live = show('running', [exec('a', 'finished'), exec('d', 'finished'), exec('e', 'finished'), exec('j', 'finished'), exec('b', 'finished'), exec('c', 'finished'), exec('b', 'running')]);
		const round = live.pills.find((p) => p.textContent?.includes('Round'))!;
		expect(round.textContent?.trim()).toBe('Round 2 of at most 3');
		expect(round.dataset.runState).toBe('running');
		cleanup();

		const failed = show('failed', [exec('a', 'finished'), exec('d', 'finished'), exec('e', 'finished'), exec('j', 'finished'), exec('b', 'finished'), exec('c', 'failed')]);
		const lost = failed.pills.find((p) => p.textContent?.includes('Round'))!;
		expect(lost.textContent?.trim()).toBe('Round 1 of at most 3');
		expect(lost.dataset.runState).toBe('failed');
	});
});
