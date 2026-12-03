import { redirect } from '@sveltejs/kit';
import { mergedSessionsTarget } from '$lib/sessions';
import type { PageLoad } from './$types';

/**
 * The Sessions page and the Session page are one page at `/` (IMM-2939): an old /sessions link, bookmark or
 * /activity redirect (which lands here) opens it, keeping a valid `?session=<id>` and its tab. Permanent (308),
 * with no body. The old list filters in the query go across (IMM-2943), so the pane's header applies them.
 */
export const load: PageLoad = ({ url }) => {
	redirect(308, mergedSessionsTarget(url.search));
};
