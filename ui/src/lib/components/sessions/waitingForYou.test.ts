import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import type { LabView } from '$lib/api';
import { ApiError } from '$lib/api';
import StatusRow from './StatusRow.svelte';
import WaitingBar from './WaitingBar.svelte';
import { Announcer } from './liveAnnouncements.svelte';
import { waitingAnnouncement, waitingFor, waitingIDs, type Conv } from './sessionState';

afterEach(cleanup);

const perm = (id: string, answered = false, tool = 'Bash') => ({ request_id: id, tool_call_id: `c-${id}`, tool_name: tool, input_json: '{"command":\n "git status"}', input_truncated: false, answered, suggestions: [], always_allow: [] });
const quest = (id: string, answered = false) => ({ request_id: id, tool_call_id: `c-${id}`, answered, questions: [{ question: 'Which branch?', header: 'b', multi_select: false, options: [] }] });
const agent = (over: Record<string, unknown> = {}) => ({ id: 'a', name: 'Kit', state: 'AGENT_STATE_AWAITING_PERMISSION', children: [], permission_requests: [], question_requests: [], ...over });
const view = (roots: unknown[], lost = false) => ({ lost, roots }) as unknown as LabView;
const conv = (v: LabView | null) => ({ id: 's', view: v, session: { status: 'running', provider_name: 'p', model: 'm', image_id: '' }, messages: [], events: [] }) as unknown as Conv;

describe('waitingFor (IMM-2576)', () => {
	it('lists unanswered prompts and questions of every agent, sub-agents included', () => {
		const v = view([agent({ permission_requests: [perm('p1')], children: [agent({ question_requests: [quest('q1')], permission_requests: [perm('p2', true)] })] })]);
		const w = waitingFor(v);
		expect(waitingIDs(w)).toEqual(['p1', 'q1']);
		expect(w.total).toBe(2);
	});
	it('counts nothing for no tree or a lost one', () => {
		expect(waitingFor(null).total).toBe(0);
		expect(waitingFor(view([agent({ permission_requests: [perm('p1')] })], true)).total).toBe(0);
	});
	it('words the announcement for the new requests only', () => {
		const w = waitingFor(view([agent({ permission_requests: [perm('p1'), perm('p2', false, 'Edit')], question_requests: [quest('q1')] })]));
		expect(waitingAnnouncement(w, new Set(['p2', 'q1']))).toBe('Waiting for you: permission to run Edit; a question: Which branch?');
		expect(waitingAnnouncement(w, new Set())).toBe('');
	});
});

describe('Announcer.observeWaiting', () => {
	it('says a waiting request once, even one already waiting on open, and again for a new one', () => {
		const a = new Announcer();
		const one = waitingFor(view([agent({ permission_requests: [perm('p1')] })]));
		a.observeWaiting(one);
		expect(a.message).toBe('Waiting for you: permission to run Bash');
		a.message = '';
		a.observeWaiting(one);
		expect(a.message).toBe('');
		a.observeWaiting(waitingFor(view([agent({ permission_requests: [perm('p1'), perm('p2', false, 'Edit')] })])));
		expect(a.message).toBe('Waiting for you: permission to run Edit');
	});
	it('starts over after reset', () => {
		const a = new Announcer();
		const w = waitingFor(view([agent({ permission_requests: [perm('p1')] })]));
		a.observeWaiting(w);
		a.reset();
		a.observeWaiting(w);
		expect(a.message).toContain('Waiting for you');
	});
});

describe('WaitingBar', () => {
	const ctrl = (answerPrompt = vi.fn(async () => {})) => ({ answerPrompt }) as never;

	it('renders nothing when nothing waits, or when the answer is already sent', () => {
		const { container } = render(WaitingBar, { ctrl: ctrl(), s: conv(view([agent({ permission_requests: [perm('p1', true)] })])) });
		expect(container.querySelector('[data-testid="waiting-bar"]')).toBeNull();
		cleanup();
		const r = render(WaitingBar, { ctrl: ctrl(), s: conv(null) });
		expect(r.container.querySelector('[data-testid="waiting-bar"]')).toBeNull();
	});

	it('shows the tool and input with Allow and Deny, one tap each', async () => {
		const answer = vi.fn(async () => {});
		render(WaitingBar, { ctrl: ctrl(answer), s: conv(view([agent({ permission_requests: [perm('p1')] })])) });
		// The words belong to the status line (IMM-2575): the bar names itself for assistive tech but shows no label.
		expect(screen.getByRole('region', { name: 'Waiting for you' })).toBeTruthy();
		expect(screen.queryByText('Waiting for you')).toBeNull();
		expect(screen.getByTestId('waiting-what').textContent).toContain('Bash');
		expect(screen.getByTestId('waiting-what').textContent).toContain('{"command": "git status"}');
		await fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
		expect(answer).toHaveBeenCalledWith('p1', { allow: true });
		cleanup();
		render(WaitingBar, { ctrl: ctrl(answer), s: conv(view([agent({ permission_requests: [perm('p1')] })])) });
		await fireEvent.click(screen.getByRole('button', { name: 'Deny' }));
		expect(answer).toHaveBeenLastCalledWith('p1', { allow: false });
	});

	it('says how many more wait, and puts a prompt before a question', () => {
		render(WaitingBar, { ctrl: ctrl(), s: conv(view([agent({ question_requests: [quest('q1')], permission_requests: [perm('p1'), perm('p2')] })])) });
		expect(screen.getByText('+2 more')).toBeTruthy();
		expect(screen.getByTestId('waiting-what').textContent).toContain('Bash');
	});

	it('shows a question with an Answer button that brings its card into view', async () => {
		const card = document.createElement('div');
		card.setAttribute('data-request', 'q1');
		card.scrollIntoView = vi.fn();
		document.body.append(card);
		render(WaitingBar, { ctrl: ctrl(), s: conv(view([agent({ question_requests: [quest('q1')] })])) });
		expect(screen.getByTestId('waiting-what').textContent).toContain('Which branch?');
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Answer' }));
		expect(card.scrollIntoView).toHaveBeenCalled();
		card.remove();
	});

	it('shows the whole input, wrapped, and says when it was cut', () => {
		const long = `{"command":"${'echo hello && '.repeat(40)}tail-end"}`;
		render(WaitingBar, { ctrl: ctrl(), s: conv(view([agent({ permission_requests: [{ ...perm('p1'), input_json: long, input_truncated: true }] })])) });
		const input = screen.getByTestId('waiting-input');
		expect(input.textContent).toContain('tail-end');
		expect(input.getAttribute('title')).toBeNull();
		// jsdom does not apply component CSS: pin the rule in the source.
		expect(readFileSync('src/lib/components/sessions/WaitingBar.svelte', 'utf8')).toMatch(/\.input\.full\s*{[^}]*white-space:\s*pre-wrap/);
		expect(screen.getByTestId('waiting-cut').textContent).toContain('only its start');
	});

	it('does not say cut for a whole input', () => {
		render(WaitingBar, { ctrl: ctrl(), s: conv(view([agent({ permission_requests: [perm('p1')] })])) });
		expect(screen.queryByTestId('waiting-cut')).toBeNull();
	});

	it('answers once on a double tap: the buttons stay off after the POST returns, until the view drops the request', async () => {
		const answer = vi.fn(async () => {});
		const s = conv(view([agent({ permission_requests: [perm('p1')] })]));
		render(WaitingBar, { ctrl: ctrl(answer), s });
		const allow = screen.getByRole('button', { name: 'Allow' });
		await fireEvent.click(allow);
		await fireEvent.click(allow);
		await fireEvent.click(screen.getByRole('button', { name: 'Deny' }));
		expect(answer).toHaveBeenCalledTimes(1);
		expect((allow as HTMLButtonElement).disabled).toBe(true);
		expect(screen.queryByRole('alert')).toBeNull();
	});

	it('does not carry the previous prompt answered state or error to the next one', async () => {
		const answer = vi.fn(async (id: string) => {
			if (id === 'p1') throw new ApiError(409, { title: 'gone', status: 409 } as never);
		});
		const { rerender } = render(WaitingBar, { ctrl: ctrl(answer as never), s: conv(view([agent({ permission_requests: [perm('p1')] })])) });
		await fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
		await waitFor(() => expect(screen.getByRole('alert')).toBeTruthy());
		await rerender({ ctrl: ctrl(answer as never), s: conv(view([agent({ permission_requests: [perm('p2')] })])) });
		await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
		expect((screen.getByRole('button', { name: 'Allow' }) as HTMLButtonElement).disabled).toBe(false);
		await fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
		expect(answer).toHaveBeenLastCalledWith('p2', { allow: true });
	});

	it('shows why an answer failed', async () => {
		const answer = vi.fn(async () => {
			throw new ApiError(409, { title: 'gone', status: 409 } as never);
		});
		render(WaitingBar, { ctrl: ctrl(answer), s: conv(view([agent({ permission_requests: [perm('p1')] })])) });
		await fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('This prompt can no longer be answered.'));
	});
});

describe('status line and placement', () => {
	const stubCtrl = { imageOf: () => undefined, stopping: false } as never;
	it('does not say Waiting for you in the status row any more: the status line owns the words (IMM-2575)', () => {
		render(StatusRow, { ctrl: stubCtrl, s: conv(view([agent({ permission_requests: [perm('p1')] })])) });
		expect(screen.queryByTestId('waiting-for-you')).toBeNull();
		expect(screen.getByTestId('status-row').textContent).not.toContain('Waiting for you');
	});

	it('mounts the bar inside the sticky follow-up area, above the composer', () => {
		const src = readFileSync('src/lib/components/sessions/FollowUpBox.svelte', 'utf8');
		expect(src.indexOf('<WaitingBar')).toBeGreaterThan(src.indexOf('class="follow"'));
		expect(src.indexOf('<WaitingBar')).toBeLessThan(src.indexOf('<Composer'));
		expect(src).toMatch(/\.follow\s*{[^}]*position:\s*sticky[^}]*bottom:\s*0/);
	});
});
