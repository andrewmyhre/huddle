import { redirect } from '@sveltejs/kit';
import { mergedSessionsTarget } from '$lib/sessions';
import type { PageLoad } from './$types';

/**
 * The Activity page is the home page now (IMM-2847, IMM-2939): an old /activity link, bookmark or admin link goes
 * straight to `/`, keeping a valid session and its tab and the list filters (IMM-2943). Permanent (308), with no body:
 * the route has no page of its own.
 */
export const load: PageLoad = ({ url }) => {
	redirect(308, mergedSessionsTarget(url.search));
};
