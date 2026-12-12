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
 *   GET                     /api/v1/orgs/{orgID}/workflows/{workflowID}/export  (YAML, IMM-3082)
 *   POST                    /api/v1/orgs/{orgID}/workflows/import              (YAML, IMM-3082)
 *
 * A PATCH sends only what changes: an omitted field is kept, and a null or
 * empty description clears it.
 */
export type Workflow = components['schemas']['Workflow'];
/** A declared input (IMM-3034): a run takes a value for it, and a step's prompt uses {{name}}. */
export type WorkflowDeclaredInput = components['schemas']['WorkflowDeclaredInput'];
/** An input as sent; `inputs` on a PATCH is the whole new list. */
export type WorkflowDeclaredInputIn = components['schemas']['WorkflowDeclaredInputIn'];
/** A declared output (IMM-3177): a name a caller reads, taken from one field of one of the workflow's steps. */
export type WorkflowDeclaredOutput = components['schemas']['WorkflowDeclaredOutput'];
/** An output as sent; `outputs` on a PATCH is the whole new list. */
export type WorkflowDeclaredOutputIn = components['schemas']['WorkflowDeclaredOutputIn'];
/** A section (IMM-3258): a named, coloured band over a run of top-level steps. */
export type WorkflowSection = components['schemas']['WorkflowSection'];
/** A section as sent; `sections` on a PATCH is the whole new list (IMM-3259). */
export type WorkflowSectionIn = components['schemas']['WorkflowSectionIn'];

export const WORKFLOWS_PATH = '/api/v1/orgs/{orgID}/workflows' satisfies keyof paths;
export const WORKFLOW_STEP_OPTIONS_PATH = '/api/v1/orgs/{orgID}/workflow-step-options' satisfies keyof paths;
export const WORKFLOW_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}' satisfies keyof paths;
export const WORKFLOW_EXPORT_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/export' satisfies keyof paths;
export const WORKFLOW_IMPORT_PATH = '/api/v1/orgs/{orgID}/workflows/import' satisfies keyof paths;

/** The most bytes an import file may have: the server's body limit (IMM-3082), checked in the browser first. */
export const WORKFLOW_YAML_MAX_BYTES = 1024 * 1024;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

export interface WorkflowsRegistry {
	list(): Promise<Workflow[]>;
	get(workflowID: string): Promise<Workflow>;
	create(body: { name: string; description?: string; inputs?: WorkflowDeclaredInputIn[] }): Promise<Workflow>;
	patch(workflowID: string, body: { name?: string; description?: string; inputs?: WorkflowDeclaredInputIn[]; outputs?: WorkflowDeclaredOutputIn[]; sections?: WorkflowSectionIn[] }): Promise<Workflow>;
	remove(workflowID: string): Promise<void>;
	/** The workflow as a YAML file, with the filename the server chose (`<slug>.yaml`). */
	exportYaml(workflowID: string): Promise<{ filename: string; file: Blob }>;
	/** Create a new workflow from YAML text. The server validates it all and writes nothing on a 400. */
	importYaml(yaml: string): Promise<Workflow>;
}

/** The filename in a `Content-Disposition` header (`attachment; filename=issue-flow.yaml`), or the fallback. */
export function filenameFrom(disposition: string | null, fallback = 'workflow.yaml'): string {
	const m = disposition?.match(/filename\*?=(?:UTF-8'')?"?([^";]+)"?/i);
	const name = m?.[1]?.trim();
	return name ? decodeURIComponent(name) : fallback;
}

/**
 * Save a blob as a file the browser downloads, through an object URL and a
 * link that carries the filename. The URL is released after the download has
 * had time to start.
 */
export function saveFile(file: Blob, filename: string): void {
	const url = URL.createObjectURL(file);
	const a = document.createElement('a');
	a.href = url;
	a.download = filename;
	a.rel = 'noopener';
	document.body.appendChild(a);
	a.click();
	a.remove();
	setTimeout(() => URL.revokeObjectURL(url), 30_000);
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
		},
		async exportYaml(workflowID) {
			const { data, error, response } = await c.GET(WORKFLOW_EXPORT_PATH, { ...ids(workflowID), parseAs: 'blob' });
			if (!response.ok || !data) throw fail('GET', response, error);
			return { filename: filenameFrom(response.headers.get('Content-Disposition')), file: data as Blob };
		},
		async importYaml(yaml) {
			// The body is the file's text, sent as is: no JSON encoding.
			const { data, error, response } = await c.POST(WORKFLOW_IMPORT_PATH, {
				...ids(),
				body: yaml,
				bodySerializer: (b: string) => b,
				headers: { 'Content-Type': 'application/yaml' }
			});
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.workflow as Workflow;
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
