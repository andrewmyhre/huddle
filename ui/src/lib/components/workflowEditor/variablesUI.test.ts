import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import Outcomes from './Outcomes.svelte';
import StepCard from './StepCard.svelte';
import TemplateField from './TemplateField.svelte';
import stepCardSource from './StepCard.svelte?raw';
import templateFieldSource from './TemplateField.svelte?raw';
import InputsPanel, { type VariableRow } from './InputsPanel.svelte';
import { PROMPT_HELP, type PromptHelp } from './prompts';
import type { Outcome, OutputFieldDraft, StepNode } from './flow';
import type { InputDraft } from './inputs';
import type { ValueOption } from '$lib/workflowValues';

// IMM-3234: the promote toggle, the yield toggle it excludes, variable chips and the Variables list.

const field = (id: string, label: string, extra: Partial<OutputFieldDraft> = {}): OutputFieldDraft => ({ id, label, type: 'text', ...extra });
const implicit = (...fields: OutputFieldDraft[]): Outcome[] => [{ id: 'o0', label: null, fields }];

/** Outcomes with the promote toggle; `problem` answers for every field. */
function live(outcomes: Outcome[], opts: { problem?: string; blocked?: string; saved?: string[] } = {}) {
	const onchange = vi.fn();
	const variables = {
		name: (id: string) => (id === 'a' ? 'summary' : 'notes'),
		problem: () => opts.problem ?? '',
		blocked: opts.blocked ?? '',
		saved: (id: string) => (opts.saved ?? []).includes(id)
	};
	const props = () => ({ stepTitle: 'Plan', outcomes, onchange, variables });
	const view = render(Outcomes, props());
	onchange.mockImplementation((next: Outcome[]) => {
		outcomes = next;
		view.rerender(props());
	});
	return onchange;
}

describe('the promote toggle on a field (IMM-3234)', () => {
	afterEach(cleanup);

	it('promotes a field and shows its {{name}}; pressed again it stops', async () => {
		const onchange = live(implicit(field('a', 'Summary'), field('b', 'Notes')));
		const toggle = screen.getByRole('button', {
			name: 'Make Summary a variable'
		});
		expect(toggle.getAttribute('aria-pressed')).toBe('false');
		await fireEvent.click(toggle);
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Summary', { variable: true }), field('b', 'Notes')));
		expect(screen.getByRole('button', { name: 'Make Summary a variable' }).getAttribute('aria-pressed')).toBe('true');
		const mark = screen.getByTestId('variable-mark');
		expect(mark.textContent).toBe('{{summary}}');
		expect(mark.getAttribute('title')).toBe('Variable: later steps read it as {{summary}}');

		await fireEvent.click(screen.getByRole('button', { name: 'Make Summary a variable' }));
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Summary'), field('b', 'Notes')));
		expect(screen.queryByTestId('variable-mark')).toBeNull();
	});

	it('stopping drops the pinned name of a field never saved, and keeps a saved one’s', async () => {
		const onchange = live(implicit(field('a', 'Summary', { variable: true, name: 'summary' }), field('b', 'Notes', { variable: true, name: 'notes' })), {
			saved: ['b']
		});
		await fireEvent.click(screen.getByRole('button', { name: 'Make Summary a variable' }));
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Summary'), field('b', 'Notes', { variable: true, name: 'notes' })));
		await fireEvent.click(screen.getByRole('button', { name: 'Make Notes a variable' }));
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Summary'), field('b', 'Notes', { name: 'notes' })));
	});

	it('refuses a clash in place, in the server’s words, and changes nothing', async () => {
		const words = 'output field "summary" cannot be a variable: the workflow has an input named "summary"';
		const onchange = live(implicit(field('a', 'Summary')), { problem: words });
		await fireEvent.click(screen.getByRole('button', { name: 'Make Summary a variable' }));
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('alert').textContent).toBe(words);
	});

	it('is disabled on a yielding step, saying why', async () => {
		const onchange = live(implicit(field('a', 'Summary')), {
			blocked: 'A step that yields cannot promote its output fields: turn yield off to make a variable.'
		});
		const toggle = screen.getByRole('button', {
			name: 'Make Summary a variable'
		});
		expect(toggle.getAttribute('aria-disabled')).toBe('true');
		expect(toggle.getAttribute('title')).toMatch(/A step that yields cannot promote its output fields/);
		await fireEvent.click(toggle);
		expect(onchange).not.toHaveBeenCalled();
	});

	it('has no toggle without the page’s rules (a card on its own)', () => {
		render(Outcomes, {
			stepTitle: 'Plan',
			outcomes: implicit(field('a', 'Summary')),
			onchange: vi.fn()
		});
		expect(screen.queryByRole('button', { name: 'Make Summary a variable' })).toBeNull();
	});
});

/** A step card in a for-each body, with the page's help. */
function card(step: StepNode, values: ValueOption[] = [], problem = '') {
	const onchange = vi.fn();
	const onyield = vi.fn();
	const help: PromptHelp = {
		values: () => values,
		inputCount: () => 0,
		variableNames: () => new Set(['summary', 'note']),
		variableProblem: () => problem
	};
	render(StepCard, {
		props: { step, onchange, ondelete: vi.fn(), onyield },
		context: new Map([[PROMPT_HELP, help]])
	});
	return { onchange, onyield };
}

describe('yield and promote exclude each other on a card (IMM-3234)', () => {
	afterEach(cleanup);

	it('disables yield on a promoting step, saying why', async () => {
		const { onyield } = card({
			id: 's',
			title: 'Draft',
			prompt: '',
			outcomes: implicit(field('a', 'Summary', { variable: true, name: 'summary' }))
		});
		const toggle = screen.getByRole('button', { name: 'Yield Draft' });
		expect(toggle.getAttribute('aria-disabled')).toBe('true');
		expect(toggle.getAttribute('title')).toBe('A step that promotes a variable cannot yield: turn its variable off to yield.');
		await fireEvent.click(toggle);
		expect(onyield).not.toHaveBeenCalled();
	});

	it('disables promote on a yielding step, saying why, and yield stays free to turn off', async () => {
		const { onyield } = card({
			id: 's',
			title: 'Draft',
			prompt: '',
			yield: true,
			outcomes: implicit(field('a', 'Summary'))
		});
		expect(screen.getByRole('button', { name: 'Make Summary a variable' }).getAttribute('title')).toMatch(/turn yield off/);
		await fireEvent.click(screen.getByRole('button', { name: 'Yield Draft' }));
		expect(onyield).toHaveBeenCalledWith(false);
	});

	it('refuses renaming a promoted field onto a clashing name, in the server’s words', async () => {
		const words = 'output field "note" cannot be a variable: step "Write" already promotes a variable named "note"';
		const { onchange } = card(
			{
				id: 's',
				title: 'Draft',
				prompt: '',
				outcomes: implicit(field('a', 'Summary', { variable: true, name: 'summary' }))
			},
			[],
			words
		);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Summary, Text' }));
		const box = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(box, { target: { value: 'Note' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('alert').textContent).toBe(words);
	});
});

describe('variable chips (IMM-3234)', () => {
	afterEach(cleanup);

	/** The CSS rule a component gives a selector, from its source. */
	const rule = (source: string, selector: string) => new RegExp(`\\n\\t${selector.replace(/\./g, '\\.')} \\{([^}]*)\\}`).exec(source)?.[1] ?? '';

	it('marks a variable chip with a dotted underline besides its colour, in the prompt and in a mapping', () => {
		for (const source of [stepCardSource, templateFieldSource]) {
			expect(rule(source, '.chip.variable')).toMatch(/text-decoration: underline dotted/);
			expect(rule(source, '.chip.input')).not.toMatch(/dotted/);
		}
	});

	it('says a mapping’s variable chip is one, and names an unreadable variable as such', () => {
		const help: PromptHelp = { values: () => [], inputCount: () => 0, variableNames: () => new Set(['summary', 'note']) };
		const values: ValueOption[] = [{ path: 'summary', group: 'Variables', label: 'Summary (from Plan)', type: 'text', source: 'variable' }];
		render(TemplateField, {
			props: { id: 'm', label: 'Value of topic', value: '{{summary}} and {{note}}', values, readonly: true, onchange: vi.fn() },
			context: new Map([[PROMPT_HELP, help]])
		});
		const chips = [...document.querySelectorAll('.chip')] as HTMLElement[];
		expect(chips.map((c) => c.dataset.kind)).toEqual(['variable', 'unknown']);
		expect(chips[0].title).toBe('Variable summary: Summary (from Plan)');
		expect(chips[0].nextElementSibling?.classList.contains('visually-hidden')).toBe(true);
		expect(chips[0].nextElementSibling?.textContent).toBe(' (variable)');
		expect(chips[1].title).toBe('Variable note is set by a step that does not run before this one');
	});

	it('draws a variable it can read as a variable chip saying so, one it can’t as red, and creates no input note for either', () => {
		const values: ValueOption[] = [
			{
				path: 'summary',
				group: 'Variables',
				label: 'Summary (from Plan)',
				type: 'text',
				source: 'variable'
			}
		];
		card(
			{
				id: 's',
				title: 'Ship',
				prompt: 'Ship {{summary}} with {{note}} for {{issue}}',
				outcomes: []
			},
			values
		);
		const chips = [...screen.getByTestId('prompt-text').querySelectorAll('.chip')] as HTMLElement[];
		expect(chips.map((c) => c.dataset.kind)).toEqual(['variable', 'unknown', 'unknown']);
		expect(chips[0].className).toContain('variable');
		expect(chips[0].title).toBe('Variable summary: Summary (from Plan)');
		expect(chips[1].title).toBe('Variable note is set by a step that does not run before this one');
		// Not by colour alone: a screen reader hears it is a variable.
		expect(chips[0].nextElementSibling?.classList.contains('visually-hidden')).toBe(true);
		expect(chips[0].nextElementSibling?.textContent).toBe(' (variable)');
		expect(screen.getByTestId('prompt-text').textContent).toContain('{{summary}} (variable)');
		// Only the name no variable has is offered as an input.
		expect(screen.getByText(/No input is called/).textContent).toContain('{{issue}}');
		expect(screen.getByText(/No input is called/).textContent).not.toContain('{{note}}');
	});
});

const input = (id: string, name: string): InputDraft => ({
	id,
	name,
	label: name,
	required: true,
	description: ''
});
const variables: VariableRow[] = [
	{
		name: 'summary',
		stepId: 'plan',
		fieldId: 'f-summary',
		step: 'Plan',
		field: 'Summary',
		description: 'What it found',
		forEach: null
	},
	{
		name: 'note',
		stepId: 'draft',
		fieldId: 'f-note',
		step: 'Draft',
		field: 'Note',
		description: '',
		forEach: 'For each item'
	}
];

describe('the Variables list under the inputs (IMM-3234)', () => {
	beforeEach(() => localStorage.clear());
	afterEach(cleanup);

	it('lists each variable expanded: name, step and field (a press finds the step), its description and its for-each', async () => {
		const onlocate = vi.fn();
		render(InputsPanel, {
			inputs: [input('i1', 'issue')],
			used: new Set(['issue']),
			onchange: vi.fn(),
			variables,
			onlocate
		});
		const list = screen.getByTestId('variables-list');
		expect(within(list).getByRole('heading', { name: /Variables/ })).toBeTruthy();
		const rows = within(list).getAllByTestId('variable-row');
		expect(rows.map((r) => r.querySelector('.var-name')?.textContent)).toEqual(['summary', 'note']);
		// The same monospace look as an input's name.
		expect(rows[0].querySelector('.var-name')?.classList.contains('input-name')).toBe(true);
		expect(rows[0].textContent).toContain('from Plan · Summary');
		expect(rows[0].textContent).toContain('What it found');
		expect(rows[1].textContent).toContain('in the body of For each item');
		await fireEvent.click(
			within(rows[1]).getByRole('button', {
				name: 'Show step Draft, where note comes from'
			})
		);
		expect(onlocate).toHaveBeenCalledWith('draft');
	});

	it('lists the names only collapsed, as the inputs, and nothing in a phone’s pill', async () => {
		const { unmount } = render(InputsPanel, {
			inputs: [input('i1', 'issue')],
			used: new Set(['issue']),
			onchange: vi.fn(),
			variables,
			startCollapsed: true
		});
		const rows = within(screen.getByTestId('variables-list')).getAllByTestId('variable-row');
		expect(rows.map((r) => r.textContent?.trim())).toEqual(['summary', 'note']);
		expect(screen.queryByRole('button', { name: /Show step/ })).toBeNull();
		unmount();
		render(InputsPanel, {
			inputs: [],
			used: new Set<string>(),
			onchange: vi.fn(),
			variables,
			phone: true
		});
		expect(screen.queryByTestId('variables-list')).toBeNull();
	});

	it('says there are none when expanded with no variable, and hides the heading collapsed', () => {
		const { unmount } = render(InputsPanel, {
			inputs: [],
			used: new Set<string>(),
			onchange: vi.fn(),
			variables: []
		});
		expect(screen.getByTestId('variables-list').textContent).toContain('No variables');
		unmount();
		render(InputsPanel, {
			inputs: [],
			used: new Set<string>(),
			onchange: vi.fn(),
			variables: [],
			startCollapsed: true
		});
		expect(screen.queryByTestId('variables-list')).toBeNull();
	});

	it('refuses an input named as a variable, in the server’s words', async () => {
		const onchange = vi.fn();
		render(InputsPanel, {
			inputs: [input('i1', 'issue')],
			used: new Set(['issue']),
			onchange,
			variables
		});
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		const box = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(box, { target: { value: 'summary' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(box.getAttribute('aria-invalid')).toBe('true');
		expect(document.getElementById(box.getAttribute('aria-describedby')!)?.textContent).toBe(
			'input "summary" has the name of a variable that step "Plan" promotes: rename one of them'
		);
	});
});
