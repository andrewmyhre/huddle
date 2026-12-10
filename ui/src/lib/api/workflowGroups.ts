import { ApiError, createApiClient, problemText, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * The visual groups of a workflow's steps (IMM-3170, ADR 0005 section 4.4): a labelled box on the graph editor's
 * canvas around some of the steps. A group is visual only: it never changes how a run executes. A step is in a group
 * through its `group_id` (set with the steps client's PATCH), and deleting a group keeps its steps. The routes:
 *
 *   GET, POST        /api/v1/orgs/{orgID}/workflows/{workflowID}/groups
 *   PATCH, DELETE    .../groups/{groupID}
 *
 * No geometry is stored (the box is drawn around its members), and collapsed or expanded is kept in the browser.
 */
/** The colour names the server accepts (see `GROUP_COLORS` in `$lib/workflowGroups`). */
export type GroupColor = 'gray' | 'blue' | 'green' | 'amber' | 'red' | 'purple' | 'teal' | 'pink';
export type WorkflowGroup = Omit<components['schemas']['WorkflowGroup'], 'color'> & { color: GroupColor };

export const WORKFLOW_GROUPS_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/groups' satisfies keyof paths;
export const WORKFLOW_GROUP_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/groups/{groupID}' satisfies keyof paths;

export interface WorkflowGroupsRegistry {
	list(): Promise<WorkflowGroup[]>;
	create(body: { label: string; color?: GroupColor }): Promise<WorkflowGroup>;
	patch(groupID: string, body: { label?: string; color?: GroupColor }): Promise<WorkflowGroup>;
	/** Removes the group; its steps stay, in no group. */
	remove(groupID: string): Promise<void>;
}

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

export function workflowGroupsRegistry(orgID: string, workflowID: string, client?: ApiClient): WorkflowGroupsRegistry {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const where = `/api/v1/orgs/${orgID}/workflows/${workflowID}/groups`;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} ${where}`, problemOf(error));
	const ids = (groupID?: string) => ({ params: { path: { orgID, workflowID, ...(groupID ? { groupID } : {}) } } });
	return {
		async list() {
			const { data, error, response } = await c.GET(WORKFLOW_GROUPS_PATH, ids());
			if (!response.ok || !data) throw fail('GET', response, error);
			return (data.groups ?? []) as WorkflowGroup[];
		},
		async create(body) {
			const { data, error, response } = await c.POST(WORKFLOW_GROUPS_PATH, { ...ids(), body });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.group as WorkflowGroup;
		},
		async patch(groupID, body) {
			const { data, error, response } = await c.PATCH(WORKFLOW_GROUP_PATH, { ...ids(groupID), body });
			if (!response.ok || !data) throw fail('PATCH', response, error);
			return data.group as WorkflowGroup;
		},
		async remove(groupID) {
			const { error, response } = await c.DELETE(WORKFLOW_GROUP_PATH, ids(groupID));
			if (!response.ok) throw fail('DELETE', response, error);
		}
	};
}

/** Plain words for a failed group call, by status. The server's own text is shown as text only. */
export function workflowGroupErrorText(e: unknown, what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 422) return detail !== '' ? `That group was not saved: ${detail}` : 'That group was not saved: the server refused it.';
		if (e.status === 403) return `You do not have permission to ${what} this workflow’s groups.`;
		if (e.status === 404) return 'That group or workflow is already gone.';
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}
