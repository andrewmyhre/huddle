import { redirect } from '@sveltejs/kit';
import type { PageLoad } from './$types';

/**
 * The old `/projects/<id>/sessions` (IMM-2553) is the project page's Sessions tab now (IMM-2779): redirect to
 * `/projects/<ref>`, keeping the query, which the page uses to select the project's organization. Not a page of its own.
 */
export const load: PageLoad = ({ params, url }) => {
	redirect(308, `/projects/${encodeURIComponent(params.slug)}${url.search}`);
};
