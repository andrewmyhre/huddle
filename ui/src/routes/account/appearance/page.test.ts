import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, cleanup, fireEvent, waitFor } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import Page from './+page.svelte';
import { patchMySettings, ApiError } from '$lib/api';
import { themeStore } from '$lib/theme.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMySettings: vi.fn(async () => ({ theme: 'system' })), patchMySettings: vi.fn() };
});
const patch = vi.mocked(patchMySettings);

beforeEach(() => {
	localStorage.clear();
	document.documentElement.removeAttribute('data-theme');
	themeStore.current = 'system';
	patch.mockReset();
	patch.mockImplementation((async (_c: unknown, i: { theme: string }) => ({ theme: i.theme })) as never);
});
afterEach(cleanup);

describe('Account > Appearance page (IMM-2710, IMM-2941)', () => {
	it('offers System, Light and Dark as one radio group, System checked by default', () => {
		render(Page);
		const group = screen.getByRole('radiogroup', { name: 'Light or dark' });
		expect(group).toBeTruthy();
		const radios = screen.getAllByRole('radio') as HTMLInputElement[];
		expect(radios.map((r) => r.value)).toEqual(['system', 'light', 'dark']);
		expect(radios.map((r) => r.checked)).toEqual([true, false, false]);
	});

	it('choosing Dark applies at once and saves only the theme', async () => {
		render(Page);
		await fireEvent.click(screen.getByRole('radio', { name: /Dark/ }));
		expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
		await waitFor(() => expect(patch).toHaveBeenCalledWith(undefined, { theme: 'dark' }));
		expect((screen.getByRole('radio', { name: /Dark/ }) as HTMLInputElement).checked).toBe(true);
	});

	it('choosing System removes the attribute again', async () => {
		render(Page);
		await fireEvent.click(screen.getByRole('radio', { name: /Light/ }));
		expect(document.documentElement.getAttribute('data-theme')).toBe('light');
		await fireEvent.click(screen.getByRole('radio', { name: /System/ }));
		expect(document.documentElement.hasAttribute('data-theme')).toBe(false);
	});

	it('a failed save puts the previous theme back and says so', async () => {
		patch.mockRejectedValue(new ApiError(500, 'PATCH /api/v1/me/settings'));
		render(Page);
		await fireEvent.click(screen.getByRole('radio', { name: /Dark/ }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toMatch(/Could not save/);
		expect(document.documentElement.hasAttribute('data-theme')).toBe(false);
		expect((screen.getByRole('radio', { name: /System/ }) as HTMLInputElement).checked).toBe(true);
	});

	it('each choice is a 44px target', () => {
		const src = readFileSync('src/routes/account/appearance/+page.svelte', 'utf8');
		expect(/\.choice\s*{[^}]*min-height:\s*var\(--touch\)/.test(src)).toBe(true);
		expect(/--touch:\s*44px/.test(readFileSync('src/app.css', 'utf8'))).toBe(true);
	});
});
