import { ApiError, createApiClient, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * The signed-in user's own Claude subscriptions (IMM-2957): the client Account > Subscriptions calls, over the
 * registry routes of IMM-2956 and the login relay of IMM-2961 (/api/v1/me/subscriptions, keyed by the session's
 * subject; another user's subscription is a 404). Huddle stores no credential: the sign-in is Claude Code's own and the
 * code the user pastes back is relayed to it and forgotten, so nothing here keeps, logs or returns it.
 */
export type ClaudeSubscription = components['schemas']['ClaudeSubscription'];
export type SubscriptionLoginStart = components['schemas']['SubscriptionLoginStartOutputBody'];
export type SubscriptionLoginResult = components['schemas']['SubscriptionLoginOutputBody'];

export const ME_SUBSCRIPTIONS_PATH = '/api/v1/me/subscriptions' satisfies keyof paths;
export const ME_SUBSCRIPTION_PATH = '/api/v1/me/subscriptions/{subscriptionID}' satisfies keyof paths;
export const ME_SUBSCRIPTION_LOGIN_PATH = '/api/v1/me/subscriptions/{subscriptionID}/login' satisfies keyof paths;
export const ME_SUBSCRIPTION_LOGIN_CODE_PATH = '/api/v1/me/subscriptions/{subscriptionID}/login/code' satisfies keyof paths;
export const ME_SUBSCRIPTION_LOGOUT_PATH = '/api/v1/me/subscriptions/{subscriptionID}/logout' satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

/** The caller's subscriptions, oldest first: GET /me/subscriptions. */
export async function listSubscriptions(client: ApiClient = createApiClient()): Promise<ClaudeSubscription[]> {
	const { data, error, response } = await client.GET(ME_SUBSCRIPTIONS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ME_SUBSCRIPTIONS_PATH}`, problemOf(error));
	return data.subscriptions;
}

/** Register one: POST /me/subscriptions. 409 a name in use or the limit of 5, 422 a bad name, 503 volumes off. */
export async function createSubscription(
	client: ApiClient = createApiClient(),
	input: components['schemas']['CreateClaudeSubscriptionInputBody']
): Promise<ClaudeSubscription> {
	const { data, error, response } = await client.POST(ME_SUBSCRIPTIONS_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ME_SUBSCRIPTIONS_PATH}`, problemOf(error));
	return data.subscription;
}

/** Rename (empty clears the name) or make the default: PATCH /me/subscriptions/{id}. */
export async function patchSubscription(
	client: ApiClient = createApiClient(),
	subscriptionID: string,
	input: components['schemas']['PatchClaudeSubscriptionInputBody']
): Promise<ClaudeSubscription> {
	const { data, error, response } = await client.PATCH(ME_SUBSCRIPTION_PATH, { params: { path: { subscriptionID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${ME_SUBSCRIPTIONS_PATH}/${subscriptionID}`, problemOf(error));
	return data.subscription;
}

/** Remove it and its volume: DELETE /me/subscriptions/{id}. */
export async function deleteSubscription(client: ApiClient = createApiClient(), subscriptionID: string): Promise<void> {
	const { error, response } = await client.DELETE(ME_SUBSCRIPTION_PATH, { params: { path: { subscriptionID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${ME_SUBSCRIPTIONS_PATH}/${subscriptionID}`, problemOf(error));
}

/** Start the sign-in: POST .../login. The answer is the address to open in a browser. 409 while one is running. */
export async function startSubscriptionLogin(client: ApiClient = createApiClient(), subscriptionID: string): Promise<SubscriptionLoginStart> {
	const { data, error, response } = await client.POST(ME_SUBSCRIPTION_LOGIN_PATH, { params: { path: { subscriptionID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ME_SUBSCRIPTIONS_PATH}/${subscriptionID}/login`, problemOf(error));
	return data;
}

/**
 * Relay the pasted code#state: POST .../login/code. 422 carries the sign-in's reason. The code is a secret: it is sent
 * in the body and appears in no operation name, error or log line.
 */
export async function submitSubscriptionLoginCode(
	client: ApiClient = createApiClient(),
	subscriptionID: string,
	code: string
): Promise<SubscriptionLoginResult> {
	const { data, error, response } = await client.POST(ME_SUBSCRIPTION_LOGIN_CODE_PATH, { params: { path: { subscriptionID } }, body: { code } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ME_SUBSCRIPTIONS_PATH}/${subscriptionID}/login/code`, problemOf(error));
	return data;
}

/** Cancel a running sign-in: DELETE .../login. 404 when none is running (the caller may treat that as done). */
export async function cancelSubscriptionLogin(client: ApiClient = createApiClient(), subscriptionID: string): Promise<void> {
	const { error, response } = await client.DELETE(ME_SUBSCRIPTION_LOGIN_PATH, { params: { path: { subscriptionID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${ME_SUBSCRIPTIONS_PATH}/${subscriptionID}/login`, problemOf(error));
}

/** Sign out: POST .../logout. 409 while a sign-in runs, 502 when it failed (the status is unchanged). */
export async function logoutSubscription(client: ApiClient = createApiClient(), subscriptionID: string): Promise<SubscriptionLoginResult> {
	const { data, error, response } = await client.POST(ME_SUBSCRIPTION_LOGOUT_PATH, { params: { path: { subscriptionID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ME_SUBSCRIPTIONS_PATH}/${subscriptionID}/logout`, problemOf(error));
	return data;
}
