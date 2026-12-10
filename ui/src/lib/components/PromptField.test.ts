import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import PromptField from './PromptField.svelte';
import type { PromptSuggestion } from '$lib/promptPlaceholders';

// The prompt box with `{{` suggestions (IMM-3180).
const suggestions: PromptSuggestion[] = [
	{ name: 'issue', label: 'Issue id', description: 'The Linear id' },
	{ name: 'branch', label: 'Branch', description: '' }
];

afterEach(cleanup);

function mount(value = '', list = suggestions) {
	render(PromptField, { props: { id: 'p', value, suggestions: list } });
	return screen.getByRole('combobox') as HTMLTextAreaElement;
}
/** Types `text` into the box with the caret at `caret` (default the end), as the browser would. */
async function type(box: HTMLTextAreaElement, text: string, caret = text.length) {
	box.value = text;
	box.setSelectionRange(caret, caret);
	await fireEvent.input(box);
}

describe('the prompt field', () => {
	it('is a combobox wired to a listbox and stays closed until {{ is typed', async () => {
		const box = mount();
		expect(box.getAttribute('aria-autocomplete')).toBe('list');
		expect(box.getAttribute('aria-expanded')).toBe('false');
		expect(box.getAttribute('aria-controls')).toBe('p-suggestions');
		await type(box, 'hello');
		expect(screen.queryByRole('option')).toBeNull();
	});

	it('typing {{ lists every variable with its label and description', async () => {
		const box = mount();
		await type(box, 'Fix {{');
		expect(box.getAttribute('aria-expanded')).toBe('true');
		const options = screen.getAllByRole('option');
		expect(options).toHaveLength(2);
		expect(options[0].textContent).toContain('Issue id');
		expect(options[0].textContent).toContain('The Linear id');
		expect(box.getAttribute('aria-activedescendant')).toBe(options[0].id);
		expect(options[0].getAttribute('aria-selected')).toBe('true');
	});

	it('narrows the list as more is typed and closes when nothing matches', async () => {
		const box = mount();
		await type(box, '{{br');
		expect(screen.getAllByRole('option').map((o) => o.textContent)).toEqual([expect.stringContaining('Branch')]);
		await type(box, '{{zz');
		expect(screen.queryByRole('option')).toBeNull();
		expect(box.getAttribute('aria-expanded')).toBe('false');
	});

	it('arrow keys move the highlight and Enter inserts the chosen variable with its braces', async () => {
		const box = mount();
		await type(box, 'Fix {{');
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		expect(box.getAttribute('aria-activedescendant')).toBe(screen.getAllByRole('option')[1].id);
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('Fix {{branch}}');
		expect(screen.queryByRole('option')).toBeNull();
	});

	it('Tab also picks, and a }} already after the caret is not doubled', async () => {
		const box = mount();
		await type(box, 'a {{is}} b', 6);
		await fireEvent.keyDown(box, { key: 'Tab' });
		expect(box.value).toBe('a {{issue}} b');
	});

	it('picking inside an existing placeholder replaces all of it', async () => {
		const box = mount();
		await type(box, 'a {{is}} b', 6);
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('a {{issue}} b');
		expect(box.selectionStart).toBe(11);
	});

	it('ignores keys while an IME is composing', async () => {
		const box = mount();
		await type(box, '{{');
		await fireEvent.keyDown(box, { key: 'Enter', isComposing: true });
		expect(box.value).toBe('{{');
		expect(screen.getAllByRole('option')).toHaveLength(2);
	});

	it('does not insert past maxlength', async () => {
		render(PromptField, { props: { id: 'q', value: '', suggestions, maxlength: 6 } });
		const box = screen.getByRole('combobox') as HTMLTextAreaElement;
		await type(box, '{{');
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('{{');
	});

	it('re-tracks the caret on keyup', async () => {
		const box = mount();
		box.value = 'x {{is';
		box.setSelectionRange(6, 6);
		await fireEvent.keyUp(box, { key: 'ArrowRight' });
		expect(screen.getAllByRole('option').length).toBeGreaterThan(0);
		box.setSelectionRange(1, 1);
		await fireEvent.keyUp(box, { key: 'ArrowLeft' });
		expect(screen.queryByRole('option')).toBeNull();
	});

	it('a click on an option picks it', async () => {
		const box = mount();
		await type(box, '{{');
		await fireEvent.click(screen.getAllByRole('option')[0]);
		expect(box.value).toBe('{{issue}}');
	});

	it('Escape closes the list without leaving the field, and leaves the keystroke to the list only', async () => {
		const box = mount();
		await type(box, '{{');
		const outer = vi.fn();
		document.body.addEventListener('keydown', outer);
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(screen.queryByRole('option')).toBeNull();
		expect(outer).not.toHaveBeenCalled();
		// Closed, so Escape now goes on to whatever holds the field (a dialog).
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(outer).toHaveBeenCalled();
		document.body.removeEventListener('keydown', outer);
	});

	it('Enter is left alone while no list is open', async () => {
		const box = mount();
		await type(box, 'plain');
		expect(await fireEvent.keyDown(box, { key: 'Enter' })).toBe(true);
	});

	it('warns about a placeholder naming no input, and not about a known one', async () => {
		const box = mount('Use {{issue}} and {{nope}}.');
		expect(screen.getByText(/No input is named/).textContent).toContain('{{nope}}');
		expect(screen.getByText(/No input is named/).textContent).not.toContain('{{issue}}');
		expect(box.getAttribute('aria-describedby')).toBe('p-unknown');
		await type(box, 'Use {{issue}}.');
		expect(screen.queryByText(/No input is named/)).toBeNull();
		expect(box.getAttribute('aria-describedby')).toBeNull();
	});

	it('with no variables offered, typing {{ opens nothing and every placeholder is flagged', async () => {
		const box = mount('', []);
		await type(box, '{{x}}');
		expect(screen.queryByRole('option')).toBeNull();
		expect(screen.getByText(/No input is named/)).toBeTruthy();
	});
});

describe('the values menu (IMM-3178)', () => {
	const values = [
		{ path: 'issue', group: 'Workflow inputs', label: 'Issue id', type: 'text', source: 'input' },
		{ path: 'steps.split.output.ids', group: 'Split', label: 'Ids', type: 'text_list', source: 'step' }
	] as never[];
	it('lists the values grouped, inserts the chosen one at the caret and resets the menu', async () => {
		render(PromptField, { props: { id: 'p', value: 'Fix  now', values } });
		const box = document.getElementById('p') as HTMLTextAreaElement;
		box.focus();
		box.setSelectionRange(4, 4);
		const menu = screen.getByLabelText('Insert value') as HTMLSelectElement;
		expect([...menu.querySelectorAll('optgroup')].map((g) => g.label)).toEqual(['Workflow inputs', 'Split']);
		await fireEvent.change(menu, { target: { value: 'steps.split.output.ids' } });
		expect(box.value).toBe('Fix {{steps.split.output.ids}} now');
		expect(menu.value).toBe('');
	});
	it('feeds the {{ list from the same values and closes the braces after a dotted path', async () => {
		render(PromptField, { props: { id: 'p', value: '', values } });
		const box = document.getElementById('p') as HTMLTextAreaElement;
		await type(box, 'Do {{steps.sp');
		const options = within(screen.getByRole('listbox')).getAllByRole('option');
		expect(options).toHaveLength(1);
		expect(options[0].textContent).toContain('Split: Ids');
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('Do {{steps.split.output.ids}}');
	});
	it('shows no menu when no values are given', () => {
		render(PromptField, { props: { id: 'p', value: '', suggestions } });
		expect(screen.queryByLabelText('Insert value')).toBeNull();
	});
});
