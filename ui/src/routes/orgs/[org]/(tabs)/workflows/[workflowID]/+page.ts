import { redirect } from '@sveltejs/kit';
import type { PageLoad } from './$types';

/** IMM-3231: the classic workflow editor is retired; its URL goes to the workflow editor. */
export const load: PageLoad = ({ params }) => {
	redirect(308, `/orgs/${params.org}/workflows/${params.workflowID}/editor`);
};
