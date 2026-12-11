import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import FlowGraph from './FlowGraph.svelte';
import type { Flow } from './flow';

const step = (id: string) => ({ id, title: id, prompt: '', outcomes: [] });
const flow = (mode?: 'parallel' | 'sequential'): Flow => ({ rows: [{ id: 'row-1', steps: [step('a')] }, { id: 'row-2', steps: [step('b'), step('c')], mode }] });

function setup(f: Flow) {
	const onrowchange = vi.fn();
	render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange, onforeach: vi.fn(), onremoveforeach: vi.fn() });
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
		const rule = screen.getByRole('combobox', { name: /Continue when/ }) as HTMLSelectElement;
		expect(rule.value).toBe('all_succeed');
		await fireEvent.change(rule, { target: { value: 'first' } });
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { waitFor: 'first' });
		await fireEvent.click(screen.getByRole('button', { name: 'Sequential' }));
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { mode: 'sequential' });
	});

	it('shows a sequential group without fork, join or a fan-in rule', () => {
		setup(flow('sequential'));
		const group = screen.getByRole('listitem', { name: 'Sequential group of 2 steps' });
		expect(group.querySelector('.fork, .join')).toBeNull();
		expect(screen.queryByRole('combobox', { name: /Continue when/ })).toBeNull();
		expect(screen.getByRole('button', { name: 'Sequential' }).getAttribute('aria-pressed')).toBe('true');
	});

	it('gives a single step no group controls', () => {
		setup({ rows: [{ id: 'row-1', steps: [step('a')] }] });
		expect(screen.queryByRole('group', { name: 'How this group runs' })).toBeNull();
	});
});

describe('for-each containers (IMM-3184)', () => {
	afterEach(cleanup);
	const src = { id: 'q', title: 'Find issues', prompt: '', outcomes: [{ id: 'o1', label: null, fields: [{ id: 'issues', label: 'Issues', type: 'list' as const }] }] };

	function setupFE(body: ReturnType<typeof step>[]) {
		const onrowchange = vi.fn();
		const onremoveforeach = vi.fn();
		const f: Flow = { rows: [{ id: 'row-1', steps: [src] }, { id: 'row-2', steps: body, forEach: { stepId: 'q', fieldId: 'issues', concurrency: 1 } }] };
		render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange, onforeach: vi.fn(), onremoveforeach });
		return { onrowchange, onremoveforeach };
	}

	it('names the list, sets how many run at once and the fan-in, and can be removed', async () => {
		const { onrowchange, onremoveforeach } = setupFE([step('b')]);
		const fe = screen.getByRole('listitem', { name: 'For each item of Issues' });
		expect(fe.textContent).toContain('For each');
		await fireEvent.change(screen.getByRole('combobox', { name: 'Items at a time' }), { target: { value: '3' } });
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { forEach: { stepId: 'q', fieldId: 'issues', concurrency: 3 } });
		const rule = screen.getByRole('combobox', { name: /Continue when/ }) as HTMLSelectElement;
		expect([...rule.options].map((o) => o.value)).toEqual(['all_succeed', 'all_finish']);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove for each over Issues' }));
		expect(onremoveforeach).toHaveBeenCalledWith('row-2');
	});

	it('shows an empty body as a place to drop steps', () => {
		setupFE([]);
		const fe = screen.getByRole('listitem', { name: 'For each item of Issues' });
		expect(fe.querySelector('[data-into="row-2"]')?.textContent).toContain('Drag steps here');
	});

	it('runs several steps in its body in sequence', () => {
		setupFE([step('b'), step('c')]);
		expect(screen.getByRole('listitem', { name: 'For each item of Issues' }).classList.contains('sequential')).toBe(true);
	});
});

describe('outcomes in the graph (IMM-3196)', () => {
	afterEach(cleanup);

	it('fans out over a list field of a named outcome, and names that list on the for-each', async () => {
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
		const f: Flow = { rows: [{ id: 'row-1', steps: [src] }, { id: 'row-2', steps: [], forEach: { stepId: 'q', fieldId: 'issues', concurrency: 1 } }] };
		render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach, onremoveforeach: vi.fn() });
		expect(screen.getByRole('listitem', { name: 'For each item of Issues' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'For each item of Issues' }));
		expect(onforeach).toHaveBeenCalledWith('q', 'issues');
	});
});
