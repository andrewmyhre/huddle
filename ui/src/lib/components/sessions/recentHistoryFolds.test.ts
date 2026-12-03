import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import SessionStream from '../SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import { foldToolCalls } from '$lib/foldToolCalls';
import type { LabEvent, LabQuestionRequest } from '$lib/api';
import { entrySeq, isOlderHistory } from './sessionState';
import { prependedCount } from './stickToBottom.svelte';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn().mockResolvedValue([]) }));

afterEach(cleanup);

const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;

const start = (seq: number) => ev(seq, 'tool_started', { tool_call_id: 't1', name: 'Bash', input_summary: 'ls' });
const finish = (seq: number) => ev(seq, 'tool_finished', { tool_call_id: 't1', status: 'TOOL_STATUS_OK', output: 'x' });
const stream = (events: LabEvent[]) => foldToolCalls(sessionStream([], events, false));

describe('folded rows and history (IMM-2585)', () => {
	it('reads the seq of a folded row from its parts, the oldest one', () => {
		const rows = stream([start(30), finish(45)]);
		expect(rows).toHaveLength(1);
		expect(rows[0].fold).toBeTruthy();
		expect(entrySeq(rows[0])).toBe(30);
		expect(isOlderHistory(rows[0], 40)).toBe(true);
		expect(isOlderHistory(rows[0], 30)).toBe(false);
	});

	it('reads the seq of a plain event, and none for a message', () => {
		const rows = stream([ev(5, 'message', { message: { text: 'hi' } })]);
		expect(entrySeq(rows[0])).toBe(5);
		expect(isOlderHistory(rows[0], 6)).toBe(true);
		expect(isOlderHistory(rows[0], 5)).toBe(false);
		expect(entrySeq({ source: 'message', json: { n: 1 } } as never)).toBeUndefined();
	});

	it('a tool call whose start arrives with an older stretch is the old first entry\'s place, not new content', () => {
		// Before: the result alone (its start is older), first entry key e45. After: folded, key f<start key>.
		const before = stream([finish(45), ev(46, 'message', { message: { text: 'a' } })]);
		expect(before[0].key).toBe('e45');
		const after = stream([ev(20, 'message', { message: { text: 'old' } }), start(30), finish(45), ev(46, 'message', { message: { text: 'a' } })]);
		expect(after.map((x) => x.key)).toEqual(['e20', 'fe30', 'e46']);
		// The old first entry now sits inside the fold, one row after the new e20: one entry was put in front.
		expect(prependedCount('e45', after)).toBe(1);
		// A fold that starts the list holds the old first entry: nothing was put in front.
		const only = stream([start(30), finish(45)]);
		expect(prependedCount('e45', only)).toBe(0);
	});
});

describe('a pending question older than the loaded stretch (IMM-2585)', () => {
	const live = (id: string): LabQuestionRequest =>
		({ request_id: id, tool_call_id: 'tc', answered: false, questions: [{ question: 'Which branch?', header: 'Branch', multi_select: false, options: [{ label: 'main', description: '' }] }] }) as never;

	it('draws its card from the live view when no loaded event holds it', () => {
		const entries = stream([ev(50, 'message', { message: { text: 'newer' } })]);
		const { container, getByTestId } = render(SessionStream, { entries, pendingQuestions: new Map([['q1', live('q1')]]) });
		expect(getByTestId('orphan-question')).toBeTruthy();
		expect(container.querySelector('[data-request="q1"]')).not.toBeNull();
		expect(container.textContent).toContain('Which branch?');
		// Answerable, not a dead copy: the choices are enabled and the send button is there.
		expect(container.querySelector('fieldset.choices')?.hasAttribute('disabled')).toBe(false);
		expect(container.querySelector('button.primary')).not.toBeNull();
	});

	it('draws nothing extra when the question\'s own row is loaded', () => {
		const entries = stream([ev(50, 'question_asked', { request_id: 'q1', questions: [{ question: 'Which branch?', options: [] }] })]);
		const { container } = render(SessionStream, { entries, pendingQuestions: new Map([['q1', live('q1')]]) });
		expect(container.querySelector('[data-testid="orphan-question"]')).toBeNull();
		expect(container.querySelectorAll('[data-request="q1"]')).toHaveLength(1);
	});

	it('does not draw one already answered', () => {
		const answered = { ...live('q1'), answered: true };
		const { container } = render(SessionStream, { entries: stream([ev(50, 'message', { message: { text: 'n' } })]), pendingQuestions: new Map([['q1', answered]]) });
		expect(container.querySelector('[data-testid="orphan-question"]')).toBeNull();
	});
});
