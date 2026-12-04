import { describe, expect, it } from 'vitest';
import { SETTINGS_SEGMENTS, adminRedirect, settingsHref, settingsMenu, settingsTabOf } from './settingsTabs';
import { match } from '../params/settingsTab';
import { user } from '$lib/testing/orgFixtures';

const globalAdmin = user([{ role: 'Admin', domain: 'global' }]);

describe('the Settings menu (IMM-2941)', () => {
	it('lists the seven the design names first, in order, then the Admin tabs it kept', () => {
		expect(settingsMenu(globalAdmin, null).map((i) => i.label)).toEqual([
			'Organizations',
			'Users',
			'Images',
			'MCP Servers',
			'Skills',
			'Providers',
			'Integrations',
			'Tokens',
			'Profiles',
			'Permissions',
			'Directory',
			'Protected namespaces',
			'Activity'
		]);
	});

	it('links each entry to its own path, Organizations being /settings', () => {
		expect(settingsMenu(globalAdmin, null).map((i) => i.href)).toEqual([
			'/settings',
			'/settings/users',
			'/settings/images',
			'/settings/mcp-servers',
			'/settings/skills',
			'/settings/providers',
			'/settings/integrations',
			'/settings/tokens',
			'/settings/profiles',
			'/settings/permissions',
			'/settings/directory',
			'/settings/protected-namespaces',
			'/settings/activity'
		]);
	});

	it('marks exactly the open entry', () => {
		expect(settingsMenu(globalAdmin, 'users').filter((i) => i.current).map((i) => i.key)).toEqual(['users']);
		expect(settingsMenu(globalAdmin, null).filter((i) => i.current)).toEqual([]);
	});

	it('offers Tokens only to a caller who may manage install tokens', () => {
		expect(settingsMenu(null, null).some((i) => i.key === 'tokens')).toBe(false);
		expect(settingsMenu(user([{ role: 'Organization Admin', domain: 'org:o1' }]), null).some((i) => i.key === 'tokens')).toBe(false);
		expect(settingsMenu(globalAdmin, null).some((i) => i.key === 'tokens')).toBe(true);
	});
});

describe('the Activity entry (IMM-2946)', () => {
	it('is offered to the global Admin only', () => {
		expect(settingsMenu(globalAdmin, null).some((i) => i.key === 'activity')).toBe(true);
		expect(settingsMenu(null, null).some((i) => i.key === 'activity')).toBe(false);
		expect(settingsMenu(user([{ role: 'Organization Admin', domain: 'org:o1' }]), null).some((i) => i.key === 'activity')).toBe(false);
		expect(settingsMenu(user([{ role: 'Admin', domain: 'org:o1' }]), null).some((i) => i.key === 'activity')).toBe(false);
	});

	it('is at /settings/activity, which the route matcher accepts', () => {
		expect(settingsHref('activity')).toBe('/settings/activity');
		expect(settingsTabOf('activity')).toBe('activity');
		expect(match('activity')).toBe(true);
	});
});

describe('which section a path names', () => {
	it('is Organizations with no segment, the named one for a segment, and null for an unknown one', () => {
		expect(settingsTabOf(undefined)).toBe('organizations');
		expect(settingsTabOf('')).toBe('organizations');
		expect(settingsTabOf('mcp-servers')).toBe('mcp');
		expect(settingsTabOf('protected-namespaces')).toBe('floor');
		expect(settingsTabOf('mcp')).toBeNull();
		expect(settingsHref('floor')).toBe('/settings/protected-namespaces');
	});

	it('is matched for the route only for a real segment, so anything else is the not-found page', () => {
		for (const s of SETTINGS_SEGMENTS) expect(match(s)).toBe(true);
		expect(match('nonsense')).toBe(false);
		expect(match('mcp')).toBe(false);
		expect(match('')).toBe(false);
	});
});

describe('the old /admin addresses (IMM-2941)', () => {
	it.each([
		['', '/settings'],
		['?tab=organizations', '/settings'],
		['?tab=users', '/settings/users'],
		['?tab=images', '/settings/images'],
		['?tab=mcp', '/settings/mcp-servers'],
		['?tab=skills', '/settings/skills'],
		['?tab=profiles', '/settings/profiles'],
		['?tab=permissions', '/settings/permissions'],
		['?tab=providers', '/settings/providers'],
		['?tab=tokens', '/settings/tokens'],
		['?tab=directory', '/settings/directory'],
		['?tab=floor', '/settings/protected-namespaces'],
		['?tab=nonsense', '/settings']
	])('%s goes to %s', (search, to) => {
		expect(adminRedirect(search)).toBe(to);
	});

	it('keeps the rest of the query: the MCP sign-in outcome the server sends back', () => {
		expect(adminRedirect('?tab=mcp&mcp_server=docs&mcp_result=connected')).toBe('/settings/mcp-servers?mcp_server=docs&mcp_result=connected');
		expect(adminRedirect('?foo=1')).toBe('/settings?foo=1');
	});
});
