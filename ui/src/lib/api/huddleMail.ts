import { ApiError, createApiClient, projectPath, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * A project's Huddle Mail opt-in (IMM-2755, epic IMM-2752): the client the
 * project's MCP tab calls. Huddle Mail is a built-in MCP server, off until a
 * Project Manager turns it on; it can be turned on only while the project's
 * organization has an enabled email backend (`backend` is `ready`).
 */
export type ProjectHuddleMail = components['schemas']['ProjectHuddleMail'];

export const HUDDLE_MAIL_PATH = '/api/v1/projects/{projectID}/mcp-servers/huddle-mail' satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);
const path = (projectID: string) => `${projectPath(projectID)}/mcp-servers/huddle-mail`;

/** GET .../mcp-servers/huddle-mail (ProjectMCPServers: Read, every member). */
export async function getHuddleMail(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectHuddleMail> {
	const { data, error, response } = await client.GET(HUDDLE_MAIL_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${path(projectID)}`, problemOf(error));
	return data;
}

/** PUT .../mcp-servers/huddle-mail (ProjectMCPServers: Patch). 422 while the organization has no ready email backend. */
export async function setHuddleMail(
	client: ApiClient = createApiClient(),
	projectID: string,
	enabled: boolean
): Promise<ProjectHuddleMail> {
	const { data, error, response } = await client.PUT(HUDDLE_MAIL_PATH, { params: { path: { projectID } }, body: { enabled } });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${path(projectID)}`, problemOf(error));
	return data;
}
