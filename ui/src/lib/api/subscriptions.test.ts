import { describe, expect, it, vi } from 'vitest';
import { ApiError, type ApiClient } from './index';
import {
	cancelSubscriptionLogin,
	createSubscription,
	deleteSubscription,
	listSubscriptions,
	logoutSubscription,
	patchSubscription,
	startSubscriptionLogin,
	submitSubscriptionLoginCode
} from './subscriptions';

// Every call goes to the personal routes, and a refusal carries the status and no code: the module is mocked in the
// component tests, so this is where the paths, bodies and error text are pinned.
const ok = { response: { ok: true, status: 200 }, data: { subscriptions: [], subscription: { id: 's' }, url: 'https://claude.ai/oauth/authorize?x=1', status: 'active' } };
function fake(result: object = ok) {
	const fn = vi.fn(async (..._a: unknown[]) => result);
	return { client: { GET: fn, POST: fn, PATCH: fn, DELETE: fn } as unknown as ApiClient, fn };
}

describe('the subscriptions client (IMM-2957)', () => {
	it.each([
		['list', (c: ApiClient) => listSubscriptions(c), '/api/v1/me/subscriptions'],
		['create', (c: ApiClient) => createSubscription(c, { name: 'x' }), '/api/v1/me/subscriptions'],
		['patch', (c: ApiClient) => patchSubscription(c, 's', { is_default: true }), '/api/v1/me/subscriptions/{subscriptionID}'],
		['delete', (c: ApiClient) => deleteSubscription(c, 's'), '/api/v1/me/subscriptions/{subscriptionID}'],
		['login', (c: ApiClient) => startSubscriptionLogin(c, 's'), '/api/v1/me/subscriptions/{subscriptionID}/login'],
		['cancel', (c: ApiClient) => cancelSubscriptionLogin(c, 's'), '/api/v1/me/subscriptions/{subscriptionID}/login'],
		['code', (c: ApiClient) => submitSubscriptionLoginCode(c, 's', 'abc#def'), '/api/v1/me/subscriptions/{subscriptionID}/login/code'],
		['logout', (c: ApiClient) => logoutSubscription(c, 's'), '/api/v1/me/subscriptions/{subscriptionID}/logout']
	])('%s calls %s', async (_n, run, path) => {
		const { client, fn } = fake();
		await run(client);
		expect(fn.mock.calls[0][0]).toBe(path);
	});

	it('sends the code in the body, with the subscription id in the path', async () => {
		const { client, fn } = fake();
		await submitSubscriptionLoginCode(client, 's', 'abc#def');
		expect(fn.mock.calls[0][1]).toEqual({ params: { path: { subscriptionID: 's' } }, body: { code: 'abc#def' } });
	});

	it('names no code in the error of a refused code, and carries the problem for its reason', async () => {
		const { client } = fake({ response: { ok: false, status: 422 }, error: { detail: 'the sign-in refused the code' } });
		const err = await submitSubscriptionLoginCode(client, 's', 'SECRETCODE#STATE').catch((e) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err.status).toBe(422);
		expect(err.problem.detail).toBe('the sign-in refused the code');
		expect(JSON.stringify([err.message, err.operation, err.stack])).not.toContain('SECRETCODE');
	});

	it.each([
		['list', (c: ApiClient) => listSubscriptions(c)],
		['create', (c: ApiClient) => createSubscription(c, {})],
		['patch', (c: ApiClient) => patchSubscription(c, 's', {})],
		['delete', (c: ApiClient) => deleteSubscription(c, 's')],
		['login', (c: ApiClient) => startSubscriptionLogin(c, 's')],
		['cancel', (c: ApiClient) => cancelSubscriptionLogin(c, 's')],
		['logout', (c: ApiClient) => logoutSubscription(c, 's')]
	])('%s throws an ApiError with the status on a refusal', async (_n, run) => {
		const { client } = fake({ response: { ok: false, status: 409 }, error: { detail: 'busy' } });
		const err = await run(client).catch((e) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err.status).toBe(409);
	});
});
