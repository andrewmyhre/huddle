import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import EditorSearch from './EditorSearch.svelte';
import EditorToolbar from './EditorToolbar.svelte';

/** IMM-3256: the editor's search field and the toolbar's Search button. */
describe('editor search field (IMM-3256)', () => {
	afterEach(cleanup);

	const base = { count: 0, index: 0, onnext: vi.fn(), onprev: vi.fn(), onclose: vi.fn() };

	it('is not drawn closed, and takes focus as it opens', async () => {
		const view = render(EditorSearch, { ...base, open: false });
		expect(screen.queryByRole('searchbox', { name: 'Search this workflow' })).toBeNull();
		await view.rerender({ ...base, open: true });
		const field = await screen.findByRole('searchbox', { name: 'Search this workflow' });
		await waitFor(() => expect(document.activeElement).toBe(field));
	});

	it('slides back up when closed, then goes', async () => {
		const view = render(EditorSearch, { ...base, open: true });
		await screen.findByRole('searchbox');
		await view.rerender({ ...base, open: false });
		expect(screen.getByTestId('editor-search').classList.contains('closed')).toBe(true);
		await waitFor(() => expect(screen.queryByTestId('editor-search')).toBeNull());
	});

	it('says n of m in a polite live region, No matches, and nothing for no query', async () => {
		const view = render(EditorSearch, { ...base, open: true, query: '', count: 0 });
		const count = screen.getByTestId('editor-search-count');
		expect(count.getAttribute('role')).toBe('status');
		expect(count.getAttribute('aria-live')).toBe('polite');
		expect(count.textContent).toBe('');
		await view.rerender({ ...base, open: true, query: 'plan', count: 3, index: 1 });
		expect(count.textContent).toBe('2 of 3');
		await view.rerender({ ...base, open: true, query: 'zzz', count: 0 });
		expect(count.textContent).toBe('No matches');
	});

	it('goes to the next match on Enter and the previous on Shift+Enter, or by the arrow buttons', async () => {
		const onnext = vi.fn();
		const onprev = vi.fn();
		render(EditorSearch, { ...base, open: true, query: 'a', count: 2, onnext, onprev });
		const field = screen.getByRole('searchbox');
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect(onnext).toHaveBeenCalledTimes(1);
		await fireEvent.keyDown(field, { key: 'Enter', shiftKey: true });
		expect(onprev).toHaveBeenCalledTimes(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Next match' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Previous match' }));
		expect(onnext).toHaveBeenCalledTimes(2);
		expect(onprev).toHaveBeenCalledTimes(2);
	});

	it('clears and closes on the X and on Esc', async () => {
		const onclose = vi.fn();
		render(EditorSearch, { ...base, open: true, query: 'a', onclose });
		await fireEvent.click(screen.getByRole('button', { name: 'Clear and close search' }));
		expect(onclose).toHaveBeenCalledTimes(1);
		await fireEvent.keyDown(screen.getByRole('searchbox'), { key: 'Escape' });
		expect(onclose).toHaveBeenCalledTimes(2);
	});

	it('reports each keystroke for the debounce', async () => {
		const oninput = vi.fn();
		render(EditorSearch, { ...base, open: true, oninput });
		await fireEvent.input(screen.getByRole('searchbox'), { target: { value: 'pl' } });
		expect(oninput).toHaveBeenCalledTimes(1);
	});
});

describe('the toolbar’s Search button (IMM-3256)', () => {
	afterEach(cleanup);

	const toolbar = { canUndo: false, canRedo: false, status: { kind: 'idle' } as const, onundo: vi.fn(), onredo: vi.fn(), onretry: vi.fn() };

	it('sits left of Undo, says whether the field is open, and toggles it', async () => {
		const ontoggle = vi.fn();
		const view = render(EditorToolbar, { ...toolbar, search: { open: false, controls: 'f', ontoggle } });
		const buttons = screen.getAllByRole('button');
		expect(buttons.map((b) => b.getAttribute('aria-label'))).toEqual(['Search', 'Undo', 'Redo']);
		expect(buttons[0].getAttribute('aria-expanded')).toBe('false');
		expect(buttons[0].getAttribute('aria-keyshortcuts')).toBe('Control+F Meta+F');
		await fireEvent.click(buttons[0]);
		expect(ontoggle).toHaveBeenCalledTimes(1);
		await view.rerender({ ...toolbar, search: { open: true, controls: 'f', ontoggle } });
		expect(screen.getByRole('button', { name: 'Search' }).getAttribute('aria-expanded')).toBe('true');
		expect(screen.getByRole('button', { name: 'Search' }).getAttribute('aria-controls')).toBe('f');
	});

	it('is all there is with edits off (read-only)', () => {
		render(EditorToolbar, { ...toolbar, edits: false, search: { open: false, controls: 'f', ontoggle: vi.fn() } });
		expect(screen.getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Search']);
		expect(screen.queryByTestId('save-status')).toBeNull();
	});
});
