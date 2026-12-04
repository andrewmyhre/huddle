import { ApiError, createApiClient, type ApiClient } from "./index";
import type { components, paths } from "./openapi";

/**
 * An organization's email backend (IMM-2753, epic IMM-2752): the client the
 * organization's Email tab calls. Secrets are write-only: an answer says only
 * whether one is stored (has_secret, has_password), and nothing here keeps or
 * logs one, it goes up once.
 */
export type OrgEmail = components["schemas"]["OrganizationEmailSettings"];
export type SetOrgEmailInput = Omit<
  NonNullable<
    paths["/api/v1/orgs/{orgID}/email"]["put"]["requestBody"]
  >["content"]["application/json"],
  "$schema"
>;
export type OrgEmailTestResult =
  components["schemas"]["OrganizationEmailTestOutputBody"];

export const ORG_EMAIL_PATH =
  "/api/v1/orgs/{orgID}/email" satisfies keyof paths;
export const ORG_EMAIL_TEST_PATH =
  "/api/v1/orgs/{orgID}/email/test" satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem =>
  error && typeof error === "object" ? (error as Problem) : undefined;
const path = (orgID: string) =>
  `/api/v1/orgs/${encodeURIComponent(orgID)}/email`;

/** GET .../email (OrganizationIntegrations: Read). `configured` is false while there is no backend. */
export async function getOrgEmail(
  client: ApiClient = createApiClient(),
  orgID: string,
): Promise<OrgEmail> {
  const { data, error, response } = await client.GET(ORG_EMAIL_PATH, {
    params: { path: { orgID } },
  });
  if (!response.ok || !data)
    throw new ApiError(response.status, `GET ${path(orgID)}`, problemOf(error));
  return data;
}

/** PUT .../email (OrganizationIntegrations: Patch). 422 says which rule the body broke. */
export async function setOrgEmail(
  client: ApiClient = createApiClient(),
  orgID: string,
  body: SetOrgEmailInput,
): Promise<OrgEmail> {
  const { data, error, response } = await client.PUT(ORG_EMAIL_PATH, {
    params: { path: { orgID } },
    body,
  });
  if (!response.ok || !data)
    throw new ApiError(response.status, `PUT ${path(orgID)}`, problemOf(error));
  return data;
}

/** POST .../email/test: one message to the caller's own address. 502 carries the backend's refusal. */
export async function sendOrgEmailTest(
  client: ApiClient = createApiClient(),
  orgID: string,
): Promise<OrgEmailTestResult> {
  const { data, error, response } = await client.POST(ORG_EMAIL_TEST_PATH, {
    params: { path: { orgID } },
  });
  if (!response.ok || !data)
    throw new ApiError(
      response.status,
      `POST ${path(orgID)}/test`,
      problemOf(error),
    );
  return data;
}
