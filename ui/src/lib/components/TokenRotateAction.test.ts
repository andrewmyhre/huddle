import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/svelte';
import TokenRotateAction from './TokenRotateAction.svelte';
import type { ProjectToken } from '$lib/api';

const base: ProjectToken = {
	id: 't1',
	name: 'acme',
	role: 'Agent Client',
	permissions: [],
	status: 'active',
	created_by: 'u',
	created_at: '2026-11-01T00:00:00Z',
	last_used_at: null,
	expires_at: null,
	revoked_at: null,
	rotated_at: null
};

describe('TokenRotateAction (IMM-2842)', () => {
	it('asks to rotate the token it is given, and is disabled while busy', async () => {
		const rotate = vi.fn();
		const { rerender } = render(TokenRotateAction, { props: { token: base, rotate } });
		fireEvent.click(screen.getByRole('button', { name: 'Rotate' }));
		expect(rotate).toHaveBeenCalledWith(base);
		await rerender({ token: base, rotate, busy: true });
		expect((screen.getByRole('button', { name: 'Rotate' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('is absent for a revoked token and for one already rotated', () => {
		render(TokenRotateAction, { props: { token: { ...base, status: 'revoked', revoked_at: '2026-11-02T00:00:00Z' }, rotate: vi.fn() } });
		expect(screen.queryByRole('button', { name: 'Rotate' })).toBeNull();
		render(TokenRotateAction, { props: { token: { ...base, rotated_at: '2026-11-02T00:00:00Z' }, rotate: vi.fn() } });
		expect(screen.queryByRole('button', { name: 'Rotate' })).toBeNull();
	});
});
