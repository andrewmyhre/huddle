import { ApiError, createApiClient, problemText, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * The links between a workflow's steps (IMM-2030, epic IMM-1997): the client
 * the step editor's target pickers call. A link joins one output of a step (a
 * declared answer, or the implicit Any) to the step that runs next, or to End.
 * The routes:
 *
 *   GET, POST    /api/v1/orgs/{orgID}/workflows/{workflowID}/links
 *   DELETE       .../links/{linkID}
 *
 * The GET also carries the server's advice on the whole graph (`validation`,
 * `{ok, warnings}`): an unreachable step or a loop with no way out. An output with
 * no link ends the run. The advice never blocks a write. Creating a link
 * for an output replaces its links, unless `add` is sent: an output may then hold up to 10 links, which all run in parallel.
 */
export type WorkflowStepLink = components['schemas']['WorkflowStepLink'];
export type WorkflowValidation = components['schemas']['WorkflowValidation'];
export type GraphWarning = components['schemas']['GraphWarning'];

export const WORKFLOW_LINKS_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/links' satisfies keyof paths;
export const WORKFLOW_LINK_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/links/{linkID}' satisfies keyof paths;

export interface WorkflowGraphLinks {
	links: WorkflowStepLink[];
	validation: WorkflowValidation;
}

export interface WorkflowLinksRegistry {
	list(): Promise<WorkflowGraphLinks>;
	/**
	 * Links an output: answerID null is Any, toStepID null is End. By default it replaces every link of the output;
	 * with `add` it adds one more target (a parallel split, IMM-3164), 409 if that target is already linked.
	 */
	set(fromStepID: string, answerID: string | null, toStepID: string | null, add?: boolean): Promise<WorkflowStepLink>;
	remove(linkID: string): Promise<void>;
}

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

export function workflowLinksRegistry(orgID: string, workflowID: string, client?: ApiClient): WorkflowLinksRegistry {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const where = `/api/v1/orgs/${orgID}/workflows/${workflowID}/links`;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} ${where}`, problemOf(error));
	const ids = (linkID?: string) => ({ params: { path: { orgID, workflowID, ...(linkID ? { linkID } : {}) } } });
	return {
		async list() {
			const { data, error, response } = await c.GET(WORKFLOW_LINKS_PATH, ids());
			if (!response.ok || !data) throw fail('GET', response, error);
			return { links: (data.links ?? []) as WorkflowStepLink[], validation: data.validation as WorkflowValidation };
		},
		async set(fromStepID, answerID, toStepID, add = false) {
			const body = { from_step_id: fromStepID, ...(answerID ? { answer_id: answerID } : {}), ...(toStepID ? { to_step_id: toStepID } : {}), ...(add ? { add: true } : {}) };
			const { data, error, response } = await c.POST(WORKFLOW_LINKS_PATH, { ...ids(), body });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.link as WorkflowStepLink;
		},
		async remove(linkID) {
			const { error, response } = await c.DELETE(WORKFLOW_LINK_PATH, ids(linkID));
			if (!response.ok) throw fail('DELETE', response, error);
		}
	};
}

/** Plain words for a failed link call, by status. The server's own text is shown as text only. */
export function workflowLinkErrorText(e: unknown, what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 422) return detail !== '' ? `That link was not saved: ${detail}` : 'That link was not saved: the server refused it.';
		if (e.status === 403) return `You do not have permission to ${what} this workflow’s links.`;
		if (e.status === 404) return 'That step, link or workflow is already gone.';
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}
