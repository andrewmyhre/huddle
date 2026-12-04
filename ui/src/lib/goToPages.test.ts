import { existsSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, it, expect } from 'vitest';
import { GO_TO_PAGES, goToPages } from './goToPages';
import { match } from '../params/settingsTab';
import { settingsMenu } from '$lib/settingsTabs';
import { acmeOwner, user } from '$lib/testing/orgFixtures';

const globalAdmin = user([{ role: 'Admin', domain: 'global' }]);
const rows = (me: Parameters<typeof goToPages>[0], sel = true) => goToPages(me, sel).map((p) => `${p.group ?? '-'}:${p.label}:${p.href}`);

describe('goToPages (IMM-2942)', () => {
	it('lists every Settings and Account section for a global Admin, each under its section', () => {
		expect(rows(globalAdmin)).toEqual([
			'-:Sessions:/',
			'-:Organizations:/orgs',
			'Organizations:Projects:/projects',
			'Settings:Organizations:/settings',
			'Settings:Users:/settings/users',
			'Settings:Images:/settings/images',
			'Settings:MCP Servers:/settings/mcp-servers',
			'Settings:Skills:/settings/skills',
			'Settings:Providers:/settings/providers',
			'Settings:Integrations:/settings/integrations',
			'Settings:Tokens:/settings/tokens',
			'Settings:Profiles:/settings/profiles',
			'Settings:Permissions:/settings/permissions',
			'Settings:Directory:/settings/directory',
			'Settings:Protected namespaces:/settings/protected-namespaces',
			'Settings:Activity:/settings/activity',
			'Account:Connections:/account',
			'Account:Subscriptions:/account/subscriptions',
			'Account:Tokens:/account/tokens',
			'Account:Appearance:/account/appearance'
		]);
	});

	it('never lists the retired /admin, /providers or /sessions paths', () => {
		const hrefs = GO_TO_PAGES.map((p) => p.href);
		for (const gone of ['/admin', '/providers', '/sessions']) expect(hrefs).not.toContain(gone);
	});

	it('shows exactly the Settings entries the Settings menu shows, for any caller', () => {
		for (const me of [globalAdmin, acmeOwner, null]) {
			const menu = settingsMenu(me, null).map((i) => i.href);
			const listed = goToPages(me).filter((p) => p.group === 'Settings').map((p) => p.href);
			expect(listed).toEqual(me ? menu : []);
		}
	});

	it('hides Settings > Activity from a user who is not a global Admin', () => {
		expect(rows(acmeOwner)).not.toContain('Settings:Activity:/settings/activity');
		expect(rows(acmeOwner)).toContain('Settings:Providers:/settings/providers');
	});

	it('hides Sessions and Projects until an organization is selected', () => {
		expect(rows(acmeOwner, false)).not.toContain('-:Sessions:/');
		expect(rows(acmeOwner, false)).not.toContain('Organizations:Projects:/projects');
		expect(rows(acmeOwner, false)).toContain('-:Organizations:/orgs');
	});

	it('lists only Organizations when signed out', () => {
		expect(rows(null, false)).toEqual(['-:Organizations:/orgs']);
	});

	it('has one row per href', () => {
		const hrefs = GO_TO_PAGES.map((p) => p.href);
		expect(new Set(hrefs).size).toBe(hrefs.length);
	});
});

// Every href must reach a real route in the tree: a directory under src/routes with a +page.svelte, or a
// /settings/<segment> that the optional `[[tab=settingsTab]]` route accepts. A route that moves or is renamed turns
// this red until the list follows it.
const routes = resolve(__dirname, '../routes');
function resolves(href: string): boolean {
	const path = href === '/' ? '' : href.slice(1);
	if (existsSync(resolve(routes, path, '+page.svelte'))) return true;
	const m = /^settings(?:\/([^/]+))?$/.exec(path);
	return !!m && (m[1] === undefined || match(m[1])) && existsSync(resolve(routes, 'settings/[[tab=settingsTab]]/+page.svelte'));
}
describe('GO_TO_PAGES hrefs (IMM-2942)', () => {
	it.each(GO_TO_PAGES.map((p) => p.href))('%s resolves to a route', (href) => {
		expect(resolves(href)).toBe(true);
	});

	it('the resolver rejects a path that is not a route', () => {
		expect(resolves('/admin/nope')).toBe(false);
		expect(resolves('/settings/nope')).toBe(false);
	});
});
