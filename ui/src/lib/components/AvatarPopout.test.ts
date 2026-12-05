import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';

const api = vi.hoisted(() => ({ signOut: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({ ...((await importOriginal()) as object), ...api }));

import AvatarPopout from './AvatarPopout.svelte';
import { themeStore } from '$lib/theme.svelte';
import { openGoTo, registerGoTo } from '$lib/goTo';
import type { Me } from '$lib/api';

const ada: Me = {
	id: 'u-1',
	name: 'Ada Lovelace',
	email: 'ada@example.com',
	avatar: '',
	roles: [],
	multiple_organizations: false
} as Me;

function setup(afterLogout = vi.fn()) {
	render(AvatarPopout, { props: { me: ada, afterLogout } });
	const avatar = screen.getByRole('button', { name: 'Account menu' });
	return { avatar, afterLogout };
}

/** Lets the logout promise settle: two ticks cover the rejected or resolved await and the state write after it. */
async function settle() {
	await tick();
	await tick();
}

async function open(avatar: HTMLElement) {
	await fireEvent.click(avatar);
	return screen.findByRole('dialog', { name: 'Account' });
}

beforeEach(() => {
	api.signOut.mockReset().mockResolvedValue(undefined);
	vi.spyOn(themeStore, 'set').mockResolvedValue(undefined);
});

afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
});

describe('the one avatar menu (IMM-3063)', () => {
	it('has a Theme item between the choices and Account, which closes it and opens the palette picker', async () => {
		const { avatar } = setup();
		const panel = await open(avatar);
		const labels = within(panel).getAllByRole('button').map((b) => b.textContent?.trim());
		expect(labels.slice(-2)).toEqual(['Theme', 'Log out']);
		await fireEvent.click(within(panel).getByRole('button', { name: 'Theme' }));
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
		expect(screen.getByRole('dialog', { name: 'Theme', hidden: true })).toBeTruthy();
		expect(screen.getAllByRole('radio', { hidden: true }).length).toBe(21);
	});

	it('closing the picker returns focus to the avatar', async () => {
		const { avatar } = setup();
		const panel = await open(avatar);
		await fireEvent.click(within(panel).getByRole('button', { name: 'Theme' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Close', hidden: true }));
		expect(document.activeElement).toBe(avatar);
	});

	it('shows the avatar picture from /me as given, from the Google CDN host the CSP allows (IMM-2550)', () => {
		const { container } = render(AvatarPopout, { props: { me: { ...ada, avatar: 'https://lh3.googleusercontent.com/a/x=s96-c' }, afterLogout: vi.fn() } });
		expect(container.querySelector('img.avatar')?.getAttribute('src')).toBe('https://lh3.googleusercontent.com/a/x=s96-c');
	});

	it('is the only account menu in the app: no source file mentions AccountMenu, and the home page has no avatar of its own', () => {
		const files: string[] = [];
		const walk = (d: string) => {
			for (const n of readdirSync(d)) {
				const p = join(d, n);
				if (statSync(p).isDirectory()) walk(p);
				else if (/\.(svelte|ts)$/.test(n) && !/\.test\./.test(n)) files.push(p);
			}
		};
		walk('src');
		expect(files.length).toBeGreaterThan(50);
		expect(files.filter((f) => /\bAccountMenu\b/.test(readFileSync(f, 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')))).toEqual([]);
		expect(readFileSync('src/routes/+page.svelte', 'utf8')).not.toMatch(/Avatar|AccountMenu/);
	});
});

describe('the avatar popout (IMM-2940)', () => {
	it('opens on a tap, shows the name and email, and moves focus to the current theme', async () => {
		const { avatar } = setup();
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
		const panel = await open(avatar);
		expect(avatar.getAttribute('aria-expanded')).toBe('true');
		expect(within(panel).getByText('Ada Lovelace')).toBeTruthy();
		expect(within(panel).getByText('ada@example.com')).toBeTruthy();
		// The store starts on `system`, which is the Auto choice.
		await waitFor(() => expect(document.activeElement).toBe(within(panel).getByRole('button', { name: 'Auto' })));
	});

	it('closes on Escape and gives focus back to the avatar', async () => {
		const { avatar } = setup();
		const panel = await open(avatar);
		await waitFor(() => expect(document.activeElement).not.toBe(avatar));
		await fireEvent.keyDown(panel, { key: 'Escape' });
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
		expect(document.activeElement).toBe(avatar);
	});

	it('closes on an outside pointer down and leaves focus where the tap put it', async () => {
		const { avatar } = setup();
		await open(avatar);
		const outside = document.createElement('button');
		document.body.appendChild(outside);
		await fireEvent.pointerDown(outside);
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
		expect(document.activeElement).not.toBe(avatar);
		outside.remove();
	});

	it('stays open for a pointer down inside it, and the avatar toggles it shut', async () => {
		const { avatar } = setup();
		const panel = await open(avatar);
		await fireEvent.pointerDown(within(panel).getByText('Ada Lovelace'));
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeTruthy();
		await fireEvent.click(avatar);
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
	});

	it('sets the theme through the store for each choice', async () => {
		const { avatar } = setup();
		const panel = await open(avatar);
		await fireEvent.click(within(panel).getByRole('button', { name: 'Light' }));
		await fireEvent.click(within(panel).getByRole('button', { name: 'Dark' }));
		await fireEvent.click(within(panel).getByRole('button', { name: 'Auto' }));
		expect(themeStore.set).toHaveBeenNthCalledWith(1, 'light');
		expect(themeStore.set).toHaveBeenNthCalledWith(2, 'dark');
		expect(themeStore.set).toHaveBeenNthCalledWith(3, 'system');
	});

	it('shows the failed save and keeps the panel open', async () => {
		vi.mocked(themeStore.set).mockRejectedValueOnce(new Error('offline'));
		const { avatar } = setup();
		const panel = await open(avatar);
		await fireEvent.click(within(panel).getByRole('button', { name: 'Dark' }));
		expect(await within(panel).findByRole('alert')).toBeTruthy();
		expect(screen.getByRole('dialog', { name: 'Account' })).toBeTruthy();
	});

	it('has an Account link to /account that closes the popout', async () => {
		const { avatar } = setup();
		const panel = await open(avatar);
		const link = within(panel).getByRole('link', { name: 'Account' });
		expect(link.getAttribute('href')).toBe('/account');
		await fireEvent.click(link);
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
	});

	it('logs out through the API, then loads the root, not /auth/google (which signs straight back in)', async () => {
		const { avatar, afterLogout } = setup();
		const panel = await open(avatar);
		await fireEvent.click(within(panel).getByRole('button', { name: 'Log out' }));
		await settle();
		expect(api.signOut).toHaveBeenCalledTimes(1);
		expect(afterLogout).toHaveBeenCalledTimes(1);
		expect(afterLogout).toHaveBeenCalledWith('/');
		expect(afterLogout).not.toHaveBeenCalledWith('/auth/google');
	});

	it('does not navigate when log out fails, and says so', async () => {
		api.signOut.mockRejectedValueOnce(new Error('503'));
		const { avatar, afterLogout } = setup();
		const panel = await open(avatar);
		await fireEvent.click(within(panel).getByRole('button', { name: 'Log out' }));
		await settle();
		expect(api.signOut).toHaveBeenCalledTimes(1);
		expect(within(panel).getByRole('alert').textContent).toContain('Could not log out');
		expect(afterLogout).not.toHaveBeenCalled();
	});

	it('closes when the go-to switcher opens, so the two never both take Escape', async () => {
		const { avatar } = setup();
		await open(avatar);
		const palette = vi.fn();
		const stop = registerGoTo(palette);
		openGoTo();
		await tick();
		expect(screen.queryByRole('dialog', { name: 'Account' })).toBeNull();
		expect(palette).toHaveBeenCalledTimes(1);
		stop();
	});

	it('keeps 44px targets and a panel no wider than a 390px phone (the CSS pins both)', () => {
		const css = readFileSync('src/lib/components/AvatarPopout.svelte', 'utf8');
		expect(css).toMatch(/\.trigger \{[^}]*min-height: var\(--touch, 44px\)/);
		expect(css).toMatch(/\.theme-choice \{[^}]*min-height: var\(--touch, 44px\)/);
		expect(css).toMatch(/\.item \{[^}]*min-height: var\(--touch, 44px\)/);
		expect(css).toMatch(/width: min\(18rem, calc\(100vw - 2rem\)\)/);
	});
});
