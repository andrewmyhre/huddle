import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import InputsPanel from './InputsPanel.svelte';
import OutputsList from './OutputsList.svelte';
import source from './OutputsList.svelte?raw';
import { MAX_WORKFLOW_OUTPUTS } from '$lib/api/workflowOutputs';
import type { GraphWarning } from '$lib/api/workflowLinks';
import type { ValueOption } from '$lib/workflowValues';
import type { OutputDraft } from './outputs';

/** IMM-3246: the outputs section of the new editor's floating panel. */
const sources: ValueOption[] = [
	{ path: 'steps.plan.answer', group: 'Plan', label: 'Answer chosen', type: 'text', source: 'step' },
	{ path: 'steps.plan.output.ids', group: 'Plan', label: 'Ids', type: 'text_list', source: 'step' }
];
const out = (name: string, from = 'steps.plan.answer', extra: Partial<OutputDraft> = {}): OutputDraft => ({ id: `id-${name}`, name, label: name, description: '', from, ...extra });

/** Renders the list with a parent that keeps what it changes, as the page does. */
function live(outputs: OutputDraft[], extra: { readonly?: boolean; collapsed?: boolean; problems?: (string | null)[]; warnings?: GraphWarning[] } = {}) {
	const onchange = vi.fn();
	const props = () => ({ outputs, sources, problems: extra.problems ?? outputs.map(() => null), warnings: extra.warnings, readonly: extra.readonly, collapsed: extra.collapsed, onchange });
	const view = render(OutputsList, props());
	onchange.mockImplementation((next: OutputDraft[]) => {
		outputs = next;
		view.rerender(props());
	});
	return onchange;
}

const rows = () => screen.queryAllByTestId('output-row');

describe('the outputs list of the new editor (IMM-3246)', () => {
	afterEach(cleanup);

	it('says what no outputs means', () => {
		live([]);
		expect(screen.getByText(/No outputs. Without any, a run’s output is that of its last step./)).toBeTruthy();
	});

	it('adds an output named output and starts naming it; a typed name is sanitized and sets the label', async () => {
		const onchange = live([]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output' }));
		expect(onchange.mock.lastCall![0]).toEqual([{ id: expect.any(String), name: 'output', label: 'Output', description: '', from: '' }]);
		const name = await screen.findByRole('textbox', { name: 'Output name' });
		expect(document.activeElement).toBe(name);
		await fireEvent.input(name, { target: { value: 'Merged PRs' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(onchange.mock.lastCall![0][0]).toMatchObject({ name: 'merged_prs', label: 'Merged prs' });
		expect(onchange).toHaveBeenCalledTimes(2);
	});

	it('refuses a name another output has, red, and Escape keeps the old one', async () => {
		const onchange = live([out('a'), out('b')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output name: b' }));
		const name = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(name, { target: { value: 'a' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(name.getAttribute('aria-invalid')).toBe('true');
		expect(screen.getByText('Another output is already called a.')).toBeTruthy();
		await fireEvent.keyDown(name, { key: 'Escape' });
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('button', { name: 'Edit output name: b' })).toBeTruthy();
	});

	it('edits a description and saves it on Ctrl+Enter', async () => {
		const onchange = live([out('a')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of output a' }));
		const box = screen.getByRole('textbox', { name: 'Output description' });
		await fireEvent.input(box, { target: { value: 'The PRs merged  ' } });
		await fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
		expect(onchange.mock.lastCall![0][0].description).toBe('The PRs merged');
	});

	it('saves a description on Enter, and Shift+Enter does not (IMM-3275)', async () => {
		const onchange = live([out('a')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of output a' }));
		const box = screen.getByRole('textbox', { name: 'Output description' });
		await fireEvent.input(box, { target: { value: 'One\ntwo' } });
		await fireEvent.keyDown(box, { key: 'Enter', shiftKey: true });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange.mock.lastCall![0][0].description).toBe('One\ntwo');
	});

	it('picks a source from the top-level steps’ values, showing its type', async () => {
		const onchange = live([out('a', '')]);
		const picker = screen.getByRole('combobox', { name: 'Source of output a' }) as HTMLSelectElement;
		expect([...picker.querySelectorAll('optgroup')].map((g) => g.label)).toEqual(['Plan']);
		await fireEvent.change(picker, { target: { value: 'steps.plan.output.ids' } });
		expect(onchange.mock.lastCall![0][0].from).toBe('steps.plan.output.ids');
		expect(within(rows()[0]).getByText('list of text')).toBeTruthy();
	});

	it('removes an output', async () => {
		const onchange = live([out('a'), out('b')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove output a' }));
		expect(onchange.mock.lastCall![0].map((o: OutputDraft) => o.name)).toEqual(['b']);
	});

	it('shows each output’s problem and the server’s missing_output_source warning', () => {
		const warnings = [{ kind: 'missing_output_source', message: 'the workflow output "a" is taken from "steps.gone.answer", which is gone (the workflow has no step "gone"): choose its source again' }] as GraphWarning[];
		live([out('a', 'steps.gone.answer')], { problems: ['Its source no longer exists: choose another.'], warnings });
		expect(screen.getByTestId('output-problem').textContent).toBe('Its source no longer exists: choose another.');
		expect(screen.getByTestId('output-warning').textContent).toContain('choose its source again');
		// The gone source stays in the menu, marked, so it can be replaced.
		expect(screen.getByRole('combobox', { name: 'Source of output a' }).textContent).toContain('(no longer available)');
	});

	it('holds the add at 20 outputs, with the reason', () => {
		live(Array.from({ length: MAX_WORKFLOW_OUTPUTS }, (_, i) => out(`o${i}`)));
		expect((screen.getByRole('button', { name: 'Add an output' }) as HTMLButtonElement).disabled).toBe(true);
		expect(screen.getByText('A workflow declares at most 20 outputs.')).toBeTruthy();
	});

	it('collapsed lists the names only; read-only has nothing to edit', () => {
		const { unmount } = render(OutputsList, { outputs: [out('a', 'steps.plan.output.ids', { description: 'Ids' })], sources, problems: [null], collapsed: true, onchange: vi.fn() });
		expect(rows().map((r) => r.textContent)).toEqual(['a']);
		expect(screen.queryByRole('button')).toBeNull();
		unmount();
		render(OutputsList, { outputs: [out('a', 'steps.plan.output.ids', { description: 'Ids' })], sources, problems: ['x'], readonly: true, onchange: vi.fn() });
		expect(screen.queryByRole('button')).toBeNull();
		expect(screen.queryByRole('combobox')).toBeNull();
		expect(screen.getByText('from Ids')).toBeTruthy();
		expect(screen.queryByTestId('output-problem')).toBeNull();
	});

	it('takes 44px under a coarse pointer, with no literal colours', () => {
		expect(source).toMatch(/@media \(pointer: coarse\)[\s\S]*min-height: var\(--touch, 44px\)/);
		const style = source.slice(source.indexOf('<style>'));
		expect(style).not.toMatch(/#[0-9a-f]{3,8}\b|rgb\(|hsl\(|\bgr[ae]y\b|Canvas/i);
	});
});

describe('the inputs panel lists the outputs under the variables (IMM-3246)', () => {
	beforeEach(() => localStorage.clear());
	afterEach(cleanup);

	it('shows the outputs section after the variables, and its names collapsed', async () => {
		const outputs = { list: [out('merged')], sources, problems: [null], onchange: vi.fn() };
		render(InputsPanel, { inputs: [], used: new Set<string>(), onchange: vi.fn(), outputs });
		const panel = screen.getByRole('complementary', { name: 'Inputs' });
		const sections = [...panel.querySelectorAll('section')].map((s) => s.dataset.testid);
		expect(sections).toEqual(['variables-list', 'outputs-list']);
		await fireEvent.click(screen.getByRole('button', { name: 'Collapse inputs' }));
		expect(rows().map((r) => r.textContent)).toEqual(['merged']);
		expect(screen.queryByRole('button', { name: 'Add an output' })).toBeNull();
	});

	it('shows none in a phone’s pill', () => {
		render(InputsPanel, { inputs: [], used: new Set<string>(), onchange: vi.fn(), phone: true, outputs: { list: [out('merged')], sources, problems: [null], onchange: vi.fn() } });
		expect(screen.queryByTestId('outputs-list')).toBeNull();
	});
});
