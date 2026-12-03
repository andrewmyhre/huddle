import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';
import AccountMenu from './AccountMenu.svelte';
import type { Me } from '$lib/api';

const robin: Me = {
	id: '100000000000000000001',
	name: 'Robin Vale',
	email: 'robin@example.com',
	avatar: 'https://lh3.googleusercontent.com/a/robin',
	roles: [{ role: 'Admin', domain: 'global' }],
	multiple_organizations: false
};

function setup(user: Me = robin) {
	const onSignOut = vi.fn();
	render(AccountMenu, { props: { user, onSignOut, showUserId: true } });
	const avatar = screen.getByRole('button', { name: 'Account menu for Robin Vale' });
	return { avatar, onSignOut };
}

async function openAccount(avatar: HTMLElement) {
	await fireEvent.click(avatar);
	await fireEvent.click(screen.getByRole('button', { name: 'Account' }));
	return screen.getByRole('dialog', { name: 'Account' });
}

describe('AccountMenu (the local copy of web-base-ui 0.7.0 with a Theme entry, IMM-2802)', () => {
	it('opening the menu focuses its first item, Account', async () => {
		const { avatar } = setup();
		await fireEvent.click(avatar);
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Account' })));
	});

	it('Escape on any item closes the menu and puts focus back on the avatar', async () => {
		const { avatar } = setup();
		await fireEvent.click(avatar);
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Sign out' }), { key: 'Escape' });
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
		expect(screen.queryByRole('button', { name: 'Sign out' })).toBeNull();
		expect(document.activeElement).toBe(avatar);
	});

	it('another key does not close it', async () => {
		const { avatar } = setup();
		await fireEvent.click(avatar);
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Account' }), { key: 'a' });
		expect(avatar.getAttribute('aria-expanded')).toBe('true');
	});

	it('is the only account menu in the app: no source file imports the library one', () => {
		const files: string[] = [];
		const walk = (d: string) => {
			for (const n of readdirSync(d)) {
				const p = join(d, n);
				if (statSync(p).isDirectory()) walk(p);
				else if (/\.(svelte|ts)$/.test(n) && !/\.test\./.test(n)) files.push(p);
			}
		};
		walk('src');
		const users = files.filter((f) => /\bAccountMenu\b/.test(readFileSync(f, 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')));
		expect(users.length).toBeGreaterThan(0);
		for (const f of users) {
			const src = readFileSync(f, 'utf8');
			expect(src, f).not.toMatch(/import\s*\{[^}]*\bAccountMenu\b[^}]*\}\s*from\s*'@andrewmyhre\/web-base-ui'/);
		}
		expect(readFileSync('src/routes/+page.svelte', 'utf8')).toContain("import AccountMenu from '$lib/components/AccountMenu.svelte';");
	});

	it('the avatar is a button that reports whether its menu is open', async () => {
		const { avatar } = setup();
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
		expect(screen.queryByRole('button', { name: 'Sign out' })).toBeNull();
		await fireEvent.click(avatar);
		expect(avatar.getAttribute('aria-expanded')).toBe('true');
		expect(screen.getByRole('button', { name: 'Account' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Sign out' })).toBeTruthy();
	});

	it('Escape closes the menu and returns focus to the avatar', async () => {
		const { avatar } = setup();
		await fireEvent.click(avatar);
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Account' }), { key: 'Escape' });
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
		expect(document.activeElement).toBe(avatar);
	});

	it('Sign out calls onSignOut and closes the menu', async () => {
		const { avatar, onSignOut } = setup();
		await fireEvent.click(avatar);
		await fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
		expect(onSignOut).toHaveBeenCalledTimes(1);
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
	});

	it('Account opens a labelled modal dialog with focus inside it', async () => {
		const { avatar } = setup();
		const dialog = (await openAccount(avatar)) as HTMLDialogElement;
		expect(dialog.open).toBe(true);
		expect(dialog.getAttribute('aria-modal')).toBe('true');
		expect(document.getElementById(dialog.getAttribute('aria-labelledby')!)?.textContent).toBe('Account');
		expect(dialog.contains(document.activeElement)).toBe(true);
	});

	it('the modal shows the avatar, name, email and the roles from /api/v1/me', async () => {
		const { avatar } = setup({
			...robin,
			roles: [
				{ role: 'Contributor', domain: 'proj-a' },
				{ role: 'Manager', domain: 'proj-b' }
			]
		});
		const dialog = await openAccount(avatar);
		expect(dialog.textContent).toContain('Robin Vale');
		expect(dialog.textContent).toContain('robin@example.com');
		expect(dialog.querySelector('img.avatar')?.getAttribute('src')).toBe(robin.avatar);
		const roles = [...dialog.querySelectorAll('.roles li')].map((li) => li.textContent);
		expect(roles).toEqual(['Contributor (proj-a)', 'Manager (proj-b)']);
	});

	it('the modal says so when the user has no roles', async () => {
		const { avatar } = setup({ ...robin, roles: [] });
		const dialog = await openAccount(avatar);
		expect(dialog.querySelectorAll('.roles li')).toHaveLength(0);
		expect(dialog.textContent).toContain('No roles.');
	});

	it('Close closes the modal and returns focus to the avatar (IMM-2001)', async () => {
		const { avatar } = setup();
		const dialog = (await openAccount(avatar)) as HTMLDialogElement;
		expect(document.activeElement).not.toBe(avatar);
		await fireEvent.click(screen.getByRole('button', { name: 'Close' }));
		expect(dialog.open).toBe(false);
		expect(document.activeElement).toBe(avatar);
	});

	it('Escape closes the modal and returns focus to the avatar', async () => {
		const { avatar } = setup();
		const dialog = (await openAccount(avatar)) as HTMLDialogElement;
		await fireEvent.keyDown(dialog, { key: 'Escape' });
		expect(dialog.open).toBe(false);
		expect(document.activeElement).toBe(avatar);
	});

	it('shows the User id an organization admin binds a role to (IMM-2185)', async () => {
		const { avatar } = setup();
		const dialog = await openAccount(avatar);
		const id = dialog.querySelector('code');
		expect(id?.textContent).toBe(robin.id);
		expect(id?.parentElement?.textContent).toBe(`User id: ${robin.id}`);
	});
});
