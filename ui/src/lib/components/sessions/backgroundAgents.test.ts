import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { ApiError, stopSession, type DispatchedChild, type LabEvent } from '$lib/api';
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

const callEvent = (seq: number, call: string, kind: 'tool_started' | 'tool_finished') =>
	({ seq, kind, received_at: '2026-01-01T00:00:00Z', event: { agent_event: { [kind]: { tool_call_id: call } } } }) as unknown as LabEvent;

describe('background agents count (IMM-3098 review)', () => {
	it('leaves out a child whose blocking call is pending, and counts one whose call settled or is not loaded', () => {
		const events = [callEvent(1, 'tc-a', 'tool_started'), callEvent(2, 'tc-b', 'tool_started'), callEvent(3, 'tc-b', 'tool_finished')];
		render(BackgroundAgents, { props: { kids: [kid('a', 'running'), kid('b', 'running'), kid('c', 'running')], events, projectID: 'p' } });
		expect(screen.getByText('2 background agents running...')).toBeTruthy();
	});

	it('hides entirely when the only child is a pending blocking one', () => {
		render(BackgroundAgents, { props: { kids: [kid('a', 'running')], events: [callEvent(1, 'tc-a', 'tool_started')], projectID: 'p' } });
		expect(screen.queryByTestId('background-agents')).toBeNull();
	});

	it('measures elapsed time on the server clock', async () => {
		vi.useFakeTimers();
		vi.setSystemTime(new Date('2026-01-01T00:01:00Z'));
		// The server is 30s ahead of this device: the call started 60s ago by the server's clock.
		const events = [callEvent(1, 'tc-a', 'tool_started'), callEvent(2, 'tc-a', 'tool_finished')];
		render(BackgroundAgents, { props: { kids: [kid('a', 'running')], events, projectID: 'p', clockOffset: 30_000 } });
		await fireEvent.click(screen.getByRole('button', { name: /background agent running/ }));
		expect(screen.getByTestId('background-agent-time').textContent).toBe('1m 30s');
	});
});

describe('stopping a background agent (IMM-3098 review)', () => {
	it('shows the server reason on a refused stop and lets Stop be tried again', async () => {
		vi.mocked(stopSession).mockRejectedValue(new ApiError(403, 'POST /stop', { detail: 'You may not stop this session.' } as never));
		render(BackgroundAgents, { kids: [kid('a', 'running')], projectID: 'p' });
		await fireEvent.click(screen.getByRole('button', { name: /background agent running/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Stop Agent a' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop Agent a' }));
		expect((await screen.findByRole('alert')).textContent).toContain('You may not stop this session.');
		expect((screen.getByRole('button', { name: 'Stop Agent a' }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('marks the row stopping with Stop disabled after a successful stop', async () => {
		vi.mocked(stopSession).mockResolvedValue({} as never);
		render(BackgroundAgents, { kids: [kid('a', 'running')], projectID: 'p' });
		await fireEvent.click(screen.getByRole('button', { name: /background agent running/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Stop Agent a' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop Agent a' }));
		expect(await screen.findByText('stopping')).toBeTruthy();
		expect((screen.getByRole('button', { name: /Stopping Agent a/ }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('keeps the controlled list element while collapsed', () => {
		render(BackgroundAgents, { kids: [kid('a', 'running')], projectID: 'p' });
		const toggle = screen.getByRole('button', { name: /background agent running/ });
		expect(document.getElementById(toggle.getAttribute('aria-controls')!)).toBeTruthy();
		expect(toggle.querySelector('[role="status"]')).toBeNull();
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

	it.each([
		['queued', 'queued'],
		['failed', 'failed']
	])('keeps the turn badge for turn %s', (turn, label) => {
		const entry = {
			key: 'm1', source: 'message', at: '2026-01-01T00:00:00Z', type: 'user', kind: '', detail: text, turn, fresh: false, attachments: 0,
			json: { n: 1, created_by: 'subagent:c1', message: text }, text
		};
		render(SessionStream, { entries: [entry as never] });
		const card = screen.getByTestId('subagent-card');
		expect(card.querySelector('.turn')?.textContent).toBe(label);
		expect(document.querySelector('li')?.getAttribute('data-turn')).toBe(turn);
	});
});
