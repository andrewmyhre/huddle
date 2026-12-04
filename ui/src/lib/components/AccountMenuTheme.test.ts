// The avatar menu's Theme entry and the picker it opens (IMM-2802).
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, fireEvent, cleanup, waitFor, within } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import AccountMenu from './AccountMenu.svelte';
import { getMySettings, patchMySettings } from '$lib/api';
import { paletteStore } from '$lib/palette.svelte';
import { PALETTES } from '$lib/palette';
import type { Me } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMySettings: vi.fn(async () => ({})), patchMySettings: vi.fn() };
});
const patch = vi.mocked(patchMySettings);

const robin: Me = { id: '1', name: 'Robin Vale', email: 'a@example.com', avatar: '', roles: [], multiple_organizations: false };

beforeEach(async () => {
	localStorage.clear();
	document.documentElement.removeAttribute('data-palette');
	// The store is a singleton: start each test from a server-confirmed Soft.
	vi.mocked(getMySettings).mockResolvedValue({ palette: 'soft' } as never);
	await paletteStore.load();
	patch.mockReset();
	patch.mockImplementation((async (_c: unknown, i: { palette: string }) => ({ palette: i.palette })) as never);
	// jsdom has no <dialog> modal support.
	HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) {
		this.setAttribute('open', '');
	};
	HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) {
		this.removeAttribute('open');
	};
});
afterEach(cleanup);

async function openPicker() {
	render(AccountMenu, { props: { user: robin, onSignOut: vi.fn() } });
	const avatar = screen.getByRole('button', { name: 'Account menu for Robin Vale' });
	await fireEvent.click(avatar);
	await fireEvent.click(screen.getByRole('button', { name: 'Theme' }));
	return { avatar, dialog: screen.getByRole('dialog', { name: 'Theme' }) as HTMLDialogElement };
}

describe('avatar menu Theme entry', () => {
	it('sits between Account and Sign out', async () => {
		render(AccountMenu, { props: { user: robin, onSignOut: vi.fn() } });
		await fireEvent.click(screen.getByRole('button', { name: 'Account menu for Robin Vale' }));
		expect(within(screen.getByRole('list')).getAllByRole('button').map((b) => b.textContent)).toEqual(['Account', 'Theme', 'Sign out']);
	});

	it('opens a labelled modal dialog and closes the menu', async () => {
		const { avatar, dialog } = await openPicker();
		expect(dialog.open).toBe(true);
		expect(dialog.getAttribute('aria-modal')).toBe('true');
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
	});

	it('Close and Escape close it and return focus to the avatar', async () => {
		const { avatar, dialog } = await openPicker();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }));
		expect(dialog.open).toBe(false);
		expect(document.activeElement).toBe(avatar);
		await fireEvent.click(avatar);
		await fireEvent.click(screen.getByRole('button', { name: 'Theme' }));
		await fireEvent(dialog, new Event('cancel', { cancelable: true }));
		expect(dialog.open).toBe(false);
		expect(document.activeElement).toBe(avatar);
	});
});

describe('the palette picker', () => {
	it('offers all 21 as one radio group with Soft checked by default', async () => {
		const { dialog } = await openPicker();
		const radios = within(dialog).getAllByRole('radio') as HTMLInputElement[];
		expect(radios.map((r) => r.value)).toEqual(PALETTES.map((p) => p.id));
		expect(radios).toHaveLength(21);
		expect(radios.filter((r) => r.checked).map((r) => r.value)).toEqual(['soft']);
		expect(within(dialog).getByRole('radiogroup', { name: 'Theme' })).toBeTruthy();
	});

	it('names every palette and draws a swatch for each', async () => {
		const { dialog } = await openPicker();
		for (const p of PALETTES) expect(within(dialog).getByRole('radio', { name: new RegExp(`^${p.name}\\b`) })).toBeTruthy();
		expect(dialog.querySelectorAll('.swatch')).toHaveLength(21);
	});

	it('choosing one applies it at once and saves only the palette', async () => {
		const { dialog } = await openPicker();
		await fireEvent.click(within(dialog).getByRole('radio', { name: /^Terminal/ }));
		expect(document.documentElement.getAttribute('data-palette')).toBe('terminal');
		await waitFor(() => expect(patch).toHaveBeenCalledWith(undefined, { palette: 'terminal' }));
		expect((within(dialog).getByRole('radio', { name: /^Terminal/ }) as HTMLInputElement).checked).toBe(true);
	});

	it('a failed save puts the old palette back and says so', async () => {
		patch.mockRejectedValue(new Error('500'));
		const { dialog } = await openPicker();
		await fireEvent.click(within(dialog).getByRole('radio', { name: /^Rose/ }));
		await waitFor(() => expect(within(dialog).getByRole('alert').textContent).toMatch(/Could not save your theme/));
		expect(document.documentElement.getAttribute('data-palette')).toBe('soft');
		expect((within(dialog).getByRole('radio', { name: /^Soft/ }) as HTMLInputElement).checked).toBe(true);
	});

	it('is phone-sized: every row is at least 44px by rule, and the dialog fits a 390px screen', () => {
		const src = readFileSync('src/lib/components/PalettePicker.svelte', 'utf8');
		expect(src).toMatch(/\.choice \{[^}]*min-height: var\(--touch\)/);
		expect(src).toMatch(/\.close \{[^}]*min-height: var\(--touch\)/);
		expect(src).toMatch(/width: min\(26rem, calc\(100vw - 2rem\)\)/);
		expect(readFileSync('src/app.css', 'utf8')).toMatch(/--touch: 44px/);
	});
});
