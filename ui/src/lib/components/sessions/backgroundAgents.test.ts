import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { stopSession, type DispatchedChild } from '$lib/api';
import BackgroundAgents from './BackgroundAgents.svelte';
import SessionStream from '$lib/components/SessionStream.svelte';
import { subAgentResult } from '$lib/subagentMessage';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, stopSession: vi.fn() };
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

const kid = (id: string, status: DispatchedChild['status'], name = `Agent ${id}`) => ({ id, name, status, parent_tool_call_id: `tc-${id}` }) as DispatchedChild;

describe('background agents status line (IMM-3098)', () => {
	it('counts running and starting children, hides finished ones and hides at zero', async () => {
		const { rerender } = render(BackgroundAgents, { kids: [kid('a', 'running'), kid('b', 'queued'), kid('c', 'idle'), kid('d', 'failed'), kid('e', 'stopped')], projectID: 'p' });
		expect(screen.getByText('2 background agents running...')).toBeTruthy();
		await rerender({ kids: [kid('a', 'running')], projectID: 'p' });
		expect(screen.getByText('1 background agent running...')).toBeTruthy();
		await rerender({ kids: [kid('a', 'stopped')], projectID: 'p' });
		expect(screen.queryByTestId('background-agents')).toBeNull();
	});

	it('expands to a row per child with state, ticking time and an Open link', async () => {
		vi.useFakeTimers();
		const onopenchild = vi.fn();
		render(BackgroundAgents, { kids: [kid('a', 'running'), kid('b', 'queued')], projectID: 'p', onopenchild });
		const toggle = screen.getByRole('button', { name: /background agents running/ });
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(toggle);
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		expect(screen.getAllByTestId('background-agent')).toHaveLength(2);
		expect(screen.getByText('starting')).toBeTruthy();
		expect(screen.getAllByTestId('background-agent-time')[0].textContent).toBe('0s');
		await vi.advanceTimersByTimeAsync(65_000);
		expect(screen.getAllByTestId('background-agent-time')[0].textContent).toBe('1m 05s');
		await fireEvent.click(screen.getByRole('button', { name: 'Open Agent a' }));
		expect(onopenchild).toHaveBeenCalledWith('a');
	});

	it('stops a child only after a confirm', async () => {
		vi.mocked(stopSession).mockResolvedValue({} as never);
		render(BackgroundAgents, { kids: [kid('a', 'running')], projectID: 'p' });
		await fireEvent.click(screen.getByRole('button', { name: /background agent running/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Stop Agent a' }));
		expect(stopSession).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop Agent a' }));
		expect(stopSession).toHaveBeenCalledTimes(1);
		expect(vi.mocked(stopSession).mock.calls[0].slice(1)).toEqual(['p', 'a']);
	});
});

describe('a sub-agent result message (IMM-3098)', () => {
	const text = '[Sub-agent finished] "Explore" (session c1) ended: completed.\n\nFound 3 handlers.';

	it('is detected by created_by', () => {
		expect(subAgentResult('subagent:c1', text)).toEqual({ childID: 'c1', title: 'Explore', outcome: 'completed', reply: 'Found 3 handlers.' });
		expect(subAgentResult('u-1', text)).toBeUndefined();
	});

	it('renders as a card with a collapsed reply, not as a person message', async () => {
		const onopenchild = vi.fn();
		const entry = {
			key: 'm1', source: 'message', at: '2026-01-01T00:00:00Z', type: 'user', kind: '', detail: text, turn: 'ok', fresh: false, attachments: 0,
			json: { n: 1, created_by: 'subagent:c1', message: text }, text
		};
		render(SessionStream, { entries: [entry as never], onopenchild });
		const card = screen.getByTestId('subagent-card');
		expect(card.textContent).toContain('Sub-agent finished:');
		expect(card.textContent).toContain('Explore');
		expect(card.textContent).toContain('(completed)');
		expect(document.querySelector('.author')).toBeNull();
		expect(screen.queryByText('Found 3 handlers.')).toBeNull();
		const more = screen.getByRole('button', { name: 'Show reply of Explore' });
		expect(more.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(more);
		expect(screen.getByText('Found 3 handlers.')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Open Explore' }));
		expect(onopenchild).toHaveBeenCalledWith('c1');
	});
});
