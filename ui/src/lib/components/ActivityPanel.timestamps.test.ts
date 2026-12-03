import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import { getMySettings, getSession, listSessionEvents, listUsers, type ActivitySession, type LabEvent } from '$lib/api';
import ActivityPanel from './ActivityPanel.svelte';

// IMM-2927: the Activity panel's stream follows the saved Timestamps switch, like the session view.

vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	getSession: vi.fn(),
	listSessionEvents: vi.fn(),
	getMySettings: vi.fn(),
	listUsers: vi.fn()
}));

const NOW = Date.parse('2026-11-15T12:00:00Z');
const ago = (s: number) => new Date(NOW - s * 1000).toISOString();
const row = {
	id: 'c8',
	organization: { id: 'org-b', slug: 'beta', name: 'Beta' },
	project: { id: 'p', slug: 'p', name: 'p' },
	title: 'T',
	status: 'running',
	state: 'running',
	waiting: false,
	attention: false,
	lost: false,
	detail: '',
	provider_name: 'Anthropic',
	model: 'm',
	created_by: 'u',
	created_at: ago(1000),
	updated_at: ago(100),
	state_since: ago(720),
	sub_agents: []
} as unknown as ActivitySession;

const events = [1, 2].map(
	(seq) =>
		({ seq, kind: 'message', received_at: `2026-11-15T11:59:0${seq}Z`, event: { agent_event: { agent_id: 'root', message: { text: `m${seq}` } } } }) as unknown as LabEvent
);

afterEach(() => {
	cleanup();
	vi.resetAllMocks();
});

async function open(timestamps: boolean | undefined) {
	vi.mocked(getMySettings).mockResolvedValue({ display: { messages: true, thoughts: true, tool_uses: true, hooks: false, timestamps } } as never);
	vi.mocked(getSession).mockResolvedValue({ session: { id: 'c8', status: 'running', title: 'T' }, messages: [], view: { roots: [], lost: false } } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events, next_after_seq: 2 } as never);
	vi.mocked(listUsers).mockResolvedValue({ users: [] } as never);
	return render(ActivityPanel, {
		row,
		multiOrg: false,
		now: NOW,
		meID: 'u-1',
		canStop: false,
		onselect: vi.fn(),
		onclose: vi.fn()
	});
}

describe('the Activity panel follows the Timestamps switch (IMM-2927)', () => {
	it('shows no times when the switch is off or unchosen', async () => {
		const view = await open(undefined);
		await vi.waitFor(() => expect(getMySettings).toHaveBeenCalled());
		await vi.waitFor(() => expect(view.container.querySelectorAll('li.entry').length).toBeGreaterThan(0));
		expect(view.container.querySelectorAll('time.at')).toHaveLength(0);
	});

	it('shows the time on each row when the saved switch is on', async () => {
		const view = await open(true);
		await vi.waitFor(() => expect(view.container.querySelectorAll('li.entry').length).toBeGreaterThan(0));
		await vi.waitFor(() => expect(view.container.querySelectorAll('time.at').length).toBeGreaterThan(0));
	});
});
