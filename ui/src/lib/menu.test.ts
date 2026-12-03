import { describe, it, expect } from 'vitest';
import { menuItems } from './menu';
import { acmeAdmin, acmeOwner, user } from '$lib/testing/orgFixtures';

const current = (path: string, me = acmeOwner) => menuItems(me, path).filter((i) => i.current).map((i) => i.label);

describe('menuItems on the organization tabs (IMM-2365)', () => {
	it.each(['/orgs/x', '/orgs/x/projects', '/orgs/x/access', '/orgs/x/invitations'])('highlights Organizations on %s', (p) => {
		expect(current(p)).toEqual(['Organizations']);
	});

	it('highlights Organizations on its providers tab too, and has no Providers entry (IMM-2601)', () => {
		expect(current('/orgs/x/providers')).toEqual(['Organizations']);
		expect(menuItems(acmeOwner, '/').map((i) => i.label)).not.toContain('Providers');
		expect(current('/providers')).toEqual([]);
	});
});

describe('menuItems groups', () => {
	it('has no groups: the Admin entry became Settings (IMM-2941)', () => {
		const group = Object.fromEntries(menuItems(acmeAdmin, '/').map((i) => [`${i.label} ${i.href}`, i.group ?? null]));
		expect(group).toEqual({
			'Sessions /': null,
			'Projects /projects': null,
			'Organizations /orgs': null,
			'Settings /settings': null,
			'Account /account': null
		});
		expect(menuItems(acmeAdmin, '/').some((i) => i.href === '/admin')).toBe(false);
	});

	it('lists Sessions once, at /, and no entry for the old /sessions page (IMM-2939)', () => {
		const items = menuItems(acmeAdmin, '/');
		expect(items.filter((i) => i.label === 'Sessions').map((i) => i.href)).toEqual(['/']);
		expect(items.some((i) => i.href === '/sessions')).toBe(false);
		const cur = (path: string) => menuItems(acmeAdmin, path).find((i) => i.href === '/')?.current;
		expect(cur('/')).toBe(true);
		expect(cur('/?session=abc')).toBe(true);
		expect(cur('/projects')).toBe(false);
	});
});

describe('menuItems Settings entry (IMM-2941)', () => {
	const globalAdmin = user([{ role: 'Admin', domain: 'global' }]);
	const item = (me: Parameters<typeof menuItems>[0], path = '/') => menuItems(me, path).find((i) => i.label === 'Settings');

	it('shows only for the global Admin, and is current under /settings', () => {
		expect(item(globalAdmin)?.href).toBe('/settings');
		expect(item(globalAdmin)?.visible).toBe(true);
		expect(item(globalAdmin, '/settings/users')?.current).toBe(true);
		expect(item(globalAdmin, '/')?.current).toBe(false);
	});

	it('hides from an Organization Owner and when signed out: their settings are Account > Appearance', () => {
		expect(item(acmeOwner)?.visible).toBe(false);
		expect(item(null)?.visible).toBe(false);
	});
});

describe('menuItems Account entry (IMM-2750)', () => {
	it('shows for a signed-in user, is current under /account, and hides when signed out', () => {
		const item = (me: Parameters<typeof menuItems>[0], path = '/') => menuItems(me, path).find((i) => i.label === 'Account');
		expect(item(acmeOwner)?.href).toBe('/account');
		expect(item(acmeOwner)?.visible).toBe(true);
		expect(item(acmeOwner, '/account')?.current).toBe(true);
		expect(item(acmeOwner, '/settings')?.current).toBe(false);
		expect(item(null)?.visible).toBe(false);
	});
});

describe('menuItems Sessions and Projects current state (IMM-2798)', () => {
	it.each(['/', '/?session=abc'])('marks Sessions current on %s, and not Projects', (p) => {
		expect(current(p)).toEqual(['Sessions']);
	});

	it.each(['/projects', '/projects/foo'])('marks Projects current on %s, and not Sessions', (p) => {
		expect(current(p)).toEqual(['Projects']);
	});

	it('marks neither Sessions nor Projects current on /orgs', () => {
		expect(current('/orgs')).toEqual(['Organizations']);
		expect(current('/orgs')).not.toContain('Sessions');
		expect(current('/orgs')).not.toContain('Projects');
	});

	it('does not treat a path that merely starts with /projects as under it', () => {
		expect(current('/projectsx')).toEqual([]);
	});
});
