import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { tick } from 'svelte';
import type { ItemView } from '$lib/workflowRunState';
import ItemStrip from './ItemStrip.svelte';
import stripSrc from './ItemStrip.svelte?raw';

// IMM-3229: a for-each's items in run mode, one pill each, picking whose child run the body shows.

const items: ItemView[] = [
	{ index: 0, runID: 'k0', status: 'finished', item: 'alpha' },
	{ index: 1, runID: 'k1', status: 'running', item: 'a rather long item that is cut on its pill' },
	{ index: 2, status: 'pending' },
	{ index: 3, runID: 'k3', status: 'failed', item: '{"id":4}' }
];

/** The strip with its selection held as the page holds it: a pick re-renders it selected. */
function strip(selected: number | undefined, phone = false) {
	const onselect = vi.fn();
	const r = render(ItemStrip, { items, selected, label: 'Items of Each issue', phone, onselect });
	onselect.mockImplementation((i: number) => r.rerender({ items, selected: i, label: 'Items of Each issue', phone, onselect }));
	return { onselect };
}
const pills = () => screen.getAllByRole('option');

describe('ItemStrip (IMM-3229)', () => {
	afterEach(cleanup);

	it('shows one pill per item: its number, its state as a glyph and in words, and its item, whole in the tooltip', () => {
		strip(1);
		expect(screen.getByRole('listbox', { name: 'Items of Each issue' })).toBeTruthy();
		expect(pills().map((p) => p.textContent?.replace(/\s+/g, ' ').trim())).toEqual(['1 ✓ alpha', '2 ● a rather long item that is cut on its pill', '3 ○', '4 ✗ {"id":4}']);
		expect(pills().map((p) => p.getAttribute('aria-label'))).toEqual(['Item 1, done: alpha', 'Item 2, running: a rather long item that is cut on its pill', 'Item 3, not started', 'Item 4, failed: {"id":4}']);
		expect(pills()[1].title).toBe('2: a rather long item that is cut on its pill');
		expect(pills()[2].hasAttribute('title')).toBe(false);
		expect(pills().map((p) => p.dataset.itemState)).toEqual(['finished', 'running', 'pending', 'failed']);
		expect(pills().map((p) => p.getAttribute('aria-selected'))).toEqual(['false', 'true', 'false', 'false']);
	});

	it('picks an item on a click', async () => {
		const { onselect } = strip(1);
		await fireEvent.click(pills()[3]);
		expect(onselect).toHaveBeenCalledWith(3);
		expect(pills()[3].getAttribute('aria-selected')).toBe('true');
	});

	it('is one tab stop on the selected pill, and the arrow keys, Home and End move the selection and focus', async () => {
		const { onselect } = strip(1);
		expect(pills().map((p) => p.tabIndex)).toEqual([-1, 0, -1, -1]);
		pills()[1].focus();
		await fireEvent.keyDown(pills()[1], { key: 'ArrowRight' });
		await tick();
		expect(onselect).toHaveBeenLastCalledWith(2);
		expect(document.activeElement).toBe(pills()[2]);
		expect(pills().map((p) => p.tabIndex)).toEqual([-1, -1, 0, -1]);
		await fireEvent.keyDown(pills()[2], { key: 'End' });
		await tick();
		expect(onselect).toHaveBeenLastCalledWith(3);
		expect(document.activeElement).toBe(pills()[3]);
		// The ends hold.
		await fireEvent.keyDown(pills()[3], { key: 'ArrowRight' });
		await tick();
		expect(onselect).toHaveBeenLastCalledWith(3);
		await fireEvent.keyDown(pills()[3], { key: 'Home' });
		await tick();
		expect(onselect).toHaveBeenLastCalledWith(0);
		expect(document.activeElement).toBe(pills()[0]);
		await fireEvent.keyDown(pills()[0], { key: 'ArrowLeft' });
		await tick();
		expect(onselect).toHaveBeenLastCalledWith(0);
		// Other keys do nothing.
		const calls = onselect.mock.calls.length;
		await fireEvent.keyDown(pills()[0], { key: 'a' });
		expect(onselect).toHaveBeenCalledTimes(calls);
	});

	it('with nothing selected, Tab lands on the first pill', () => {
		strip(undefined);
		expect(pills().map((p) => p.tabIndex)).toEqual([0, -1, -1, -1]);
		expect(pills().every((p) => p.getAttribute('aria-selected') === 'false')).toBe(true);
	});

	it('is one scrolling line at 390px: the strip scrolls, the pills keep their size, a phone narrows the labels', () => {
		strip(1, true);
		const list = screen.getByTestId('item-strip');
		expect(list.classList.contains('item-strip')).toBe(true);
		expect(list.classList.contains('phone')).toBe(true);
		expect(list.getAttribute('aria-orientation')).toBe('horizontal');
		expect(pills().every((p) => p.classList.contains('item-pill'))).toBe(true);
		// A pill is a full touch target, as the editor's other controls.
		expect(stripSrc).toMatch(/\.item-pill \{[^}]*min-height: var\(--touch, 44px\);/);
		expect(screen.getAllByText(/alpha|rather long/).every((t) => t.classList.contains('item-text'))).toBe(true);
		cleanup();
		strip(1, false);
		expect(screen.getByTestId('item-strip').classList.contains('phone')).toBe(false);
	});
});
