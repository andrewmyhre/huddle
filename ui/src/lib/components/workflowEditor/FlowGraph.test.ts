import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import FlowGraph from './FlowGraph.svelte';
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
	const src = { id: 'q', title: 'Find issues', prompt: '', outcomes: [{ id: 'o1', label: null, fields: [{ id: 'issues', label: 'Issues', type: 'list' as const }] }] };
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
			classic: '/orgs/acme/workflows/p1',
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
		await fireEvent.click(screen.getByRole('button', { name: 'Change' }));
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { forEach: { ...fe, workflowId: null, inputMap: {} } });
	});

	it('notes inputs left unmapped, pointing to the classic editor', async () => {
		setupFE('w2');
		const link = await screen.findByRole('link', { name: 'map inputs in the classic editor' });
		expect(link.getAttribute('href')).toBe('/orgs/acme/workflows/p1');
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
				{ id: 'o1', label: 'Found', fields: [{ id: 'issues', label: 'Issues', type: 'list' as const }] },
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
		const box = screen.getByRole('listitem', { name: 'Repeat of 1 step until an outcome is picked, then back to a' });
		expect(box.textContent).toContain('give a outcomes');
		await fireEvent.click(within(box).getByRole('button', { name: 'Give a the outcomes Done and Try again' }));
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
