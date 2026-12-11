import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import FlowGraph from './FlowGraph.svelte';
import type { Flow } from './flow';

const step = (id: string) => ({ id, title: id, prompt: '', output: null });
const flow = (mode?: 'parallel' | 'sequential'): Flow => ({ rows: [{ id: 'row-1', steps: [step('a')] }, { id: 'row-2', steps: [step('b'), step('c')], mode }] });

function setup(f: Flow) {
	const onrowchange = vi.fn();
	render(FlowGraph, { flow: f, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange });
	return { onrowchange };
}

describe('group controls (IMM-3184)', () => {
	afterEach(cleanup);

	it('shows a parallel group with fork and join lines and a fan-in rule, and switches it to sequential', async () => {
		const { onrowchange } = setup(flow());
		const group = screen.getByRole('listitem', { name: 'Parallel group of 2 steps' });
		expect(group.querySelectorAll('.fork')).toHaveLength(2);
		expect(group.querySelectorAll('.join')).toHaveLength(2);
		expect(screen.getByRole('button', { name: '⇉ Parallel' }).getAttribute('aria-pressed')).toBe('true');
		const rule = screen.getByRole('combobox', { name: /Continue when/ }) as HTMLSelectElement;
		expect(rule.value).toBe('all_succeed');
		await fireEvent.change(rule, { target: { value: 'first' } });
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { waitFor: 'first' });
		await fireEvent.click(screen.getByRole('button', { name: '→ Sequential' }));
		expect(onrowchange).toHaveBeenLastCalledWith('row-2', { mode: 'sequential' });
	});

	it('shows a sequential group without fork, join or a fan-in rule', () => {
		setup(flow('sequential'));
		const group = screen.getByRole('listitem', { name: 'Sequential group of 2 steps' });
		expect(group.querySelector('.fork, .join')).toBeNull();
		expect(screen.queryByRole('combobox', { name: /Continue when/ })).toBeNull();
		expect(screen.getByRole('button', { name: '→ Sequential' }).getAttribute('aria-pressed')).toBe('true');
	});

	it('gives a single step no group controls', () => {
		setup({ rows: [{ id: 'row-1', steps: [step('a')] }] });
		expect(screen.queryByRole('group', { name: 'How this group runs' })).toBeNull();
	});
});
