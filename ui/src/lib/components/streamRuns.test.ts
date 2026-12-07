import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import { foldToolCalls } from '$lib/foldToolCalls';
import type { LabEvent } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn() }));

afterEach(cleanup);

const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;
const start = (seq: number, id: string) => ev(seq, 'tool_started', { tool_call_id: id, name: 'Bash', input_summary: '{"command":"ls"}' });
const finish = (seq: number, id: string) => ev(seq, 'tool_finished', { tool_call_id: id, status: 'SUCCEEDED' });
const thought = (seq: number, text: string) => ev(seq, 'thought', { text });
const say = (seq: number, text: string) => ev(seq, 'message', { text });
const entriesOf = (events: LabEvent[]) => foldToolCalls(sessionStream([], events, false), { requests: new Map(), calls: new Map() });

describe('collapsed runs (IMM-3105)', () => {
	it('folds tools and thoughts into one line with counts, and expands on tap', async () => {
		const events = [say(1, 'hello'), start(2, 'a'), finish(3, 'a'), thought(4, 'Pondering\nmore'), start(5, 'b'), finish(6, 'b'), say(7, 'done')];
		const { container } = render(SessionStream, { entries: entriesOf(events) });
		const btn = screen.getByRole('button', { name: '2 tools, 1 thought' });
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		expect(container.querySelectorAll('li.folded').length).toBe(0);
		expect(container.querySelector('[data-type="thought"]')).toBeNull();
		await fireEvent.click(btn);
		expect(btn.getAttribute('aria-expanded')).toBe('true');
		expect(container.querySelectorAll('li.folded').length).toBe(2);
		await fireEvent.click(screen.getByRole('button', { name: 'Pondering' }));
		expect(container.querySelector('.thought')?.textContent).toContain('more');
	});

	it('shows a spinner while a call runs and the counts follow new events', async () => {
		const { container, rerender } = render(SessionStream, { entries: entriesOf([start(1, 'a'), thought(2, 'x')]) });
		expect(screen.getByTestId('run-text').textContent).toBe('1 tool, 1 thought');
		expect(container.querySelector('[data-testid="run-spinner"]')).not.toBeNull();
		await rerender({ entries: entriesOf([start(1, 'a'), thought(2, 'x'), start(3, 'b')]) });
		expect(screen.getByTestId('run-text').textContent).toBe('2 tools, 1 thought');
		await rerender({ entries: entriesOf([start(1, 'a'), thought(2, 'x'), start(3, 'b'), finish(4, 'a'), finish(5, 'b')]) });
		expect(container.querySelector('[data-testid="run-spinner"]')).toBeNull();
	});

	it('keeps a permission request and a question visible, outside the run', () => {
		const events = [
			thought(1, 'a'),
			start(2, 'a'),
			finish(3, 'a'),
			ev(4, 'question_asked', { request_id: 'q1', questions: [{ question: 'Which one?', options: [] }] }),
			start(5, 'b'),
			ev(6, 'permission_requested', { request_id: 'r1', tool_call_id: 'b', tool_name: 'Bash' })
		];
		const { container } = render(SessionStream, { entries: entriesOf(events) });
		expect(screen.getByRole('button', { name: '1 tool, 1 thought' })).toBeTruthy();
		expect(container.querySelector('[data-type="question_asked"]')).not.toBeNull();
		expect(container.querySelector('li.folded[data-state="pending"]')).not.toBeNull();
	});
});
