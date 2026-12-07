import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn() }));

afterEach(cleanup);

const thought = (seq: number, text: string): LabEvent =>
	({ seq, kind: 'thought', received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', thought: { text } } } }) as unknown as LabEvent;

describe('thought rows (IMM-3105)', () => {
	it('shows the full text, rendered as markdown, with no click and no expand button', () => {
		const { container } = render(SessionStream, { entries: sessionStream([], [thought(1, '\nFirst line\nSecond *line*')], false) });
		expect(container.querySelector('.thought')?.textContent).toContain('First line');
		expect(container.querySelector('.thought')?.textContent).toContain('Second line');
		expect(container.querySelector('.thought em')?.textContent).toBe('line');
		expect(container.querySelector('[data-type="thought"] .type')?.textContent).toBe('thought');
		expect(container.querySelector('[data-type="thought"] button.more')).toBeNull();
		expect(screen.queryByText('Hide thinking')).toBeNull();
	});

	it('shows the text as it streams in', async () => {
		const { container, rerender } = render(SessionStream, { entries: sessionStream([], [thought(1, 'Let me')], false) });
		expect(container.querySelector('.thought')?.textContent).toBe('Let me');
		await rerender({ entries: sessionStream([], [thought(1, 'Let me think')], false) });
		expect(container.querySelector('.thought')?.textContent).toContain('Let me think');
	});

	it('keeps Thinking and explains when there is no readable text', () => {
		const { container } = render(SessionStream, { entries: sessionStream([], [thought(1, '')], false) });
		expect(screen.getByTestId('thought-line').textContent).toBe('Thinking');
		expect(container.textContent).toContain('This model did not share its reasoning.');
	});
});
