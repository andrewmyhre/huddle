import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import OutputNodes from './OutputNodes.svelte';
import StepCard from './StepCard.svelte';
import source from './OutputNodes.svelte?raw';
import type { OutputFieldDraft, StepNode } from './flow';

const node = (id: string, label = '', type: OutputFieldDraft['type'] = 'text'): OutputFieldDraft => ({ id, label, type });

describe('output nodes (IMM-3184)', () => {
	afterEach(cleanup);

	it('shows one node per output with its type, and renames one in place like a title', async () => {
		const onchange = vi.fn();
		render(OutputNodes, { stepTitle: 'Triage', fields: [node('a', 'Blue'), node('b', 'Issues', 'list')], onchange });
		expect(screen.getAllByTestId('output-node').map((n) => n.dataset.type)).toEqual(['text', 'list']);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output: Blue, Text' }));
		const input = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: ' Red ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([node('a', 'Red'), node('b', 'Issues', 'list')]);
	});

	it('sets a type from the hover toolbar and removes a node; the last one going leaves no outputs', async () => {
		const onchange = vi.fn();
		render(OutputNodes, { stepTitle: 'Triage', fields: [node('a', 'Count')], onchange });
		expect(source).toMatch(/\.node:hover \.tools,\s*\.node:focus-within \.tools \{[^}]*opacity: 1;/);
		const tools = screen.getByRole('toolbar', { name: 'Output Count' });
		expect(tools.querySelector('[aria-pressed="true"]')?.textContent).toBe('Text');
		await fireEvent.click(screen.getByRole('button', { name: 'Number output' }));
		expect(onchange).toHaveBeenLastCalledWith([node('a', 'Count', 'number')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove output Count' }));
		expect(onchange).toHaveBeenLastCalledWith(null);
	});

	it('adds a node from the ghost and starts naming it; a node left unnamed is dropped', async () => {
		const onchange = vi.fn();
		const { rerender } = render(OutputNodes, { stepTitle: 'Triage', fields: [node('a', 'Blue')], onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Triage' }));
		const added = onchange.mock.lastCall![0] as OutputFieldDraft[];
		expect(added).toHaveLength(2);
		await rerender({ stepTitle: 'Triage', fields: added, onchange });
		const input = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(onchange).toHaveBeenLastCalledWith([node('a', 'Blue')]);
	});

	it('keeps a tapped node\'s toolbar open (no hover on touch) until a press lands outside the outputs', async () => {
		render(OutputNodes, { stepTitle: 'Find', fields: [node('a', 'Issues', 'list')], onchange: vi.fn(), onforeach: vi.fn() });
		const tab = screen.getByTestId('output-node');
		expect(tab.classList.contains('selected')).toBe(false);
		await fireEvent.pointerDown(tab);
		expect(tab.classList.contains('selected')).toBe(true);
		expect(source).toMatch(/\.node\.selected \.tools,\s*\.node:hover \.tools,\s*\.node:focus-within \.tools \{[^}]*opacity: 1;/);
		await fireEvent.pointerDown(screen.getByRole('button', { name: 'List output' }));
		expect(tab.classList.contains('selected')).toBe(true);
		await fireEvent.pointerDown(document.body);
		expect(tab.classList.contains('selected')).toBe(false);
	});

	it('offers For each on a list output only', async () => {
		const onforeach = vi.fn();
		render(OutputNodes, { stepTitle: 'Find', fields: [node('a', 'Issues', 'list'), node('b', 'Count', 'number')], onchange: vi.fn(), onforeach });
		expect(screen.queryByRole('button', { name: 'For each item of Count' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'For each item of Issues' }));
		expect(onforeach).toHaveBeenCalledWith('a');
	});

	it('keeps a named node when its name is emptied', async () => {
		const onchange = vi.fn();
		render(OutputNodes, { stepTitle: 'Triage', fields: [node('a', 'Blue')], onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output: Blue, Text' }));
		const input = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: '  ' } });
		await fireEvent.blur(input);
		expect(onchange).not.toHaveBeenCalled();
	});
});

describe('a step gets output nodes (IMM-3184)', () => {
	afterEach(cleanup);
	const step: StepNode = { id: 's1', title: 'Triage', prompt: '', output: null };

	it('has none by default, and gets one from the ghost under the card, named straight away', async () => {
		const onchange = vi.fn();
		const { rerender } = render(StepCard, { step, onchange, ondelete: vi.fn() });
		expect(screen.queryByTestId('output-nodes')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Triage' }));
		const out = onchange.mock.lastCall![0].output as OutputFieldDraft[];
		expect(out).toEqual([expect.objectContaining({ label: '', type: 'text' })]);
		await rerender({ step: { ...step, output: out }, onchange, ondelete: vi.fn() });
		expect(document.activeElement).toBe(await screen.findByRole('textbox', { name: 'Output name' }));
	});

	it('adds one from the more menu too, and the menu removes them all', async () => {
		const onchange = vi.fn();
		render(StepCard, { step: { ...step, output: [node('a', 'Blue')] }, onchange, ondelete: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Triage' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Add an output' }));
		expect((onchange.mock.lastCall![0].output as OutputFieldDraft[]).length).toBe(2);
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Triage' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Remove all outputs' }));
		expect(onchange).toHaveBeenLastCalledWith({ output: null });
	});
});
