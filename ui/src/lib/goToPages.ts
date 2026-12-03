import type { Me } from '$lib/api';
import { SETTINGS_TABS, settingsHref, settingsMenu } from '$lib/settingsTabs';
import { accountMenu } from '$lib/accountMenu';

/**
 * The pages the go-to quick switcher lists (IMM-2942, step E of IMM-2937): sections and their menu items, in one list.
 * Step D (the section menus) extends THIS list when it moves a route or folds one into a section: add a row, give it
 * the `group` of its section, and gate it with `show`. Nothing else knows the pages.
 *
 * `group` is the section the row belongs to and is shown beside it and matched by the filter ("providers settings"
 * finds Providers). A top-level section has no group.
 */
export type GoToPage = {
	label: string;
	href: string;
	/** The section this item sits under; absent for a section itself. */
	group?: string;
	/** Whether the row is listed, given who is signed in and whether an organization is selected. */
	show: (ctx: { me: Me | null; organizationSelected: boolean }) => boolean;
};

/**
 * Settings and Account rows come from the sections' own menu definitions (`SETTINGS_TABS`, `accountMenu`), so a tab that
 * is added, renamed or moved there reaches the switcher with no edit here. A Settings row is listed under the same rule
 * `settingsMenu` applies (Tokens to those who may manage install tokens, Activity to the global Admin).
 */
const settingsRows: GoToPage[] = SETTINGS_TABS.map((t) => ({
	label: t.label,
	href: settingsHref(t.key),
	group: 'Settings',
	show: (c) => c.me !== null && settingsMenu(c.me, null).some((i) => i.key === t.key)
}));

/** Account's own entries; its Activity entry is the Sessions page, which is already a row. */
const accountRows: GoToPage[] = accountMenu('/')
	.filter((i) => i.key !== 'activity')
	.map((i) => ({ label: i.label, href: i.href, group: 'Account', show: (c) => c.me !== null }));

export const GO_TO_PAGES: readonly GoToPage[] = [
	{ label: 'Sessions', href: '/', show: (c) => c.organizationSelected },
	{ label: 'Organizations', href: '/orgs', show: () => true },
	{ label: 'Projects', href: '/projects', group: 'Organizations', show: (c) => c.organizationSelected },
	...settingsRows,
	...accountRows
];

/** The rows the switcher shows for this user: the list above, filtered by each row's own gate. */
export function goToPages(me: Me | null, organizationSelected = true): { label: string; href: string; group?: string }[] {
	return GO_TO_PAGES.filter((p) => p.show({ me, organizationSelected })).map(({ label, href, group }) => ({ label, href, group }));
}
