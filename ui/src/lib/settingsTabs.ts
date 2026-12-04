import { canManageInstallTokens, isGlobalAdmin, type Me } from '$lib/api';
import type { SectionMenuItem } from '$lib/sectionMenu';

/**
 * The Settings section's pages (IMM-2941): today's Admin tabs as menu entries, each at `/settings/<segment>`.
 * The seven the design names come first, in its order; the rest are today's other Admin tabs, kept so nothing is lost.
 */
export type SettingsTabKey = 'organizations' | 'users' | 'images' | 'mcp' | 'skills' | 'providers' | 'integrations' | 'tokens' | 'profiles' | 'permissions' | 'directory' | 'floor' | 'activity';

export const SETTINGS_TABS: { key: SettingsTabKey; segment: string; label: string }[] = [
	{ key: 'organizations', segment: 'organizations', label: 'Organizations' },
	{ key: 'users', segment: 'users', label: 'Users' },
	{ key: 'images', segment: 'images', label: 'Images' },
	{ key: 'mcp', segment: 'mcp-servers', label: 'MCP Servers' },
	{ key: 'skills', segment: 'skills', label: 'Skills' },
	{ key: 'providers', segment: 'providers', label: 'Providers' },
	{ key: 'integrations', segment: 'integrations', label: 'Integrations' },
	{ key: 'tokens', segment: 'tokens', label: 'Tokens' },
	{ key: 'profiles', segment: 'profiles', label: 'Profiles' },
	{ key: 'permissions', segment: 'permissions', label: 'Permissions' },
	{ key: 'directory', segment: 'directory', label: 'Directory' },
	{ key: 'floor', segment: 'protected-namespaces', label: 'Protected namespaces' },
	{ key: 'activity', segment: 'activity', label: 'Activity' }
];

export const SETTINGS_SEGMENTS: string[] = SETTINGS_TABS.map((t) => t.segment);

/** The tab a path segment names; a missing segment is the first tab (Organizations), an unknown one is null. */
export function settingsTabOf(segment: string | undefined): SettingsTabKey | null {
	if (segment === undefined || segment === '') return 'organizations';
	return SETTINGS_TABS.find((t) => t.segment === segment)?.key ?? null;
}

/** The path of a tab. Organizations is `/settings` itself. */
export function settingsHref(key: SettingsTabKey): string {
	const t = SETTINGS_TABS.find((x) => x.key === key)!;
	return key === 'organizations' ? '/settings' : `/settings/${t.segment}`;
}

/** The menu: Tokens only for a caller who may manage install tokens, Activity only for the global Admin (the API still decides). */
export function settingsMenu(me: Me | null, current: SettingsTabKey | null): SectionMenuItem[] {
	return SETTINGS_TABS.filter(
		(t) => (t.key !== 'tokens' || canManageInstallTokens(me)) && (t.key !== 'activity' || isGlobalAdmin(me))
	).map((t) => ({
		key: t.key,
		label: t.label,
		href: settingsHref(t.key),
		current: t.key === current
	}));
}

/** The old `/admin?tab=` values and the path each one moved to. An unknown or missing tab is Organizations. */
export function adminRedirect(search: string): string {
	const params = new URLSearchParams(search);
	const key = params.get('tab');
	const tab = SETTINGS_TABS.find((t) => t.key === key);
	params.delete('tab');
	const rest = params.toString();
	return `${tab ? settingsHref(tab.key) : '/settings'}${rest ? `?${rest}` : ''}`;
}
