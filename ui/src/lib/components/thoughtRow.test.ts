import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn() }));

afterEach(cleanup);

const thought = (seq: number, text: string): LabEvent =>
	({ seq, kind: 'thought', received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', thought: { text } } } }) as unknown as LabEvent;

describe('thought rows (IMM-3106)', () => {
	it('shows the first line collapsed and the full text expanded', async () => {
		const { container } = render(SessionStream, { entries: sessionStream([], [thought(1, '\nFirst line\nSecond *line*')], false) });
		const btn = screen.getByRole('button', { name: 'First line' });
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		expect(container.textContent).not.toContain('Second');
		await fireEvent.click(btn);
		expect(btn.getAttribute('aria-expanded')).toBe('true');
		expect(container.querySelector('.thought')?.textContent).toContain('Second line');
		expect(container.querySelector('.thought em')?.textContent).toBe('line');
	});

	it('shows the text as it streams in', async () => {
		const { rerender } = render(SessionStream, { entries: sessionStream([], [thought(1, 'Let me')], false) });
		expect(screen.getByRole('button', { name: 'Let me' })).toBeTruthy();
		await rerender({ entries: sessionStream([], [thought(1, 'Let me think')], false) });
		expect(screen.getByRole('button', { name: 'Let me think' })).toBeTruthy();
	});

	it('keeps Thinking and explains when there is no readable text', async () => {
		const { container } = render(SessionStream, { entries: sessionStream([], [thought(1, '')], false) });
		const btn = screen.getByRole('button', { name: 'Thinking' });
		await fireEvent.click(btn);
		expect(container.textContent).toContain('This model did not share its reasoning.');
	});
});
