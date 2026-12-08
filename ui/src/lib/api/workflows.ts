import { ApiError, createApiClient, problemText, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * An organization's workflows (IMM-2028, epic IMM-1997): the client the
 * Workflows tab calls. A workflow is a name and a description; its steps
 * (IMM-2029) and links (IMM-2030) are later routes under the same path. The
 * routes:
 *
 *   GET, POST               /api/v1/orgs/{orgID}/workflows
 *   GET, PATCH, DELETE      /api/v1/orgs/{orgID}/workflows/{workflowID}
 *
 * A PATCH sends only what changes: an omitted field is kept, and a null or
 * empty description clears it.
 */
export type Workflow = components['schemas']['Workflow'];
/** A declared input (IMM-3034): a run takes a value for it, and a step's prompt uses {{name}}. */
export type WorkflowDeclaredInput = components['schemas']['WorkflowDeclaredInput'];
/** An input as sent; `inputs` on a PATCH is the whole new list. */
export type WorkflowDeclaredInputIn = components['schemas']['WorkflowDeclaredInputIn'];

export const WORKFLOWS_PATH = '/api/v1/orgs/{orgID}/workflows' satisfies keyof paths;
export const WORKFLOW_STEP_OPTIONS_PATH = '/api/v1/orgs/{orgID}/workflow-step-options' satisfies keyof paths;
export const WORKFLOW_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}' satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

export interface WorkflowsRegistry {
	list(): Promise<Workflow[]>;
	get(workflowID: string): Promise<Workflow>;
	create(body: { name: string; description?: string; inputs?: WorkflowDeclaredInputIn[] }): Promise<Workflow>;
	patch(workflowID: string, body: { name?: string; description?: string; inputs?: WorkflowDeclaredInputIn[] }): Promise<Workflow>;
	remove(workflowID: string): Promise<void>;
}

/** The operations over one organization's workflows. */
export function workflowsRegistry(orgID: string, client?: ApiClient): WorkflowsRegistry {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} /api/v1/orgs/${orgID}/workflows`, problemOf(error));
	const ids = (workflowID?: string) => ({ params: { path: { orgID, ...(workflowID ? { workflowID } : {}) } } });
	return {
		async list() {
			const { data, error, response } = await c.GET(WORKFLOWS_PATH, ids());
			if (!response.ok || !data) throw fail('GET', response, error);
			return (data.workflows ?? []) as Workflow[];
		},
		async get(workflowID) {
			const { data, error, response } = await c.GET(WORKFLOW_PATH, ids(workflowID));
			if (!response.ok || !data) throw fail('GET', response, error);
			return data.workflow as Workflow;
		},
		async create(body) {
			const { data, error, response } = await c.POST(WORKFLOWS_PATH, { ...ids(), body });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.workflow as Workflow;
		},
		async patch(workflowID, body) {
			const { data, error, response } = await c.PATCH(WORKFLOW_PATH, { ...ids(workflowID), body });
			if (!response.ok || !data) throw fail('PATCH', response, error);
			return data.workflow as Workflow;
		},
		async remove(workflowID) {
			const { error, response } = await c.DELETE(WORKFLOW_PATH, ids(workflowID));
			if (!response.ok) throw fail('DELETE', response, error);
		}
	};
}

/**
 * The skill and profile names a step may use (IMM-3107): names only, for the
 * roles that write steps, who may not read the skill and profile lists.
 */
export async function workflowStepOptions(orgID: string, client?: ApiClient): Promise<{ skills: string[]; profiles: string[] }> {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const { data, error, response } = await c.GET(WORKFLOW_STEP_OPTIONS_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET /api/v1/orgs/${orgID}/workflow-step-options`, problemOf(error));
	return {
		skills: ((data.skills ?? []) as { name: string }[]).map((x) => x.name),
		profiles: ((data.profiles ?? []) as { name: string }[]).map((x) => x.name)
	};
}

/**
 * Plain words for a failed workflow call, by status. A 422 and a 409 carry the
 * server's own text, shown as text only. `what` is the verb for a 403.
 */
export function workflowErrorText(e: unknown, what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 422) return detail !== '' ? `That workflow was not saved: ${detail}` : 'That workflow was not saved: the server refused its fields.';
		if (e.status === 409) return detail !== '' ? detail : 'A workflow with that name already exists in this organization.';
		if (e.status === 403) return `You do not have permission to ${what} this organization’s workflows.`;
		if (e.status === 404) return 'That workflow is already gone.';
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}
