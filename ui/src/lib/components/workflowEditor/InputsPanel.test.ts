import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import InputsPanel, { COLLAPSED_KEY } from './InputsPanel.svelte';
import source from './InputsPanel.svelte?raw';
import { MAX_INPUTS, type InputDraft } from './inputs';

const input = (id: string, name: string, extra: Partial<InputDraft> = {}): InputDraft => ({ id, name, label: name ? name[0].toUpperCase() + name.slice(1).replace(/_/g, ' ') : '', required: true, description: '', ...extra });

/** Renders the panel with a parent that keeps what it changes, as the editor page does. */
function live(inputs: InputDraft[], extra: { used?: Set<string>; readonly?: boolean; startCollapsed?: boolean; phone?: boolean; placeholders?: Set<string> } = {}) {
	const onchange = vi.fn();
	const props = () => ({ inputs, used: extra.used ?? new Set(inputs.map((i) => i.name)), onchange, readonly: extra.readonly, startCollapsed: extra.startCollapsed, phone: extra.phone, placeholders: extra.placeholders });
	const view = render(InputsPanel, props());
	onchange.mockImplementation((next: InputDraft[]) => {
		inputs = next;
		view.rerender(props());
	});
	return onchange;
}

const rows = () => screen.queryAllByTestId('input-row');

describe('the inputs panel of the new editor (IMM-3199)', () => {
	beforeEach(() => localStorage.clear());
	afterEach(cleanup);

	it('adds an input from + Input, required, and names it with a label from the name', async () => {
		const onchange = live([]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		// IMM-3201: the blank add is marked, so the page keeps it and its name as one undo entry; the name is not.
		expect(onchange.mock.lastCall![2]).toBe('add');
		const name = await screen.findByRole('textbox', { name: 'Input name' });
		expect(document.activeElement).toBe(name);
		await fireEvent.input(name, { target: { value: 'customer_name' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		const last = onchange.mock.lastCall!;
		expect(last[0]).toEqual([{ id: expect.any(String), name: 'customer_name', label: 'Customer name', required: true, description: '' }]);
		// A new input is no rename: nothing to rewrite.
		expect(last[1]).toBeUndefined();
		expect(last[2]).toBeUndefined();
		expect(rows()[0].textContent).toContain('customer_name');
		// IMM-3209: the name is the only identifier shown; the label is not.
		expect(rows()[0].textContent).not.toContain('Customer name');
	});

	it('drops a new input left unnamed', async () => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Input name' }), { key: 'Escape' });
		expect(onchange.mock.lastCall![0]).toEqual([input('a', 'issue')]);
		expect(onchange.mock.lastCall![2]).toBe('drop');
	});

	it('renames in place, asking for the prompts to be rewritten; the label is set from the new name (IMM-3209)', async () => {
		const onchange = live([input('a', 'issue'), input('b', 'repo', { label: 'Repository' })]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		const name = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(name, { target: { value: 'ticket' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'ticket'), input('b', 'repo', { label: 'Repository' })], { from: 'issue', to: 'ticket' });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: repo' }));
		const repo = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(repo, { target: { value: 'source' } });
		await fireEvent.blur(repo);
		expect(onchange.mock.lastCall![0][1]).toEqual(input('b', 'source', { label: 'Source' }));
	});

	it('keeps a label set by hand elsewhere until the input is renamed (IMM-3209)', async () => {
		const onchange = live([input('a', 'repo', { label: 'Repository' })]);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Required: repo' }));
		expect(onchange.mock.lastCall![0][0]).toEqual(input('a', 'repo', { label: 'Repository', required: false }));
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of repo' }));
		const text = screen.getByRole('textbox', { name: 'Input description' });
		await fireEvent.input(text, { target: { value: 'Which repo' } });
		await fireEvent.blur(text);
		expect(onchange.mock.lastCall![0][0].label).toBe('Repository');
		// Committing the same name is no rename: the label stays.
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: repo' }));
		await fireEvent.keyDown(screen.getByRole('textbox', { name: 'Input name' }), { key: 'Enter' });
		expect(onchange).toHaveBeenCalledTimes(2);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: repo' }));
		const name = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(name, { target: { value: 'source_repo' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(onchange.mock.lastCall![0][0]).toEqual(input('a', 'source_repo', { label: 'Source repo', required: false, description: 'Which repo' }));
	});

	it.each([
		['Customer email', 'customer_email', 'Customer email'],
		['2nd step', 'v2nd_step', 'V2nd step'],
		['ünïcode', 'unicode', 'Unicode'],
		['Café crème', 'cafe_creme', 'Cafe creme'],
		['done?!', 'done', 'Done'],
		['  --Ticket ID--  ', 'ticket_id', 'Ticket id']
	])('sanitizes the name %j as it is committed, to %s (IMM-3209)', async (typed, name, label) => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		const box = await screen.findByRole('textbox', { name: 'Input name' });
		await fireEvent.input(box, { target: { value: typed } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange.mock.lastCall![0][1]).toEqual({ id: expect.any(String), name, label, required: true, description: '' });
		expect(screen.getByRole('button', { name: `Edit input name: ${name}` })).toBeTruthy();
	});

	it.each(['a__b', 'name_'])('keeps a valid stored name %j as typed: focused and left, or Enter, is no write (IMM-3209)', async (name) => {
		const onchange = live([input('a', name)]);
		await fireEvent.click(screen.getByRole('button', { name: `Edit input name: ${name}` }));
		await fireEvent.blur(screen.getByRole('textbox', { name: 'Input name' }));
		await fireEvent.click(screen.getByRole('button', { name: `Edit input name: ${name}` }));
		await fireEvent.keyDown(screen.getByRole('textbox', { name: 'Input name' }), { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('button', { name: `Edit input name: ${name}` })).toBeTruthy();
	});

	it.each(['日本語', '!!!'])('refuses %j, which sanitizes to nothing, in red with a hidden reason (IMM-3209)', async (typed) => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		onchange.mockClear();
		const box = await screen.findByRole('textbox', { name: 'Input name' });
		await fireEvent.input(box, { target: { value: typed } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		// A new input is not dropped: it stays open, red, as typed.
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('textbox', { name: 'Input name' })).toBe(box);
		expect((box as HTMLInputElement).value).toBe(typed);
		expect(box.getAttribute('aria-invalid')).toBe('true');
		const reason = document.getElementById(box.getAttribute('aria-describedby')!)!;
		expect(reason.textContent).toBe('Use letters a to z or digits');
		expect(reason.classList.contains('visually-hidden')).toBe(true);
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(onchange.mock.lastCall![2]).toBe('drop');
		onchange.mockClear();
		// A named one is not restored silently either.
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		const again = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(again, { target: { value: typed } });
		await fireEvent.keyDown(again, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(again.getAttribute('aria-invalid')).toBe('true');
		expect(document.getElementById(again.getAttribute('aria-describedby')!)!.textContent).toBe('Use letters a to z or digits');
	});

	it('cancels a name left blank: a new input is dropped, a named one keeps its name', async () => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		const box = await screen.findByRole('textbox', { name: 'Input name' });
		await fireEvent.input(box, { target: { value: '  ' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange.mock.lastCall![0]).toEqual([input('a', 'issue')]);
		expect(onchange.mock.lastCall![2]).toBe('drop');
		onchange.mockClear();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		const again = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(again, { target: { value: '' } });
		await fireEvent.keyDown(again, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('button', { name: 'Edit input name: issue' })).toBeTruthy();
	});

	it('refuses a name another input has, or the server would, in red with a hidden reason', async () => {
		const onchange = live([input('a', 'issue'), input('b', 'repo')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		const name = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(name, { target: { value: 'repo' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(name.getAttribute('aria-invalid')).toBe('true');
		const reason = document.getElementById(name.getAttribute('aria-describedby')!)!;
		expect(reason.textContent).toBe('Another input is called that');
		expect(reason.classList.contains('visually-hidden')).toBe(true);
		expect(source).toMatch(/\.edit\[aria-invalid='true'\] \{[^}]*border-color: var\(--red\);[^}]*color: var\(--red\);/);
		// IMM-3209: a clash after sanitizing is red too, showing the name as it would be saved.
		await fireEvent.input(name, { target: { value: 'Repo!' } });
		expect(name.getAttribute('aria-invalid')).toBe('false');
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(name.getAttribute('aria-invalid')).toBe('true');
		expect((name as HTMLInputElement).value).toBe('repo');
		expect(onchange).not.toHaveBeenCalled();
		// Leaving a refused name keeps the old one.
		await fireEvent.blur(name);
		expect(screen.queryByRole('textbox', { name: 'Input name' })).toBeNull();
		expect(screen.getByRole('button', { name: 'Edit input name: issue' })).toBeTruthy();
		expect(onchange).not.toHaveBeenCalled();
	});

	it('refuses renaming onto a placeholder the prompts already use, but names a new input after one', async () => {
		const onchange = live([input('a', 'issue')], { placeholders: new Set(['issue', 'repo']) });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		const name = screen.getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(name, { target: { value: 'repo' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(name.getAttribute('aria-invalid')).toBe('true');
		expect(document.getElementById(name.getAttribute('aria-describedby')!)!.textContent).toBe('Prompts already use {{repo}}');
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.keyDown(name, { key: 'Escape' });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		const fresh = await screen.findByRole('textbox', { name: 'Input name' });
		await fireEvent.input(fresh, { target: { value: 'repo' } });
		await fireEvent.keyDown(fresh, { key: 'Enter' });
		expect(onchange.mock.lastCall![0].map((i: InputDraft) => i.name)).toEqual(['issue', 'repo']);
	});

	it('Required is a checkbox on the row: one change, saved at once (IMM-3209)', async () => {
		const onchange = live([input('a', 'issue')]);
		const required = screen.getByRole('checkbox', { name: 'Required: issue' }) as HTMLInputElement;
		expect(required.checked).toBe(true);
		await fireEvent.click(required);
		expect(onchange).toHaveBeenCalledTimes(1);
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'issue', { required: false })]);
		expect((screen.getByRole('checkbox', { name: 'Required: issue' }) as HTMLInputElement).checked).toBe(false);
		// No Label / Required / Description toolbar any more.
		expect(screen.queryByRole('toolbar')).toBeNull();
		expect(screen.queryByRole('button', { name: /Edit label/ })).toBeNull();
	});

	it('shows a muted placeholder for an empty description and the description itself when set (IMM-3209)', () => {
		live([input('a', 'issue'), input('b', 'repo', { description: 'Which repo' })]);
		const empty = screen.getByRole('button', { name: 'Edit description of issue' });
		expect(empty.textContent).toBe('Add a description');
		expect(empty.classList.contains('unset')).toBe(true);
		const set = screen.getByRole('button', { name: 'Edit description of repo' });
		expect(set.textContent).toBe('Which repo');
		expect(set.classList.contains('unset')).toBe(false);
	});

	it('edits a multi-line description: Shift+Enter adds a line, Enter saves, Escape cancels (IMM-3275)', async () => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of issue' }));
		const text = screen.getByRole('textbox', { name: 'Input description' });
		expect(text.tagName).toBe('TEXTAREA');
		await fireEvent.input(text, { target: { value: 'Line one\nLine two\n' } });
		await fireEvent.keyDown(text, { key: 'Enter', shiftKey: true });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.keyDown(text, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'issue', { description: 'Line one\nLine two' })]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of issue' }));
		const again = screen.getByRole('textbox', { name: 'Input description' });
		await fireEvent.input(again, { target: { value: 'Gone' } });
		await fireEvent.keyDown(again, { key: 'Escape' });
		expect(onchange).toHaveBeenCalledTimes(1);
		expect(screen.getByRole('button', { name: 'Edit description of issue' }).textContent).toBe('Line one\nLine two');
	});

	it('removes an input', async () => {
		const onchange = live([input('a', 'issue'), input('b', 'repo')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove input issue' }));
		expect(onchange).toHaveBeenLastCalledWith([input('b', 'repo')]);
	});

	it('dims an input no prompt uses as unused, keeping its remove', async () => {
		live([input('a', 'issue'), input('b', 'repo')], { used: new Set(['issue']) });
		const [issue, repo] = rows();
		expect(issue.classList.contains('unused')).toBe(false);
		expect(repo.classList.contains('unused')).toBe(true);
		expect(repo.textContent).toContain('unused');
		expect(within(repo).getByRole('button', { name: 'Remove input repo' })).toBeTruthy();
	});

	it('shows remove on hover, focus or a tap, kept until a press lands outside', async () => {
		live([input('a', 'issue')]);
		expect(source).toMatch(/\.input\.selected \.remove,\s*\.input:hover \.remove,\s*\.input:focus-within \.remove \{[^}]*opacity: 1;[^}]*pointer-events: auto;/);
		const row = rows()[0];
		await fireEvent.pointerDown(row);
		expect(row.classList.contains('selected')).toBe(true);
		await fireEvent.pointerDown(document.body);
		expect(row.classList.contains('selected')).toBe(false);
	});

	it('cannot add a 21st input', async () => {
		const many = Array.from({ length: MAX_INPUTS }, (_, i) => input(`i${i}`, `input_${i}`));
		const onchange = live(many);
		const add = screen.getByRole('button', { name: 'Add an input' }) as HTMLButtonElement;
		expect(add.disabled).toBe(true);
		await fireEvent.click(add);
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByText(`A workflow takes at most ${MAX_INPUTS} inputs.`)).toBeTruthy();
	});

	it('collapses to one line per input name and remembers it in this browser (IMM-3209)', async () => {
		live([input('a', 'issue', { description: 'Which issue' }), input('b', 'repo')], { used: new Set(['issue']) });
		await fireEvent.click(screen.getByRole('button', { name: 'Collapse inputs' }));
		expect(rows().map((r) => r.textContent)).toEqual(['issue', 'repo']);
		expect(rows()[1].classList.contains('unused')).toBe(true);
		// Collapsed: names only, nothing to edit.
		const panel = screen.getByRole('complementary', { name: 'Inputs' });
		expect(panel.textContent).not.toContain('Which issue');
		expect(within(panel).queryAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Expand inputs (2)']);
		expect(within(panel).queryByRole('checkbox')).toBeNull();
		expect(localStorage.getItem(COLLAPSED_KEY)).toBe('1');
		cleanup();
		live([input('a', 'issue')]);
		const expand = screen.getByRole('button', { name: 'Expand inputs (1)' });
		expect(expand.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(expand);
		expect(screen.getByRole('button', { name: 'Collapse inputs' }).getAttribute('aria-expanded')).toBe('true');
		expect(screen.getByRole('button', { name: 'Edit input name: issue' })).toBeTruthy();
		expect(localStorage.getItem(COLLAPSED_KEY)).toBeNull();
	});

	it('adding an input expands the panel and starts naming it', async () => {
		live([input('a', 'issue')], { startCollapsed: true });
		expect(screen.queryByRole('button', { name: 'Add an input' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Expand inputs (1)' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		expect(await screen.findByRole('textbox', { name: 'Input name' })).toBeTruthy();
	});

	it('starts expanded when the browser blocks site storage, and still collapses', async () => {
		const spy = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		const set = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		try {
			live([input('a', 'issue')]);
			expect(screen.getByRole('button', { name: 'Edit input name: issue' })).toBeTruthy();
			await fireEvent.click(screen.getByRole('button', { name: 'Collapse inputs' }));
			expect(screen.queryByRole('button', { name: 'Edit input name: issue' })).toBeNull();
			expect(screen.getByRole('button', { name: 'Expand inputs (1)' })).toBeTruthy();
		} finally {
			spy.mockRestore();
			set.mockRestore();
		}
	});

	it('starts collapsed when asked (a phone), whatever this browser remembers (IMM-3209)', () => {
		live([input('a', 'issue')], { startCollapsed: true });
		expect(rows().map((r) => r.textContent)).toEqual(['issue']);
		expect(screen.getByRole('button', { name: 'Expand inputs (1)' })).toBeTruthy();
	});

	it('on a phone starts as a pill with no names; the toggle controls the list; the choice is not stored (IMM-3209)', async () => {
		localStorage.setItem('other', 'x');
		live([input('a', 'issue'), input('b', 'repo')], { phone: true });
		const panel = screen.getByRole('complementary', { name: 'Inputs' });
		expect(panel.classList.contains('pill')).toBe(true);
		expect(rows()).toHaveLength(0);
		expect(panel.textContent).not.toContain('issue');
		const expand = screen.getByRole('button', { name: 'Expand inputs (2)' });
		expect(source).toMatch(/\.pill \.collapse::after \{[^}]*inset: 0;/);
		await fireEvent.click(expand);
		expect(panel.classList.contains('pill')).toBe(false);
		const toggle = screen.getByRole('button', { name: 'Collapse inputs' });
		const list = screen.getByRole('list', { name: 'Workflow inputs' });
		expect(toggle.getAttribute('aria-controls')).toBe(list.id);
		expect(list.id).not.toBe('');
		await fireEvent.click(toggle);
		expect(panel.classList.contains('pill')).toBe(true);
		// A phone's collapse does not make the desktop start collapsed.
		expect(localStorage.getItem(COLLAPSED_KEY)).toBeNull();
		cleanup();
		live([input('a', 'issue')]);
		expect(screen.getByRole('button', { name: 'Collapse inputs' })).toBeTruthy();
	});

	it('collapsed on a desktop still lists the names, the toggle controlling that list (IMM-3209)', () => {
		live([input('a', 'issue')], { startCollapsed: true });
		const panel = screen.getByRole('complementary', { name: 'Inputs' });
		expect(panel.classList.contains('pill')).toBe(false);
		expect(screen.getByRole('button', { name: 'Expand inputs (1)' }).getAttribute('aria-controls')).toBe(screen.getByRole('list', { name: 'Workflow inputs' }).id);
	});

	it('read-only shows the inputs with nothing to edit', async () => {
		live([input('a', 'issue', { description: 'Which issue' }), input('b', 'repo')], { readonly: true, used: new Set(['issue']) });
		const panel = screen.getByRole('complementary', { name: 'Inputs' });
		expect(rows().map((r) => r.textContent)).toEqual([expect.stringContaining('issue'), expect.stringContaining('unused')]);
		expect(panel.textContent).toContain('Which issue');
		expect(within(panel).queryAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Collapse inputs']);
		expect(within(panel).queryByRole('checkbox')).toBeNull();
		expect(panel.textContent).toContain('required');
		expect(panel.textContent).not.toContain('Add a description');
		await fireEvent.click(screen.getByText('issue'));
		expect(screen.queryByRole('textbox')).toBeNull();
	});

	// IMM-3209 (owner 2026-12-11): one look for an input's name in every view, so one class carries it.
	it('gives the name the same class in the collapsed, expanded, editing and read-only views', async () => {
		const hooked = () => Array.from(document.querySelectorAll('.input-name')).map((e) => e.textContent?.trim());
		live([input('a', 'issue')], { startCollapsed: true });
		expect(hooked()).toEqual(['issue']);
		await fireEvent.click(screen.getByRole('button', { name: 'Expand inputs (1)' }));
		expect(hooked()).toEqual(['issue']);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit input name: issue' }));
		expect(screen.getByRole('textbox', { name: 'Input name' }).classList.contains('input-name')).toBe(true);
		cleanup();
		live([input('a', 'issue')], { readonly: true });
		expect(hooked()).toEqual(['issue']);
		// The look is one rule, not a font set separately per view.
		expect(source.match(/font-family: var\(--font-mono\)/g)).toHaveLength(1);
	});
});
