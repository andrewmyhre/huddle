import type { SideMenuItem } from '@andrewmyhre/web-base-ui';
import { isGlobalAdmin, type Me } from '$lib/api';

/**
 * The side menu's entries for the signed-in user (`me`, or null when signed
 * out or /me failed: then every gated entry is hidden) on `pathname`.
 *
 * Sessions and Projects show only once an organization is selected (`organizationSelected`, IMM-2599).
 * Sessions is current on `/` (and `/?session=...`), Projects on `/projects` and below (IMM-2798).
 *
 * Providers is not in the menu (IMM-2601): an organization's Providers tab is its page, so Organizations is current there. Entries show only when /me says the caller can
 * open: Queue (IMM-2024) for a role that
 * carries Requests: Read, the Sessions page for every signed-in user (IMM-2847)
 * (IMM-2251), Settings for the global Admin (IMM-2257, IMM-2941). The API still decides
 * the rows.
 */
export function menuItems(me: Me | null, pathname: string, organizationSelected = true): SideMenuItem[] {
	// A query or fragment is not part of the path: `/?session=abc` is the Sessions page (IMM-2798).
	const path = pathname.split(/[?#]/)[0];
	return [
		// Sessions is current on `/` and on any `/?session=...` (the query is stripped above).
		{ label: 'Sessions', href: '/', current: path === '/', visible: organizationSelected },
		// Projects is current on `/projects` and everything under it (IMM-2798).
		{ label: 'Projects', href: '/projects', current: path === '/projects' || path.startsWith('/projects/'), visible: organizationSelected },
		{ label: 'Organizations', href: '/orgs', current: pathname.startsWith('/orgs') },
		// Settings (IMM-2941, was Admin): the installation's own settings, for the global Admin. The signed-in user's own
		// settings (theme and palette) are Account > Appearance.
		{ label: 'Settings', href: '/settings', current: pathname.startsWith('/settings'), visible: isGlobalAdmin(me) },
		// Account (IMM-2750): connections, tokens, appearance. Hidden when signed out.
		{ label: 'Account', href: '/account', current: pathname.startsWith('/account'), visible: me !== null },
	];
}
