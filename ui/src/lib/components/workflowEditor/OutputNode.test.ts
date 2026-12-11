import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import OutputNode from './OutputNode.svelte';
import StepCard from './StepCard.svelte';
import type { OutputFieldDraft, StepNode } from './flow';

const field = (id: string, label = '', type: OutputFieldDraft['type'] = 'text'): OutputFieldDraft => ({ id, label, type });

describe('OutputNode (IMM-3184)', () => {
	afterEach(cleanup);

	it('lists the fields with their types, and renames a field in place', async () => {
		const onchange = vi.fn();
		render(OutputNode, { stepTitle: 'Plan', fields: [field('f1', 'Summary'), field('f2', 'Risk', 'number')], onchange });
		expect(screen.getAllByTestId('output-field')).toHaveLength(2);
		expect((screen.getByRole('combobox', { name: 'Type of Risk' }) as HTMLSelectElement).value).toBe('number');
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field name: Summary' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: ' Short summary ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenCalledWith([field('f1', 'Short summary'), field('f2', 'Risk', 'number')]);
	});

	it('starts naming the field of a step just made a structured output step', async () => {
		render(OutputNode, { stepTitle: 'Plan', fields: [field('f1')], onchange: vi.fn() });
		const input = await screen.findByRole('textbox', { name: 'Field name' });
		expect(document.activeElement).toBe(input);
	});

	it('changes a type, adds a field, and removing the last field goes back to no structured output', async () => {
		const onchange = vi.fn();
		render(OutputNode, { stepTitle: 'Plan', fields: [field('f1', 'Summary')], onchange });
		await fireEvent.change(screen.getByRole('combobox', { name: 'Type of Summary' }), { target: { value: 'yes_no' } });
		expect(onchange).toHaveBeenLastCalledWith([field('f1', 'Summary', 'yes_no')]);
		await fireEvent.click(screen.getByRole('button', { name: '+ Add field' }));
		const added = onchange.mock.lastCall![0] as OutputFieldDraft[];
		expect(added).toHaveLength(2);
		expect(added[1]).toMatchObject({ label: '', type: 'text' });
		await fireEvent.click(screen.getByRole('button', { name: 'Remove field Summary' }));
		expect(onchange).toHaveBeenLastCalledWith(null);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove structured output from Plan' }));
		expect(onchange).toHaveBeenLastCalledWith(null);
	});
});

describe('a step becomes a structured output step (IMM-3184)', () => {
	afterEach(cleanup);
	const step: StepNode = { id: 's1', title: 'Plan', prompt: '', output: null };

	it('from the ghost output node under the card', async () => {
		const onchange = vi.fn();
		render(StepCard, { step, onchange, ondelete: vi.fn() });
		expect(screen.queryByTestId('output-node')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Add structured output to Plan' }));
		const out = onchange.mock.lastCall![0].output as OutputFieldDraft[];
		expect(out).toHaveLength(1);
		expect(out[0]).toMatchObject({ label: '', type: 'text' });
	});

	it('from the more menu, which also removes it', async () => {
		const onchange = vi.fn();
		const { rerender } = render(StepCard, { step, onchange, ondelete: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Add structured output' }));
		expect((onchange.mock.lastCall![0].output as OutputFieldDraft[]).length).toBe(1);
		await rerender({ step: { ...step, output: [field('f1', 'Summary')] }, onchange, ondelete: vi.fn() });
		expect(screen.getByTestId('output-node')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Add structured output to Plan' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Remove structured output' }));
		expect(onchange).toHaveBeenLastCalledWith({ output: null });
	});
});
