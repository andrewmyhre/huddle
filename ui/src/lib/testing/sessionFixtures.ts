import type { DashboardSession } from '$lib/sessions';

/** An open session row as GET /api/v1/activity returns it, with the dashboard's optional fields. */
export function sessionRow(o: Partial<DashboardSession> = {}): DashboardSession {
	return {
		id: '11111111-1111-4111-8111-111111111111',
		organization: { id: 'o-1', slug: 'acme', name: 'Acme' },
		project: { id: 'p-1', slug: 'web', name: 'Web' },
		title: 'A session',
		status: 'running',
		state: 'running',
		waiting: false,
		attention: false,
		lost: false,
		detail: '',
		provider_name: 'Anthropic',
		model: 'claude-3-opus',
		created_by: 'u-1',
		created_at: '2026-11-20T10:00:00Z',
		updated_at: '2026-11-20T10:00:00Z',
		state_since: '2026-11-20T10:00:00Z',
		sub_agents: [],
		...o
	} as DashboardSession;
}
