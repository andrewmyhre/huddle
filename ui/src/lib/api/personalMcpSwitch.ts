import { ApiError, createApiClient, type ApiClient } from "./index";
import type { components, paths } from "./openapi";

/**
 * The allow_personal_mcp switches of organizations and projects (IMM-2749,
 * epic IMM-2724). A personal MCP server attaches to a launch only when the
 * organization and the project both allow it. The default is off in a team
 * organization and its projects, and on in a personal one.
 */
export type OrgPersonalMcp =
  components["schemas"]["OrganizationPersonalMCPOutputBody"];
export type ProjectPersonalMcp =
  components["schemas"]["ProjectPersonalMCPOutputBody"];

const ORG_PATH = "/api/v1/orgs/{orgID}/personal-mcp" satisfies keyof paths;
const PROJECT_PATH =
  "/api/v1/projects/{projectID}/personal-mcp" satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem =>
  error && typeof error === "object" ? (error as Problem) : undefined;

/** GET /orgs/{orgID}/personal-mcp (Organizations: Read). */
export async function getOrgPersonalMcp(
  client: ApiClient = createApiClient(),
  orgID: string,
): Promise<OrgPersonalMcp> {
  const { data, error, response } = await client.GET(ORG_PATH, {
    params: { path: { orgID } },
  });
  if (!response.ok || !data)
    throw new ApiError(
      response.status,
      `GET /api/v1/orgs/${encodeURIComponent(orgID)}/personal-mcp`,
      problemOf(error),
    );
  return data;
}

/** PUT /orgs/{orgID}/personal-mcp (Organizations: Patch). */
export async function setOrgPersonalMcp(
  client: ApiClient = createApiClient(),
  orgID: string,
  allow: boolean,
): Promise<OrgPersonalMcp> {
  const { data, error, response } = await client.PUT(ORG_PATH, {
    params: { path: { orgID } },
    body: { allow_personal_mcp: allow },
  });
  if (!response.ok || !data)
    throw new ApiError(
      response.status,
      `PUT /api/v1/orgs/${encodeURIComponent(orgID)}/personal-mcp`,
      problemOf(error),
    );
  return data;
}

/** GET /projects/{projectID}/personal-mcp (Projects: Read). */
export async function getProjectPersonalMcp(
  client: ApiClient = createApiClient(),
  projectID: string,
): Promise<ProjectPersonalMcp> {
  const { data, error, response } = await client.GET(PROJECT_PATH, {
    params: { path: { projectID } },
  });
  if (!response.ok || !data)
    throw new ApiError(
      response.status,
      `GET /api/v1/projects/${encodeURIComponent(projectID)}/personal-mcp`,
      problemOf(error),
    );
  return data;
}

/** PUT /projects/{projectID}/personal-mcp (Projects: Patch). */
export async function setProjectPersonalMcp(
  client: ApiClient = createApiClient(),
  projectID: string,
  allow: boolean,
): Promise<ProjectPersonalMcp> {
  const { data, error, response } = await client.PUT(PROJECT_PATH, {
    params: { path: { projectID } },
    body: { allow_personal_mcp: allow },
  });
  if (!response.ok || !data)
    throw new ApiError(
      response.status,
      `PUT /api/v1/projects/${encodeURIComponent(projectID)}/personal-mcp`,
      problemOf(error),
    );
  return data;
}
