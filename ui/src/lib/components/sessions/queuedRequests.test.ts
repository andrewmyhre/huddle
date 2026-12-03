import { describe, expect, it, vi } from 'vitest';
import { createApiClient } from '$lib/api';
import { QueuedRequests } from './queuedRequests.svelte';

// IMM-2662: the queue asks /api/v1/requests for one session by its session_id query parameter. The fetch here
// records the URL, and any request it was not told to answer fails the test at once rather than hanging.
function recordingClient(answer: unknown) {
	const urls: string[] = [];
	const fetch = vi.fn(async (input: Request) => {
		urls.push(input.url);
		if (new URL(input.url).pathname !== '/api/v1/requests') throw new Error('unmocked request: ' + input.url);
		return new Response(JSON.stringify(answer), { status: 200, headers: { 'content-type': 'application/json' } });
	}) as unknown as typeof globalThis.fetch;
	return { client: createApiClient({ baseUrl: 'https://huddle.test', fetch }), urls };
}

describe('QueuedRequests.reload', () => {
	it('filters GET /api/v1/requests by the session_id query parameter', async () => {
		const { client, urls } = recordingClient({ requests: [{ n: 2, session_id: 's-1' }], truncated: false });
		const q = new QueuedRequests(client);
		await q.reload('s-1');
		expect(urls).toHaveLength(1);
		const u = new URL(urls[0]);
		expect(u.pathname).toBe('/api/v1/requests');
		expect(u.searchParams.get('session_id')).toBe('s-1');
		expect(u.searchParams.has('conversation_id')).toBe(false);
		expect(q.of('s-1', 2)?.n).toBe(2);
	});

	it('finds a request an older server sends with only conversation_id', async () => {
		const { client } = recordingClient({ requests: [{ n: 3, conversation_id: 's-9' }], truncated: false });
		const q = new QueuedRequests(client);
		await q.reload('s-9');
		expect(q.of('s-9', 3)?.n).toBe(3);
	});
});
