import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import InputsPanel, { COLLAPSED_KEY } from './InputsPanel.svelte';
import source from './InputsPanel.svelte?raw';
import { MAX_INPUTS, type InputDraft } from './inputs';

const input = (id: string, name: string, extra: Partial<InputDraft> = {}): InputDraft => ({ id, name, label: name ? name[0].toUpperCase() + name.slice(1).replace(/_/g, ' ') : '', required: true, description: '', ...extra });

/** Renders the panel with a parent that keeps what it changes, as the editor page does. */
function live(inputs: InputDraft[], extra: { used?: Set<string>; readonly?: boolean; collapsible?: boolean; placeholders?: Set<string> } = {}) {
	const onchange = vi.fn();
	const props = () => ({ inputs, used: extra.used ?? new Set(inputs.map((i) => i.name)), onchange, readonly: extra.readonly, collapsible: extra.collapsible, placeholders: extra.placeholders });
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
		expect(rows()[0].textContent).toContain('Customer name');
	});

	it('drops a new input left unnamed', async () => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an input' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Input name' }), { key: 'Escape' });
		expect(onchange.mock.lastCall![0]).toEqual([input('a', 'issue')]);
		expect(onchange.mock.lastCall![2]).toBe('drop');
	});

	it('renames in place, asking for the prompts to be rewritten; the label follows a default one', async () => {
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
		expect(onchange.mock.lastCall![0][1]).toEqual(input('b', 'source', { label: 'Repository' }));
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
		await fireEvent.input(name, { target: { value: 'Has Caps' } });
		expect(name.getAttribute('aria-invalid')).toBe('false');
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(name.getAttribute('aria-invalid')).toBe('true');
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

	it('edits the label in place from the toolbar; emptied, it is the name’s again', async () => {
		const onchange = live([input('a', 'issue')]);
		const tools = screen.getByRole('toolbar', { name: 'Input issue' });
		await fireEvent.click(within(tools).getByRole('button', { name: 'Edit label of issue' }));
		const label = screen.getByRole('textbox', { name: 'Input label' });
		await fireEvent.input(label, { target: { value: ' The issue ' } });
		await fireEvent.keyDown(label, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'issue', { label: 'The issue' })]);
		await fireEvent.click(within(tools).getByRole('button', { name: 'Edit label of issue' }));
		const again = screen.getByRole('textbox', { name: 'Input label' });
		await fireEvent.input(again, { target: { value: '  ' } });
		await fireEvent.blur(again);
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'issue', { label: 'Issue' })]);
	});

	it('toggles Required', async () => {
		const onchange = live([input('a', 'issue')]);
		const required = screen.getByRole('button', { name: 'Required: issue' });
		expect(required.getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(required);
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'issue', { required: false })]);
		expect(screen.getByRole('button', { name: 'Required: issue' }).getAttribute('aria-pressed')).toBe('false');
	});

	it('edits a multi-line description: Enter adds a line, Ctrl+Enter saves, Escape cancels', async () => {
		const onchange = live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of issue' }));
		const text = screen.getByRole('textbox', { name: 'Input description' });
		expect(text.tagName).toBe('TEXTAREA');
		await fireEvent.input(text, { target: { value: 'Line one\nLine two\n' } });
		await fireEvent.keyDown(text, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.keyDown(text, { key: 'Enter', ctrlKey: true });
		expect(onchange).toHaveBeenLastCalledWith([input('a', 'issue', { description: 'Line one\nLine two' })]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of issue' }));
		const again = screen.getByRole('textbox', { name: 'Input description' });
		await fireEvent.input(again, { target: { value: 'Gone' } });
		await fireEvent.keyDown(again, { key: 'Escape' });
		expect(onchange).toHaveBeenCalledTimes(1);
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

	it('keeps the toolbar open once tapped, until a press lands outside', async () => {
		live([input('a', 'issue')]);
		expect(source).toMatch(/\.input:hover \.tools,\s*\.input:focus-within \.tools \{[^}]*opacity: 1;/);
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

	it('collapses to a rail and remembers it in this browser', async () => {
		live([input('a', 'issue')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Collapse inputs' }));
		expect(rows()).toHaveLength(0);
		expect(localStorage.getItem(COLLAPSED_KEY)).toBe('1');
		cleanup();
		live([input('a', 'issue')]);
		const rail = screen.getByRole('button', { name: 'Show inputs (1)' });
		expect(rail.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(rail);
		expect(rows()).toHaveLength(1);
		expect(localStorage.getItem(COLLAPSED_KEY)).toBeNull();
	});

	it('starts open when the browser blocks site storage, and still collapses', async () => {
		const spy = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		const set = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		try {
			live([input('a', 'issue')]);
			expect(rows()).toHaveLength(1);
			await fireEvent.click(screen.getByRole('button', { name: 'Collapse inputs' }));
			expect(rows()).toHaveLength(0);
		} finally {
			spy.mockRestore();
			set.mockRestore();
		}
	});

	it('has no collapse as a sheet', () => {
		localStorage.setItem(COLLAPSED_KEY, '1');
		live([input('a', 'issue')], { collapsible: false });
		expect(rows()).toHaveLength(1);
		expect(screen.queryByRole('button', { name: 'Collapse inputs' })).toBeNull();
	});

	it('read-only shows the inputs with nothing to edit', async () => {
		live([input('a', 'issue', { description: 'Which issue' }), input('b', 'repo')], { readonly: true, used: new Set(['issue']) });
		const panel = screen.getByRole('complementary', { name: 'Inputs' });
		expect(rows().map((r) => r.textContent)).toEqual([expect.stringContaining('issue'), expect.stringContaining('unused')]);
		expect(panel.textContent).toContain('Which issue');
		expect(within(panel).queryAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Collapse inputs']);
		expect(screen.queryByRole('toolbar')).toBeNull();
		await fireEvent.click(screen.getByText('issue'));
		expect(screen.queryByRole('textbox')).toBeNull();
	});
});
