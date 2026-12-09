import { ApiError, createApiClient, problemText, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * The storage view (IMM-3153, epic IMM-3148): a read-only listing of the claims behind a project and a session.
 *
 *   GET /api/v1/projects/{projectID}/storage                          the project's files, sessions and extra volumes
 *   GET /api/v1/projects/{projectID}/sessions/{sessionID}/storage     the session's repositories, then the project's
 */
export type StorageClaim = components['schemas']['StorageClaim'];
export type StorageMount = components['schemas']['StorageMount'];

export const PROJECT_STORAGE_PATH = '/api/v1/projects/{projectID}/storage' satisfies keyof paths;
export const SESSION_STORAGE_PATH = '/api/v1/projects/{projectID}/sessions/{sessionID}/storage' satisfies keyof paths;

const fail = (what: string, response: Response, error: unknown) =>
	new ApiError(response.status, what, error && typeof error === 'object' ? (error as ConstructorParameters<typeof ApiError>[2]) : undefined);

/** GET .../projects/{projectID}/storage (ProjectIntegrations: Read, every member). */
export async function getProjectStorage(client: ApiClient = createApiClient(), projectID: string): Promise<StorageClaim[]> {
	const { data, error, response } = await client.GET(PROJECT_STORAGE_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw fail(`GET /api/v1/projects/${encodeURIComponent(projectID)}/storage`, response, error);
	return data.claims ?? [];
}

/** GET .../projects/{projectID}/sessions/{sessionID}/storage (Conversations: Read). */
export async function getSessionStorage(client: ApiClient = createApiClient(), projectID: string, sessionID: string): Promise<StorageClaim[]> {
	const { data, error, response } = await client.GET(SESSION_STORAGE_PATH, { params: { path: { projectID, sessionID } } });
	if (!response.ok || !data) throw fail(`GET /api/v1/projects/${encodeURIComponent(projectID)}/sessions/${encodeURIComponent(sessionID)}/storage`, response, error);
	return data.claims ?? [];
}

/** What the page says when the storage view cannot be read. */
export function storageErrorText(e: unknown): string {
	if (e instanceof ApiError) {
		if (e.status === 404) return 'Storage details are not available here.';
		return problemText(e.problem) || `The storage could not be read (${e.status}).`;
	}
	return 'The storage could not be read.';
}
