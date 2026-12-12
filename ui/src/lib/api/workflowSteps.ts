import { ApiError, createApiClient, problemText, type ApiClient } from './index';
import type { components, paths } from './openapi';
import type { OutputField } from './outputFields';

/**
 * A workflow's steps (IMM-2029, epic IMM-1997): the client the step editor
 * calls. A step sends one prompt and declares the answers it can return; every
 * step also has an implicit "Any" output that the server never stores, so it is
 * not in `answers` and may not be declared. A step may name a skill, by name,
 * and a profile, also by name (IMM-3034), which resolve when the workflow runs. The routes:
 *
 *   GET, POST               /api/v1/orgs/{orgID}/workflows/{workflowID}/steps
 *   GET, PATCH, DELETE      .../steps/{stepID}
 *
 *   PUT                     .../steps/layout   (IMM-3037: the canvas place of steps, one request)
 *
 * An answer may carry a `condition` (when to pick it): omitted keeps the stored one, null or empty clears it. A step has a
 * canvas place, `canvas_x` and `canvas_y`, null until placed; the layout write changes nothing else, not even updated_at.
 *
 * A PATCH sends only what changes; `position` moves the step (0 is first). `answers` is the whole list, and an entry keeps its answer through its id.
 */
export type WorkflowStep = components['schemas']['WorkflowStep'];
/** One declared answer of a step. Its id is stable: a rename keeps it, and links (IMM-2030) will key on it. */
export type StepAnswer = components['schemas']['StepAnswer'];
/** An answer as sent: with an id it keeps that answer (a rename or a move), without one it is new, and a step's answer left out of the list is removed. */
export type AnswerInput = components['schemas']['AnswerInput'];

export const WORKFLOW_STEPS_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/steps' satisfies keyof paths;
export const WORKFLOW_LAYOUT_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/steps/layout' satisfies keyof paths;
export const WORKFLOW_STEP_PATH = '/api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}' satisfies keyof paths;

/** The implicit output every step has. Shown, never sent. */
export const ANY_ANSWER = 'Any';

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

/** What a step is (IMM-3164): fixed when it is created. */
export type StepKind = NonNullable<WorkflowStep['kind']>;

export interface StepFields {
	name: string;
	/** On create only: a patch may repeat the step's own kind but not change it. Omitted is a prompt step. */
	kind: StepKind;
	/** sub_workflow and for_each: the workflow to run. On patch null clears it. */
	call_workflow_id: string | null;
	/** sub_workflow and for_each: each input of the called workflow mapped to a template. On patch it is the whole new mapping. */
	input_map: Record<string, string>;
	/** for_each: the bare path of the list to run over. */
	list_path: string;
	/** for_each: how many items run at once, 1 to 4. */
	concurrency: number;
	/** join: its fan-in rule (IMM-3193), all_succeed when omitted. Not null; another kind takes only all_succeed. */
	join_rule: WorkflowStep['join_rule'];
	prompt: string;
	answers: AnswerInput[];
	skill: string;
	/** The profile the step runs on, by name; empty is the project default. */
	profile: string;
	/** Optional pod limits (IMM-3094), Kubernetes quantities. On create omit to inherit; on patch omit keeps, null or empty clears. */
	memory_limit: string | null;
	memory_request: string | null;
	cpu_limit: string | null;
	/** The structured output a prompt step declares (IMM-3176). Omit to keep, an empty list goes back to free output. */
	output_fields: OutputField[];
	/** An approval gate's shown outputs (IMM-3179): up to 10 paths such as steps.build.output.url. */
	show_outputs: string[];
	/**
	 * IMM-3225: the for_each whose body the step is in (IMM-3217, ADR 0006). On create omit for the top level; on patch
	 * omit to keep, null moves the step to the top level.
	 */
	parent_step_id: string | null;
	/**
	 * IMM-3222 (ADR 0006 3.5): each finished execution of the step appends an entry to its for-each's `yields`. Only a
	 * step in a for-each body may yield (422 otherwise, also for a move to the top level that does not send false). On
	 * patch omit to keep; not null.
	 */
	yield: boolean;
}

export interface WorkflowStepsRegistry {
	list(): Promise<WorkflowStep[]>;
	create(body: Partial<StepFields> & { name: string }): Promise<WorkflowStep>;
	/**
	 * `group_id` puts the step in a visual group (IMM-3170), null takes it out; omitted keeps it. IMM-3239: `replace_body`
	 * with a `call_workflow_id` turns a for_each's body into the call in one write, the body steps deleted with it.
	 * `expect_body` (required with it) lists the direct body step ids the caller means to delete; any other body is a 409.
	 */
	patch(stepID: string, body: Partial<StepFields> & { position?: number; group_id?: string | null; replace_body?: boolean; expect_body?: string[] }): Promise<WorkflowStep>;
	remove(stepID: string): Promise<void>;
	/** Places the steps on the canvas in one request (all or nothing) and returns every step in order. */
	setLayout(steps: StepPlace[]): Promise<WorkflowStep[]>;
}

/** One step's canvas place, each from -100000 to 100000. */
export type StepPlace = components['schemas']['WorkflowLayoutStep'];

/** The operations over one workflow's steps. */
export function workflowStepsRegistry(orgID: string, workflowID: string, client?: ApiClient): WorkflowStepsRegistry {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const where = `/api/v1/orgs/${orgID}/workflows/${workflowID}/steps`;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} ${where}`, problemOf(error));
	const ids = (stepID?: string) => ({ params: { path: { orgID, workflowID, ...(stepID ? { stepID } : {}) } } });
	return {
		async list() {
			const { data, error, response } = await c.GET(WORKFLOW_STEPS_PATH, ids());
			if (!response.ok || !data) throw fail('GET', response, error);
			return (data.steps ?? []) as WorkflowStep[];
		},
		async create(body) {
			const { data, error, response } = await c.POST(WORKFLOW_STEPS_PATH, { ...ids(), body });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.step as WorkflowStep;
		},
		async patch(stepID, body) {
			const { data, error, response } = await c.PATCH(WORKFLOW_STEP_PATH, { ...ids(stepID), body });
			if (!response.ok || !data) throw fail('PATCH', response, error);
			return data.step as WorkflowStep;
		},
		async remove(stepID) {
			const { error, response } = await c.DELETE(WORKFLOW_STEP_PATH, ids(stepID));
			if (!response.ok) throw fail('DELETE', response, error);
		},
		async setLayout(steps) {
			const { data, error, response } = await c.PUT(WORKFLOW_LAYOUT_PATH, { ...ids(), body: { steps } });
			if (!response.ok || !data) throw fail('PUT', response, error);
			return (data.steps ?? []) as WorkflowStep[];
		}
	};
}

/**
 * Plain words for a failed step call, by status. A 422 and a 409 carry the
 * server's own text, shown as text only. `what` is the verb for a 403.
 */
export function workflowStepErrorText(e: unknown, what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 422) return detail !== '' ? `That step was not saved: ${detail}` : 'That step was not saved: the server refused its fields.';
		if (e.status === 409) return detail !== '' ? detail : 'A step with that name already exists in this workflow.';
		if (e.status === 403) return `You do not have permission to ${what} this workflow’s steps.`;
		if (e.status === 404) return 'That step or workflow is already gone.';
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}
