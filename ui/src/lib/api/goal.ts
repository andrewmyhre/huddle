import { ApiError, createApiClient, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * A session's goal (IMM-3059, server IMM-3057): an objective and free-text criteria that say it is done, with a status
 * (active, met, blocked, cleared). GET reads it (null when the session never had one), PUT sets or edits it (the status
 * goes back to active), DELETE clears it. PUT and DELETE are for the person who started the session or a Project
 * Manager: anyone else gets 403.
 */
export type SessionGoal = components['schemas']['SessionGoal'];
export type GoalInput = components['schemas']['GoalInput'];
export type GoalStatus = SessionGoal['status'];
/** A goal an agent proposed (IMM-3060): pending until the session's owner approves or rejects it. */
export type GoalProposal = components['schemas']['GoalProposal'];
/** The goal and the pending proposal, as GET reads them. */
export interface GoalState {
	goal: SessionGoal | null;
	proposal: GoalProposal | null;
}

const GOAL_PATH = '/api/v1/projects/{projectID}/sessions/{sessionID}/goal' satisfies keyof paths;
const APPROVE_PATH = '/api/v1/projects/{projectID}/sessions/{sessionID}/goal/proposal/approve' satisfies keyof paths;
const REJECT_PATH = '/api/v1/projects/{projectID}/sessions/{sessionID}/goal/proposal/reject' satisfies keyof paths;

/** The server's limits (docs/sessions.md, "A session's goal"). Characters, not bytes. */
export const OBJECTIVE_MAX = 300;
export const CRITERIA_MAX = 4000;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

const chars = (s: string) => Array.from(s).length;

/** What is wrong with a goal as typed, before it is sent; an empty object is a goal the server will accept. */
export function goalProblems(objective: string, criteria: string): { objective?: string; criteria?: string } {
	const out: { objective?: string; criteria?: string } = {};
	const o = objective.trim();
	if (o === '') out.objective = 'Say what the session is to achieve.';
	else if (chars(o) > OBJECTIVE_MAX) out.objective = `The objective is ${chars(o)} characters; the limit is ${OBJECTIVE_MAX}.`;
	else if (/[\r\n]/.test(o)) out.objective = 'The objective must be one line.';
	const c = criteria.trim();
	if (chars(c) > CRITERIA_MAX) out.criteria = `The criteria are ${chars(c)} characters; the limit is ${CRITERIA_MAX}.`;
	return out;
}

/** The body of a set or create: trimmed, the criteria left out when empty. */
export function goalBody(objective: string, criteria: string): GoalInput {
	const c = criteria.trim();
	return { objective: objective.trim(), ...(c !== '' ? { criteria: c } : {}) };
}

/** GET .../sessions/{sessionID}/goal: the goal and the pending proposal, each or null. */
export async function getSessionGoalState(client: ApiClient = createApiClient(), projectID: string, sessionID: string): Promise<GoalState> {
	const { data, error, response } = await client.GET(GOAL_PATH, { params: { path: { projectID, sessionID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${GOAL_PATH}`, problemOf(error));
	return { goal: data.goal ?? null, proposal: data.proposal ?? null };
}

/** GET .../sessions/{sessionID}/goal: the goal, or null. */
export async function getSessionGoal(client: ApiClient = createApiClient(), projectID: string, sessionID: string): Promise<SessionGoal | null> {
	return (await getSessionGoalState(client, projectID, sessionID)).goal;
}

/**
 * POST .../goal/proposal/approve: the pending proposal becomes the goal. `proposedAt` is the `proposed_at` of the
 * proposal that was shown, so a proposal replaced since is refused (409) rather than approved unseen.
 */
export async function approveGoalProposal(client: ApiClient = createApiClient(), projectID: string, sessionID: string, proposedAt: string): Promise<SessionGoal | null> {
	const { data, error, response } = await client.POST(APPROVE_PATH, { params: { path: { projectID, sessionID } }, body: { proposed_at: proposedAt } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${APPROVE_PATH}`, problemOf(error));
	return data.goal ?? null;
}

/** POST .../goal/proposal/reject: the pending proposal is discarded and the goal is not touched. */
export async function rejectGoalProposal(client: ApiClient = createApiClient(), projectID: string, sessionID: string, proposedAt: string): Promise<SessionGoal | null> {
	const { data, error, response } = await client.POST(REJECT_PATH, { params: { path: { projectID, sessionID } }, body: { proposed_at: proposedAt } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${REJECT_PATH}`, problemOf(error));
	return data.goal ?? null;
}

/** PUT .../goal: set or edit. */
export async function setSessionGoal(client: ApiClient = createApiClient(), projectID: string, sessionID: string, body: GoalInput): Promise<SessionGoal | null> {
	const { data, error, response } = await client.PUT(GOAL_PATH, { params: { path: { projectID, sessionID } }, body });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${GOAL_PATH}`, problemOf(error));
	return data.goal ?? null;
}

/** DELETE .../goal: clear it (the objective is kept, the status becomes cleared). */
export async function clearSessionGoal(client: ApiClient = createApiClient(), projectID: string, sessionID: string): Promise<SessionGoal | null> {
	const { data, error, response } = await client.DELETE(GOAL_PATH, { params: { path: { projectID, sessionID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `DELETE ${GOAL_PATH}`, problemOf(error));
	return data.goal ?? null;
}

/**
 * Whether the viewer may change the goal, from the participants read: undefined until that read has succeeded, so a
 * failed read (which leaves `you` empty) never takes the controls away; the server's 403 decides then.
 */
export function goalCanManage(p?: { loaded: boolean; loadError: string; you: { can_manage: boolean } } | null): boolean | undefined {
	return p && p.loaded && !p.loadError ? p.you.can_manage : undefined;
}
