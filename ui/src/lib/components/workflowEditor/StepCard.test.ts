import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import type { WorkflowRunStep } from '$lib/api/workflowRuns';
import { stateLabel } from '$lib/workflowRunState';
import { narrow } from '$lib/narrow.svelte';
import type { CardRun } from './runGraph';
import source from './StepCard.svelte?raw';
import StepCard from './StepCard.svelte';
import type { StepNode } from './flow';
import { PROMPT_HELP, type PromptHelp } from './prompts';
import type { ValueOption } from '$lib/workflowValues';

const step: StepNode = { id: 's1', title: 'Plan', prompt: '', outcomes: [] };

function setup(s: StepNode = step) {
	const onchange = vi.fn();
	const ondelete = vi.fn();
	render(StepCard, { step: s, onchange, ondelete });
	return { onchange, ondelete };
}

describe('StepCard (IMM-3184)', () => {
	afterEach(cleanup);

	it('has its actions, more and delete, in a panel shown on hover or focus', () => {
		const { ondelete } = setup();
		expect(source).toMatch(/\.card:hover \.actions,\s*\.card:focus-within \.actions/);
		fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
		expect(ondelete).toHaveBeenCalledOnce();
	});

	it('opens the more menu from the ellipsis', async () => {
		setup();
		const more = screen.getByRole('button', { name: 'More actions for Plan' });
		expect(more.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(more);
		expect(screen.getByRole('menu', { name: 'More actions' })).toBeTruthy();
		await fireEvent.keyDown(more, { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('turns the title into a text field on click; Enter saves, trimmed', async () => {
		const { onchange } = setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
		const input = screen.getByRole('textbox', { name: 'Step title' }) as HTMLInputElement;
		expect(input.value).toBe('Plan');
		await fireEvent.input(input, { target: { value: '  Review  ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenCalledWith({ title: 'Review' });
		expect(screen.queryByRole('textbox')).toBeNull();
	});

	it('keeps the title on Escape, and an emptied title falls back to the old one', async () => {
		const { onchange } = setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
		let input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: 'Other' } });
		await fireEvent.keyDown(input, { key: 'Escape' });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
		input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: '   ' } });
		await fireEvent.blur(input);
		expect(onchange).not.toHaveBeenCalled();
	});

	it('edits the prompt in a multi-line field that sizes itself; leaving it saves', async () => {
		const { onchange } = setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a prompt' }));
		const area = screen.getByRole('combobox', { name: 'Step prompt' }) as HTMLTextAreaElement;
		expect(area.tagName).toBe('TEXTAREA');
		expect(area.getAttribute('rows')).toBe('1');
		await fireEvent.input(area, { target: { value: 'Read the issue\nthen plan\n' } });
		expect(area.style.height).not.toBe('');
		await fireEvent.keyDown(area, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.blur(area);
		expect(onchange).toHaveBeenCalledWith({ prompt: 'Read the issue\nthen plan' });
	});

	it('shows its actions on a tap (no hover on touch) until something outside is tapped, which also closes the menu', async () => {
		setup();
		const card = screen.getByTestId('step-card');
		expect(card.classList.contains('active')).toBe(false);
		await fireEvent.pointerDown(card);
		expect(card.classList.contains('active')).toBe(true);
		expect(source).toMatch(/\.card\.active \.actions \{[^}]*opacity: 1;/);
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		await fireEvent.pointerDown(document.body);
		expect(card.classList.contains('active')).toBe(false);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('joins its outcomes under the card, and a tap on them shows the step\'s hover controls (IMM-3196)', async () => {
		const outcomes = [
			{ id: 'o1', label: 'Approved', fields: [{ id: 'f1', label: 'Summary', type: 'text' as const }] },
			{ id: 'o2', label: 'Needs changes', fields: [] }
		];
		setup({ ...step, outcomes });
		const card = screen.getByTestId('step-card');
		expect(card.classList.contains('joined')).toBe(true);
		expect(source).toMatch(/\.card\.joined \{[^}]*border-bottom-left-radius: 0;/);
		expect(screen.getAllByTestId('outcome').map((o) => o.getAttribute('aria-label'))).toEqual(['Output Approved', 'Output Needs changes']);
		expect(screen.queryByRole('button', { name: 'Add a field to Plan' })).toBeNull();
		const wrap = card.parentElement!;
		await fireEvent.pointerDown(screen.getByTestId('outcomes'));
		expect(wrap.classList.contains('active')).toBe(true);
		await fireEvent.pointerDown(document.body);
		expect(wrap.classList.contains('active')).toBe(false);
	});

	it('shows the prompt cut to three lines while not editing, and all of it in the field', async () => {
		const long = 'one\ntwo\nthree\nfour\nfive';
		setup({ ...step, prompt: long });
		expect(screen.getByTestId('prompt-text').classList.contains('clamp')).toBe(true);
		expect(source).toMatch(/\.clamp \{[^}]*-webkit-line-clamp: 3;[^}]*overflow: hidden;/);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit prompt' }));
		expect((screen.getByRole('combobox', { name: 'Step prompt' }) as HTMLTextAreaElement).value).toBe(long);
	});

	it('shows a dashed placeholder card until the step has a prompt', () => {
		setup();
		expect(screen.getByTestId('step-card').classList.contains('empty')).toBe(true);
		cleanup();
		setup({ ...step, prompt: 'Do it' });
		expect(screen.getByTestId('step-card').classList.contains('empty')).toBe(false);
		expect(screen.getByRole('button', { name: 'Edit prompt' }).textContent).toBe('Do it');
	});
});

describe('StepCard: Repeat (IMM-3194)', () => {
	afterEach(cleanup);

	it('offers Repeat in the more menu only where the step may repeat', async () => {
		const onrepeat = vi.fn();
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), onrepeat });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Repeat' }));
		expect(onrepeat).toHaveBeenCalledOnce();
		expect(screen.queryByRole('menu')).toBeNull();
		cleanup();
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		expect(screen.queryByRole('menuitem', { name: 'Repeat' })).toBeNull();
	});
});

describe('StepCard: placeholders in the prompt (IMM-3200)', () => {
	afterEach(cleanup);

	const values: ValueOption[] = [
		{ path: 'issue', group: 'Workflow inputs', label: 'Issue', type: 'text', source: 'input' },
		{ path: 'branch', group: 'Workflow inputs', label: 'Branch', type: 'text', source: 'input' },
		{ path: 'steps.plan.answer', group: 'Plan', label: 'Answer chosen', type: 'text', source: 'step' }
	];

	function mount(prompt: string, extra: { readonly?: boolean; inputCount?: number } = {}) {
		const onchange = vi.fn();
		const help: PromptHelp = { values: () => values, inputCount: () => extra.inputCount ?? 2 };
		render(StepCard, { props: { step: { ...step, prompt }, onchange, ondelete: vi.fn(), readonly: extra.readonly }, context: new Map([[PROMPT_HELP, help]]) });
		return { onchange };
	}

	const chips = () => [...screen.getByTestId('prompt-text').querySelectorAll('.chip')].map((c) => [c.textContent, c.getAttribute('data-kind')]);

	it('shows each placeholder as a chip: input, step value, or red, the rest as plain text', () => {
		const prompt = 'Fix {{ issue }} after {{steps.plan.answer}} for {{Customer Name}}, {{ghost}}, {{steps.gone.answer}} and {{item.title}}';
		mount(prompt);
		// The red chips' reasons are visually hidden text, read with the button as its description.
		const shown = screen.getByTestId('prompt-text').cloneNode(true) as HTMLElement;
		shown.querySelectorAll('.visually-hidden').forEach((n) => n.remove());
		expect(shown.textContent).toBe(prompt);
		expect([...screen.getByTestId('prompt-text').querySelectorAll('.visually-hidden')].map((n) => n.textContent)).toEqual([' (not an input name)', ' (not an input)', ' (not an earlier step’s value)', ' (not an input name)']);
		expect(screen.getByRole('button', { name: 'Edit prompt' }).getAttribute('aria-describedby')).toBe(screen.getByTestId('prompt-text').id);
		expect(chips()).toEqual([
			['{{ issue }}', 'input'],
			['{{steps.plan.answer}}', 'step'],
			['{{Customer Name}}', 'invalid'],
			['{{ghost}}', 'unknown'],
			['{{steps.gone.answer}}', 'unknown'],
			['{{item.title}}', 'invalid']
		]);
		const kinds = [...screen.getByTestId('prompt-text').querySelectorAll('.chip')].map((c) => c.className.split(' ').find((x) => ['input', 'value', 'bad'].includes(x)));
		expect(kinds).toEqual(['input', 'value', 'bad', 'bad', 'bad', 'bad']);
		expect(source).toMatch(/\.chip\.bad \{[^}]*color: var\(--red\);/);
		expect(source).toMatch(/\.chip\.input \{[^}]*var\(--wf-input, var\(--tone-green\)\)/);
		// A valid name no input declares, under the cap: it is made on the prompt's next change.
		expect(screen.getByText(/No input is called \{\{ghost\}\}; edit the prompt to add it\./)).toBeTruthy();
		// The clamp still applies.
		expect(screen.getByTestId('prompt-text').classList.contains('clamp')).toBe(true);
	});

	it('says what the item placeholders of a body step are (IMM-3226)', () => {
		const help: PromptHelp = {
			values: () => [
				...values,
				{ path: 'item', group: 'Item', label: 'Item', type: 'text', source: 'item' },
				{ path: 'item_index', group: 'Item', label: 'Item index', type: 'number', source: 'item' }
			],
			inputCount: () => 2
		};
		render(StepCard, { props: { step: { ...step, prompt: '{{item}} {{item.title}} {{item_index}} {{steps.plan.answer}}' }, onchange: vi.fn(), ondelete: vi.fn() }, context: new Map([[PROMPT_HELP, help]]) });
		const titles = [...screen.getByTestId('prompt-text').querySelectorAll('.chip')].map((c) => c.getAttribute('title'));
		expect(titles).toEqual(['The for-each’s item this run is for', 'title of the for-each’s item', 'The place of the item in the for-each’s list, from 0', 'A value of an earlier step']);
	});

	it('blames the 20-input cap for an undeclared name only at the cap (IMM-3200)', () => {
		mount('{{ghost}}', { inputCount: 20 });
		expect(screen.getByText(/No input is called \{\{ghost\}\}: a workflow takes at most 20 inputs\./)).toBeTruthy();
	});

	it('builds nodes, never HTML, from the prompt', () => {
		mount('<b>bold</b> {{issue}} <img src=x onerror=alert(1)>');
		const text = screen.getByTestId('prompt-text');
		expect(text.querySelector('b, img')).toBeNull();
		expect(text.textContent).toBe('<b>bold</b> {{issue}} <img src=x onerror=alert(1)>');
	});

	it('fixes an invalid placeholder in one tap, everywhere in the prompt', async () => {
		const { onchange } = mount('Hi {{Customer Name}} and {{ Customer Name }}; {{2x}} {{!!}}');
		expect(screen.queryByRole('button', { name: /Use \{\{\}\}/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Use {{customer_name}}' }));
		expect(onchange).toHaveBeenCalledWith({ prompt: 'Hi {{customer_name}} and {{customer_name}}; {{2x}} {{!!}}' });
		await fireEvent.click(screen.getByRole('button', { name: 'Use {{v2x}}' }));
		expect(onchange).toHaveBeenLastCalledWith({ prompt: 'Hi {{Customer Name}} and {{ Customer Name }}; {{v2x}} {{!!}}' });
	});

	it('shows chips but no fix when read-only', () => {
		mount('{{Customer Name}} {{issue}}', { readonly: true });
		expect(chips()).toEqual([
			['{{Customer Name}}', 'invalid'],
			['{{issue}}', 'input']
		]);
		expect(screen.queryByRole('button', { name: /Use/ })).toBeNull();
	});

	/** Types `text` into the field with the caret at `caret` (default the end), as the browser would. */
	async function type(box: HTMLTextAreaElement, text: string, caret = text.length) {
		box.value = text;
		box.setSelectionRange(caret, caret);
		await fireEvent.input(box);
	}

	async function open(prompt = '') {
		const out = mount(prompt);
		await fireEvent.click(screen.getByRole('button', { name: prompt ? 'Edit prompt' : 'Add a prompt' }));
		return { ...out, box: screen.getByRole('combobox', { name: 'Step prompt' }) as HTMLTextAreaElement };
	}

	it('typing {{ lists the inputs and earlier steps’ values, filtered as more is typed', async () => {
		const { box } = await open();
		expect(box.getAttribute('aria-autocomplete')).toBe('list');
		expect(box.getAttribute('aria-expanded')).toBe('false');
		await type(box, 'Fix {{');
		expect(box.getAttribute('aria-expanded')).toBe('true');
		const options = screen.getAllByRole('option');
		expect(options.map((o) => o.textContent)).toEqual([
			expect.stringContaining('{{issue}}'),
			expect.stringContaining('{{branch}}'),
			expect.stringContaining('Plan: Answer chosen')
		]);
		expect(box.getAttribute('aria-activedescendant')).toBe(options[0].id);
		expect(box.getAttribute('aria-controls')).toBe(screen.getByRole('listbox').id);
		await type(box, 'Fix {{br');
		expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual([expect.stringContaining('{{branch}}')]);
		await type(box, 'Fix {{zz');
		expect(screen.queryByRole('option')).toBeNull();
	});

	it('arrows move, Enter or Tab inserts, and a }} after the caret is reused', async () => {
		const { box, onchange } = await open();
		await type(box, 'Fix {{');
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		expect(box.getAttribute('aria-activedescendant')).toBe(screen.getAllByRole('option')[1].id);
		await fireEvent.keyDown(box, { key: 'ArrowUp' });
		await fireEvent.keyDown(box, { key: 'ArrowUp' });
		expect(box.getAttribute('aria-activedescendant')).toBe(screen.getAllByRole('option')[2].id);
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('Fix {{steps.plan.answer}}');
		expect(screen.queryByRole('option')).toBeNull();
		await type(box, 'a {{is}} b', 6);
		await fireEvent.keyDown(box, { key: 'Tab' });
		expect(box.value).toBe('a {{issue}} b');
		// Picking does not commit: the prompt is still being edited.
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('combobox', { name: 'Step prompt' })).toBe(box);
	});

	it('a tap on an option inserts it and keeps editing', async () => {
		const { box, onchange } = await open('Hello ');
		await type(box, 'Hello {{');
		const option = screen.getAllByRole('option')[1];
		expect((await fireEvent.pointerDown(option)) === false).toBe(true);
		await fireEvent.click(option);
		expect(box.value).toBe('Hello {{branch}}');
		expect(onchange).not.toHaveBeenCalled();
	});

	it('Escape closes the list only; a second Escape cancels the edit', async () => {
		const { box, onchange } = await open();
		await type(box, '{{');
		await fireEvent.keyDown(box, { key: 'Escape' });
		await fireEvent.keyUp(box, { key: 'Escape' });
		expect(screen.queryByRole('option')).toBeNull();
		expect(screen.getByRole('combobox', { name: 'Step prompt' })).toBe(box);
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(screen.queryByRole('combobox')).toBeNull();
		expect(onchange).not.toHaveBeenCalled();
	});

	it('Ctrl+Enter commits even with the list open', async () => {
		const { box, onchange } = await open();
		await type(box, 'Ask {{is');
		expect(box.getAttribute('aria-expanded')).toBe('true');
		await fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
		expect(onchange).toHaveBeenCalledWith({ prompt: 'Ask {{is' });
	});
});

describe('StepCard in run mode (IMM-3213)', () => {
	afterEach(cleanup);

	const runOf = (state: CardRun['state'], rounds = 1, extra: Partial<WorkflowRunStep> = {}): CardRun => {
		const last = { id: 'x-1', seq: 0, step_id: 's1', status: 'running', started_at: '2026-12-11T10:00:00Z', ...extra } as WorkflowRunStep;
		return { serverId: 's1', state, label: stateLabel[state], rounds, executions: [last], last, view: { state, count: rounds, answer: '', error: '', chosen: [] } };
	};
	const menu = createRawSnippet((s: () => StepNode, c: () => CardRun) => ({ render: () => `<p data-testid="menu-body">${s().title}: ${c().label}</p>` }));

	it('is read-only and shows its state, the time so far while running, and the round', () => {
		render(StepCard, { step: { ...step, prompt: 'Do it' }, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('running', 2), now: Date.parse('2026-12-11T10:00:09Z'), runMenu: menu });
		const card = screen.getByTestId('step-card');
		expect(card.dataset.runState).toBe('running');
		expect(screen.queryByRole('button', { name: 'Edit title: Plan' })).toBeNull();
		expect(screen.queryByTestId('step-actions')).toBeNull();
		const badge = screen.getByTestId('run-badge');
		expect(badge.getAttribute('aria-label')).toBe('Plan: Running, round 2. Show run details');
		expect(badge.textContent).toContain('9s');
		expect(screen.getByTestId('run-rounds').textContent).toBe('×2');
	});

	it.each([
		['finished', 'Done'],
		['failed', 'Failed'],
		['cancelled', 'Cancelled'],
		['waiting', 'Waiting for approval'],
		['skipped', 'Not reached'],
		['pending', 'Not started']
	] as const)('marks a %s step', (state, label) => {
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf(state), runMenu: menu });
		expect(screen.getByTestId('step-card').dataset.runState).toBe(state);
		expect(screen.getByTestId('run-badge').getAttribute('aria-label')).toBe(`Plan: ${label}. Show run details`);
		if (state === 'waiting') expect(screen.getByTestId('run-badge').textContent).toContain('Needs answer');
		expect(screen.queryByTestId('run-rounds')).toBeNull();
	});

	it('shows the run menu on hover, on focus, and pinned by a click; Escape closes it', async () => {
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('finished'), runMenu: menu });
		expect(screen.queryByTestId('menu-body')).toBeNull();
		const root = screen.getByTestId('step-card').parentElement!;
		await fireEvent.pointerEnter(root, { pointerType: 'mouse' });
		expect(screen.getByRole('region', { name: 'Run details for Plan' }).textContent).toBe('Plan: Done');
		vi.useFakeTimers();
		try {
			await fireEvent.pointerLeave(root, { pointerType: 'mouse' });
			await vi.advanceTimersByTimeAsync(200);
		} finally {
			vi.useRealTimers();
		}
		expect(screen.queryByTestId('menu-body')).toBeNull();
		const badge = screen.getByTestId('run-badge');
		await fireEvent.click(badge);
		expect(screen.getByTestId('menu-body')).toBeTruthy();
		expect(badge.getAttribute('aria-expanded')).toBe('true');
		await fireEvent.keyDown(badge, { key: 'Escape' });
		expect(screen.queryByTestId('menu-body')).toBeNull();
	});

	it('opens the run menu as a sheet on a phone tap', async () => {
		narrow.current = true;
		try {
			render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('finished'), runMenu: menu });
			await fireEvent.pointerDown(screen.getByTestId('step-card'));
			const sheet = screen.getByRole('dialog', { name: 'Run details for Plan' });
			expect(within(sheet).getByTestId('menu-body').textContent).toBe('Plan: Done');
			// A tap inside the sheet keeps it.
			await fireEvent.pointerDown(within(sheet).getByTestId('menu-body'));
			expect(screen.getByRole('dialog')).toBeTruthy();
			await fireEvent.click(within(sheet).getByRole('button', { name: 'Close run details' }));
			expect(screen.queryByRole('dialog')).toBeNull();
		} finally {
			narrow.current = false;
		}
	});

	it('keeps the menu open when the badge is pressed and clicked (pointerdown, then click)', async () => {
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('finished'), runMenu: menu });
		const badge = screen.getByTestId('run-badge');
		await fireEvent.pointerDown(badge);
		await fireEvent.click(badge);
		expect(screen.getByRole('region', { name: 'Run details for Plan' })).toBeTruthy();
		expect(badge.getAttribute('aria-expanded')).toBe('true');
		// A second press and click closes it.
		await fireEvent.pointerDown(badge);
		await fireEvent.click(badge);
		expect(screen.queryByTestId('menu-body')).toBeNull();
	});

	it('on a phone, the badge opens the sheet and it stays open; focus goes to Close, and back to the badge on close', async () => {
		narrow.current = true;
		try {
			render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('finished'), runMenu: menu });
			const badge = screen.getByTestId('run-badge');
			badge.focus();
			await fireEvent.pointerDown(badge);
			await fireEvent.click(badge);
			const sheet = screen.getByRole('dialog', { name: 'Run details for Plan' });
			const close = within(sheet).getByRole('button', { name: 'Close run details' });
			await vi.waitFor(() => expect(document.activeElement).toBe(close));
			await fireEvent.click(close);
			expect(screen.queryByRole('dialog')).toBeNull();
			expect(document.activeElement).toBe(badge);
		} finally {
			narrow.current = false;
		}
	});

	it('sets not reached apart from not started: its own glyph and a dashed outline', () => {
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('skipped'), runMenu: menu });
		expect(screen.getByTestId('run-glyph-skipped')).toBeTruthy();
		cleanup();
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('pending'), runMenu: menu });
		expect(screen.queryByTestId('run-glyph-skipped')).toBeNull();
		expect(source).toMatch(/\.card\[data-run-state='skipped'\] \{\s*border-style: dashed;/);
	});

	it('hangs the run menu to the left of a card near the right edge, and to the right otherwise', async () => {
		const width = window.innerWidth;
		const rect = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect');
		const offset = vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(320);
		try {
			window.innerWidth = 1000;
			rect.mockReturnValue({ left: 700, right: 900, top: 0, bottom: 80, width: 200, height: 80, x: 700, y: 0, toJSON: () => ({}) });
			render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('finished'), runMenu: menu });
			const badge = screen.getByTestId('run-badge');
			await fireEvent.click(badge);
			await vi.waitFor(() => expect(screen.getByRole('region', { name: 'Run details for Plan' }).classList.contains('left')).toBe(true));
			cleanup();
			rect.mockReturnValue({ left: 100, right: 300, top: 0, bottom: 80, width: 200, height: 80, x: 100, y: 0, toJSON: () => ({}) });
			render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), readonly: true, run: runOf('finished'), runMenu: menu });
			await fireEvent.click(screen.getByTestId('run-badge'));
			expect(screen.getByRole('region', { name: 'Run details for Plan' }).classList.contains('left')).toBe(false);
		} finally {
			rect.mockRestore();
			offset.mockRestore();
			window.innerWidth = width;
		}
	});

	it('spins its progress ring and pulses a waiting gate only without reduced motion', () => {
		expect(source).toMatch(/@media \(prefers-reduced-motion: reduce\) \{\s*\.run-badge \.ring,\s*\.card\[data-run-state='waiting'\] \{\s*animation: none;/);
	});
});

describe('StepCard: an approval gate (IMM-3230)', () => {
	afterEach(cleanup);

	const values: ValueOption[] = [
		{ path: 'issue', group: 'Workflow inputs', label: 'Issue', type: 'text', source: 'input' },
		{ path: 'steps.build.answer', group: 'Build', label: 'Answer chosen', type: 'text', source: 'step' },
		{ path: 'steps.build.output.url', group: 'Build', label: 'URL', type: 'text', source: 'step' }
	];
	const gate = (extra: Partial<StepNode> = {}): StepNode => ({
		id: 'g1',
		title: 'Sign off',
		prompt: 'Ship {{issue}}?',
		kind: 'approval',
		outcomes: [
			{ id: 'o1', label: 'Approve', fields: [] },
			{ id: 'o2', label: 'Request changes', fields: [] }
		],
		showOutputs: [],
		gateFields: [],
		...extra
	});

	/** IMM-3230: the card with the page's help, re-rendered with each change as the page would. */
	function mount(s: StepNode = gate(), extra: { readonly?: boolean; repeats?: boolean; saved?: Record<string, string> } = {}) {
		let current = s;
		const onchange = vi.fn();
		const help: PromptHelp = { values: () => values, inputCount: () => 1, savedName: (id) => extra.saved?.[id] };
		const view = render(StepCard, { props: { step: current, onchange, ondelete: vi.fn(), readonly: extra.readonly, repeats: extra.repeats }, context: new Map([[PROMPT_HELP, help]]) });
		onchange.mockImplementation((change: Partial<StepNode>) => {
			current = { ...current, ...change };
			void view.rerender({ step: current, onchange, ondelete: vi.fn(), readonly: extra.readonly, repeats: extra.repeats });
		});
		return { onchange, now: () => current };
	}

	it('reads as an Approval: its glyph and label, its own colour, the same card frame', () => {
		mount();
		const card = screen.getByTestId('step-card');
		expect(card.dataset.kind).toBe('approval');
		expect(card.classList.contains('gate')).toBe(true);
		expect(screen.getByTestId('step-kind').textContent?.trim()).toBe('Approval');
		expect(screen.getByTestId('step-kind').querySelector('svg')).toBeTruthy();
		expect(source).toMatch(/\.card\.gate \{\s*border-left-color: var\(--wf-gate, var\(--tone-orange\)\);/);
	});

	it('edits the message in place, its placeholders chips as a prompt’s', async () => {
		const { onchange } = mount();
		expect([...screen.getByTestId('prompt-text').querySelectorAll('.chip')].map((c) => c.getAttribute('data-kind'))).toEqual(['input']);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit message' }));
		const box = screen.getByRole('combobox', { name: 'Gate message' });
		await fireEvent.input(box, { target: { value: 'Ship {{issue}} to {{region}}?' } });
		await fireEvent.blur(box);
		expect(onchange).toHaveBeenCalledWith({ prompt: 'Ship {{issue}} to {{region}}?' });
		expect(screen.getByText(/No input is called \{\{region\}\}; edit the message to add it\./)).toBeTruthy();
	});

	it('shows its answers under it, adds one, and keeps the last: it has no remove', async () => {
		const { onchange, now } = mount();
		const answers = screen.getByTestId('gate-answers');
		expect(within(answers).getAllByTestId('outcome').map((o) => o.getAttribute('aria-label'))).toEqual(['Answer Approve', 'Answer Request changes']);
		// IMM-3230: no field under an answer: a gate's fields are shared.
		expect(within(answers).queryByRole('button', { name: /Add a field/ })).toBeNull();
		await fireEvent.click(within(answers).getByRole('button', { name: 'Remove answer Request changes' }));
		expect(now().outcomes.map((o) => o.label)).toEqual(['Approve']);
		expect(within(screen.getByTestId('gate-answers')).queryByRole('button', { name: /Remove answer/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Sign off' }));
		const name = await screen.findByRole('textbox', { name: 'Answer name' });
		await fireEvent.input(name, { target: { value: 'Hold' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(now().outcomes.map((o) => o.label)).toEqual(['Approve', 'Hold']);
		expect(onchange.mock.calls.some(([, unnamed]) => unnamed === 'add')).toBe(true);
	});

	it('adds a field the person fills in from its menu, and refuses Comment with the reason shown', async () => {
		const { now } = mount();
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Sign off' }));
		expect(screen.queryByRole('menuitem', { name: 'Add an output' })).toBeNull();
		expect(screen.queryByRole('menuitem', { name: 'Remove all outputs' })).toBeNull();
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Add a field' }));
		const name = await screen.findByRole('textbox', { name: 'Field name' });
		await fireEvent.input(name, { target: { value: 'Comment' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(screen.getByRole('alert').textContent).toMatch(/already keeps the person’s comment/);
		expect(name.getAttribute('aria-invalid')).toBe('true');
		await fireEvent.input(name, { target: { value: 'Risk' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(now().gateFields!.map((f) => f.label)).toEqual(['Risk']);
		expect(now().outcomes.every((o) => o.fields.length === 0)).toBe(true);
		expect(within(screen.getByTestId('gate-fields')).getAllByTestId('output-field')).toHaveLength(1);
	});

	it('checks a saved field’s saved name, not its label: notes relabelled Comment is kept, a saved comment refused', async () => {
		const { now } = mount(gate({ gateFields: [{ id: 'f1', label: 'Notes', type: 'text' }] }), { saved: { f1: 'notes' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Notes, Text' }));
		const name = await screen.findByRole('textbox', { name: 'Field name' });
		await fireEvent.input(name, { target: { value: 'Comment' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(screen.queryByRole('alert')).toBeNull();
		expect(now().gateFields!.map((f) => f.label)).toEqual(['Comment']);
	});

	it('says every answer continues in a plain row, and not as a Repeat’s last step, where they choose', () => {
		mount();
		expect(screen.getByTestId('gate-continues').textContent).toBe('Every answer continues to the next step');
		cleanup();
		mount(gate(), { repeats: true });
		expect(screen.queryByTestId('gate-continues')).toBeNull();
	});

	it('picks an output to show from the earlier steps’ outputs, or takes a typed one it checks, and removes one', async () => {
		const { now } = mount();
		await fireEvent.click(screen.getByRole('button', { name: 'Show an output to the person answering Sign off' }));
		const pick = screen.getByRole('combobox', { name: 'Pick an output to show' }) as HTMLSelectElement;
		// IMM-3230: only outputs: a step's answer is not one.
		expect([...pick.options].map((o) => o.value)).toEqual(['', 'steps.build.output.url']);
		await fireEvent.change(pick, { target: { value: 'steps.build.output.url' } });
		expect(now().showOutputs).toEqual(['steps.build.output.url']);
		expect(within(screen.getByTestId('gate-shown')).getByTestId('gate-shown-output').textContent).toContain('Build: URL');

		await fireEvent.click(screen.getByRole('button', { name: 'Show an output to the person answering Sign off' }));
		const path = screen.getByRole('textbox', { name: 'Output path to show' });
		await fireEvent.input(path, { target: { value: 'steps.build.answer' } });
		await fireEvent.keyDown(path, { key: 'Enter' });
		expect(screen.getByRole('alert').textContent).toMatch(/earlier output/);
		await fireEvent.input(path, { target: { value: 'steps.lint.output' } });
		await fireEvent.keyDown(path, { key: 'Enter' });
		expect(now().showOutputs).toEqual(['steps.build.output.url', 'steps.lint.output']);

		await fireEvent.click(screen.getByRole('button', { name: 'Stop showing steps.build.output.url' }));
		expect(now().showOutputs).toEqual(['steps.lint.output']);
	});

	it('offers no more outputs to show once it shows 10', () => {
		mount(gate({ showOutputs: Array.from({ length: 10 }, (_, i) => `steps.s${i}.output`) }));
		expect(screen.queryByRole('button', { name: /Show an output/ })).toBeNull();
	});

	it('read-only shows its message, outputs, fields and answers with nothing to edit', () => {
		mount(gate({ showOutputs: ['steps.build.output.url'], gateFields: [{ id: 'f1', label: 'Risk', type: 'number' }] }), { readonly: true });
		expect(screen.getByTestId('step-kind').textContent?.trim()).toBe('Approval');
		expect(screen.getByTestId('gate-shown-output').textContent).toContain('Build: URL');
		expect(screen.getByTestId('gate-fields').textContent).toContain('Risk');
		expect(screen.getByTestId('gate-answers').textContent).toContain('Request changes');
		// IMM-3250: the answers' nodes stay, focusable, with no menu.
		const buttons = screen.queryAllByRole('button').filter((b) => !b.classList.contains('run-badge'));
		expect(buttons.map((b) => [b.getAttribute('aria-label'), b.getAttribute('aria-disabled')])).toEqual([
			['Output Approve', 'true'],
			['Output Request changes', 'true']
		]);
	});
});
