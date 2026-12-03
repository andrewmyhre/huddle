import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';

const nav = vi.hoisted(() => ({ goto: vi.fn() }));
vi.mock('$app/navigation', () => nav);

import SectionMenu from './SectionMenu.svelte';
import type { SectionMenuItem } from '$lib/sectionMenu';

const items: SectionMenuItem[] = [
	{ key: 'a', label: 'Alpha', href: '/s/a', current: true },
	{ key: 'b', label: 'Beta', href: '/s/b' },
	{ key: 'c', label: 'Gamma', href: '/s/c', group: 'More' },
	{ key: 'd', label: 'Delta', href: '/s/d', group: 'More' }
];

beforeEach(() => nav.goto.mockReset());
afterEach(cleanup);

const mount = (list = items) => render(SectionMenu, { title: 'Things', label: 'Thing sections', items: list });

describe('the section menu (IMM-2941)', () => {
	it('has Back above the entries, with an Esc hint badge', () => {
		mount();
		const menu = screen.getByRole('navigation', { name: 'Thing sections' });
		const back = within(menu).getByRole('button', { name: /Back/ });
		expect(back.querySelector('kbd')?.textContent).toBe('Esc');
		expect(back.getAttribute('aria-keyshortcuts')).toBe('Escape');
		// Back comes before the first entry in the document.
		const first = within(menu).getByRole('link', { name: 'Alpha' });
		expect(back.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it('lists the entries as links to their own addresses, the open one marked current', () => {
		mount();
		const links = within(screen.getByRole('list')).getAllByRole('link');
		expect(links.map((a) => [a.textContent, a.getAttribute('href'), a.getAttribute('aria-current')])).toEqual([
			['Alpha', '/s/a', 'page'],
			['Beta', '/s/b', null],
			['Gamma', '/s/c', null],
			['Delta', '/s/d', null]
		]);
	});

	it('names the list by the section title', () => {
		mount();
		expect(screen.getByRole('list', { name: 'Things' })).toBeTruthy();
	});

	it('draws a group label once, over the first entry of the group', () => {
		mount();
		expect(screen.getAllByText('More')).toHaveLength(1);
		const labels = Array.from(screen.getByRole('list').children).map((li) => li.textContent?.trim());
		expect(labels).toEqual(['Alpha', 'Beta', 'More', 'Gamma', 'Delta']);
	});

	it('draws no group label where no entry has a group', () => {
		mount(items.slice(0, 2));
		expect(screen.getByRole('list').children).toHaveLength(2);
	});

	it('goes back to Sessions when Back is pressed', async () => {
		mount();
		await fireEvent.click(screen.getByRole('button', { name: /Back/ }));
		expect(nav.goto).toHaveBeenCalledTimes(1);
		expect(nav.goto).toHaveBeenCalledWith('/');
	});

	it('goes back to Sessions on Escape, and claims the key', async () => {
		mount();
		const e = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
		window.dispatchEvent(e);
		expect(nav.goto).toHaveBeenCalledWith('/');
		expect(e.defaultPrevented).toBe(true);
	});

	it('ignores Escape typed in a field', async () => {
		mount();
		const input = document.body.appendChild(document.createElement('input'));
		const e = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
		input.dispatchEvent(e);
		expect(nav.goto).not.toHaveBeenCalled();
		expect(e.defaultPrevented).toBe(false);
		input.remove();
	});

	it('ignores Escape while a dialog is open', async () => {
		mount();
		const dialog = document.body.appendChild(document.createElement('div'));
		dialog.setAttribute('role', 'alertdialog');
		document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
		expect(nav.goto).not.toHaveBeenCalled();
		dialog.remove();
	});

	it('ignores Escape that something else already handled', async () => {
		mount();
		const inner = document.body.appendChild(document.createElement('button'));
		inner.addEventListener('keydown', (ev) => ev.preventDefault());
		inner.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
		expect(nav.goto).not.toHaveBeenCalled();
		inner.remove();
	});

	it('stops listening for Escape once the menu is gone', () => {
		const { unmount } = mount();
		unmount();
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
		expect(nav.goto).not.toHaveBeenCalled();
	});

	it('keeps 44px targets for Back and every entry, and marks the open one by more than colour', () => {
		const src = readFileSync('src/lib/components/SectionMenu.svelte', 'utf8');
		expect(/\.back\s*{[^}]*min-height:\s*var\(--touch, 44px\)/.test(src)).toBe(true);
		expect(/\ba\s*{[^}]*min-height:\s*var\(--touch, 44px\)/.test(src)).toBe(true);
		expect(/a\[aria-current='page'\]\s*{[^}]*box-shadow: inset 3px/.test(src)).toBe(true);
		expect(/@media \(forced-colors: active\)/.test(src)).toBe(true);
	});

	it('wraps long names instead of widening the pane (390px)', () => {
		const src = readFileSync('src/lib/components/SectionMenu.svelte', 'utf8');
		expect(/\ba\s*{[^}]*overflow-wrap: anywhere/.test(src)).toBe(true);
		expect(/\.section-menu\s*{[^}]*min-width: 0/.test(src)).toBe(true);
	});
});
