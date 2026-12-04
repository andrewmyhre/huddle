/**
 * The tabs of a project's edit page (IMM-2459). This list is the seam: a new
 * tab (Network, Secrets) is one more entry here plus its own component in
 * ProjectSettings' panel map, and touches no other tab.
 *
 * `form` tabs are panes of the one ProjectForm (a single Save, one PATCH of
 * name and allowed_providers); `own` tabs hold sections that save themselves;
 * `member` tabs save themselves too and show to every member, read-only for
 * those without write (Images, IMM-2484; MCP servers, IMM-2677; Skills, IMM-2880; Profiles, IMM-2894; Kubernetes, IMM-2964; Integrations, IMM-2999).
 */
export type SettingsTab = { key: string; label: string; marked?: boolean };

export const PROJECT_SETTINGS_TABS = [
	{ key: 'general', label: 'General', kind: 'form' },
	{ key: 'providers', label: 'Providers', kind: 'form' },
	{ key: 'default', label: 'Default model', kind: 'own' },
	{ key: 'instructions', label: 'Instructions', kind: 'own' },
	{ key: 'images', label: 'Images', kind: 'member' },
	{ key: 'tokens', label: 'Tokens', kind: 'own' },
	{ key: 'permissions', label: 'Permissions', kind: 'own' },
	{ key: 'secrets', label: 'Secrets', kind: 'own' },
	{ key: 'network', label: 'Network', kind: 'own' },
	{ key: 'kubernetes', label: 'Kubernetes', kind: 'member' },
	{ key: 'mcp', label: 'MCP servers', kind: 'member' },
	{ key: 'skills', label: 'Skills', kind: 'member' },
	{ key: 'profiles', label: 'Profiles', kind: 'member' },
	{ key: 'integrations', label: 'Integrations', kind: 'member' }
] as const;

export type ProjectSettingsTabKey = (typeof PROJECT_SETTINGS_TABS)[number]['key'];

/** The tab a ?tab= value names; anything unknown or absent is the first. */
export function parseTab(raw: string | null | undefined): ProjectSettingsTabKey {
	return PROJECT_SETTINGS_TABS.find((t) => t.key === raw)?.key ?? PROJECT_SETTINGS_TABS[0].key;
}

export const tabId = (base: string, key: string) => `${base}-tab-${key}`;
export const panelId = (base: string, key: string) => `${base}-panel-${key}`;
