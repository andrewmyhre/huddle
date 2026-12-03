import type { SessionInvitation } from '$lib/api';

/** An open invitation as GET /api/v1/session-invitations returns it. */
export function inv(id: string, o: Partial<SessionInvitation> = {}): SessionInvitation {
	return {
		session_id: id,
		invited_at: '2026-11-22T10:00:00Z',
		invited_by: 'u-2',
		message: '',
		organization: { id: 'o-1', slug: 'acme', name: 'Acme' },
		project: { id: 'p-1', slug: 'web', name: 'Web' },
		status: 'idle',
		title: `Session ${id}`,
		...o
	};
}
