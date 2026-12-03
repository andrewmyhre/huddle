import { redirect } from '@sveltejs/kit';
import { adminRedirect } from '$lib/settingsTabs';
import type { PageLoad } from './$types';

/**
 * The Admin page is the Settings section now (IMM-2941): an old /admin link, bookmark or MCP sign-in callback
 * (`/admin?tab=mcp&mcp_result=...`) opens /settings/<section> with the rest of its query string kept. Permanent
 * (308), with no body: the route has no page of its own.
 */
export const load: PageLoad = ({ url }) => {
	redirect(308, adminRedirect(url.search));
};
