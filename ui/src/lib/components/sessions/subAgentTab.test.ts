import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionPage, listRequests, sendSessionMessage, type Session, type LabAgent } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';
import { newConv } from './sessionState';
import { typeMarkdown } from './editorTestKit';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listSessionPage: vi.fn(), listProjectProviders: vi.fn(), getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn(), sendSessionMessage: vi.fn() };
});

// IMM-2899: a sub-agent dispatched into a session of its own, as a tab backed by that session.

const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
const agent = (id: string, state: string, children: LabAgent[] = []) => ({ id, name: `name-${id}`, state, model: '', activity: '', error: '', provider_error: '', children }) as unknown as LabAgent;
const dispatched = (id: string, call: string) => ({ ...agent(id, 'WORKING'), session_id: id, parent_tool_call_id: call }) as unknown as LabAgent;
const view = () => ({ roots: [agent('main', 'IDLE', [dispatched('kid', 't1'), agent('inproc', 'WORKING')])], lost: false }) as never;

function ev(seq: number, agentID: string, text: string, kind = 'message') {
	const body = kind === 'message' ? { message: { text } } : { tool_started: { tool_call_id: `t${seq}`, name: 'Bash', input_summary: text } };
	return { seq, kind, received_at: `2026-01-01T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: agentID, ...body } } };
}

let scrollTop = 900;
const scrollTo = vi.fn();
const el = document.documentElement;
let boxHeight = 100;
let resizeCallbacks: (() => void)[] = [];

beforeEach(() => {
	vi.useFakeTimers();
	scrollTop = 900;
	scrollTo.mockReset();
	boxHeight = 100;
	resizeCallbacks = [];
	Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => 1000 });
	Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => 100 });
	Object.defineProperty(el, 'scrollTop', { configurable: true, get: () => scrollTop, set: (v) => (scrollTop = v) });
	Object.defineProperty(document, 'scrollingElement', { configurable: true, get: () => el });
	Object.defineProperty(window, 'scrollY', { configurable: true, get: () => scrollTop });
	window.scrollTo = ((o: ScrollToOptions) => {
		scrollTo(o);
		scrollTop = o.top ?? scrollTop;
	}) as never;
	vi.stubGlobal(
		'ResizeObserver',
		class {
			constructor(cb: () => void) {
				resizeCallbacks.push(cb);
			}
			observe() {}
			disconnect() {}
		}
	);
	Element.prototype.getBoundingClientRect = function () {
		return { top: 0, bottom: boxHeight, left: 0, right: 390, width: 390, height: boxHeight, x: 0, y: 0, toJSON() {} } as DOMRect;
	};
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockResolvedValue({ requests: [], truncated: false });
	vi.mocked(getSession).mockResolvedValue({ session: conv, messages: [], view: { roots: [] } } as never);
});
afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.resetAllMocks();
	vi.unstubAllGlobals();
});


/** A controller standing in for the child's session: no network, the events already read. */
function childOf(events: object[]) {
	const c = new SessionController('p');
	c.session = newConv({ ...conv, id: 'kid', title: 'coder' } as never);
	c.session.events = events as never;
	c.session.loaded = true;
	c.sync = vi.fn().mockResolvedValue(undefined) as never;
	return c;
}

async function mount(events: object[], kid: SessionController | null, extra: Record<string, unknown> = {}) {
	vi.mocked(listSessionEvents).mockResolvedValueOnce({ events, next_after_seq: events.length } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(conv);
	await vi.advanceTimersByTimeAsync(0);
	ctrl.session!.view = view();
	render(SessionThread, { ctrl, s: ctrl.session!, childCtrl: kid ? () => kid : undefined, ...extra });
	await vi.advanceTimersByTimeAsync(0);
	return ctrl;
}

const panel = () => screen.getByTestId('agent-panel');

describe('a dispatched sub-agent tab', () => {
	it('reads the child session\'s own stream, not the parent\'s', async () => {
		const kid = childOf([ev(1, 'child-main', 'child result words'), ev(2, 'child-main', 'ls child', 'tool_started')]);
		await mount([ev(1, 'kid', 'parent stream says this')], kid);
		await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Open name-kid' }));
		expect(panel().textContent).toContain('child result words');
		expect(panel().textContent).toContain('ls child');
		expect(panel().textContent).not.toContain('parent stream says this');
		expect(kid.sync).toHaveBeenCalledWith('kid');
	});

	it('opens from the parent\'s dispatch_agent tool call', async () => {
		const kid = childOf([ev(1, 'child-main', 'child result words')]);
		const started = { ...ev(2, 'main', 'dispatch', 'tool_started') } as never as { event: { agent_event: { tool_started: { tool_call_id: string; name: string } } } };
		started.event.agent_event.tool_started.tool_call_id = 't1';
		started.event.agent_event.tool_started.name = 'mcp__huddle__dispatch_agent';
		await mount([started], kid);
		expect(screen.queryByTestId('agent-tabs')).toBeNull();
		await fireEvent.click(screen.getByTestId('open-sub-agent'));
		expect(within(screen.getByTestId('agent-tabs')).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Main', 'name-kid']);
		expect(panel().textContent).toContain('child result words');
	});

	it('has no Open button on a call that dispatched nothing', async () => {
		const other = { ...ev(2, 'main', 'ls', 'tool_started') } as never as { event: { agent_event: { tool_started: { tool_call_id: string } } } };
		other.event.agent_event.tool_started.tool_call_id = 'not-dispatched';
		await mount([other], childOf([]));
		expect(screen.queryByTestId('open-sub-agent')).toBeNull();
	});

	it('stops following the child session when its tab is closed', async () => {
		const kid = childOf([ev(1, 'child-main', 'child result words')]);
		const destroy = vi.spyOn(kid, 'destroy');
		await mount([], kid);
		await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Open name-kid' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Close name-kid tab' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(destroy).toHaveBeenCalled();
	});

	it('an in-process sub-agent still reads the parent stream filtered by agent', async () => {
		await mount([ev(1, 'inproc', 'in process words'), ev(2, 'kid', 'not mine')], childOf([]));
		await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Open name-inproc' }));
		expect(panel().textContent).toContain('in process words');
		expect(panel().textContent).not.toContain('not mine');
	});
});

describe('a parent that has ended (no live view)', () => {
	async function ended(kid: SessionController) {
		const started = { ...ev(2, 'main', 'dispatch', 'tool_started') } as never as { event: { agent_event: { tool_started: { tool_call_id: string; name: string } } } };
		started.event.agent_event.tool_started.tool_call_id = 't1';
		started.event.agent_event.tool_started.name = 'mcp__huddle__dispatch_agent';
		vi.mocked(listSessionEvents).mockResolvedValueOnce({ events: [started], next_after_seq: 1 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.session!.view = null;
		ctrl.session!.session = { ...conv, dispatched_children: [{ id: 'kid', name: 'coder', status: 'stopped', parent_tool_call_id: 't1' }] } as never;
		render(SessionThread, { ctrl, s: ctrl.session!, childCtrl: () => kid });
		await vi.advanceTimersByTimeAsync(0);
	}

	it('still opens the child from the dispatch_agent call, labelled by the child\'s name', async () => {
		const kid = childOf([ev(1, 'child-main', 'finished work words')]);
		await ended(kid);
		await fireEvent.click(screen.getByTestId('open-sub-agent'));
		expect(within(screen.getByTestId('agent-tabs')).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Main', 'coder']);
		expect(panel().textContent).toContain('finished work words');
		expect(kid.sync).toHaveBeenCalledWith('kid');
	});

	it('says why the child session could not be read', async () => {
		const kid = childOf([]);
		kid.openError = { id: 'kid', notFound: true, message: 'This session was not found, or you do not have access to it.' };
		await ended(kid);
		await fireEvent.click(screen.getByTestId('open-sub-agent'));
		expect(screen.getByTestId('sub-agent-error').textContent).toContain('not found');
	});
});

describe('a direct link to a sub-agent session', () => {
	it('says whose sub-agent it is and links back to the parent', async () => {
		vi.mocked(getSession).mockResolvedValue({ session: { ...conv, id: 'boss', title: 'Christmas shopping' }, messages: [], view: null } as never);
		const kidConv = { ...conv, id: 'kid', parent_session_id: 'boss' } as never;
		const ctrl = new SessionController('p');
		ctrl.session = newConv(kidConv);
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', slug: 'p' } });
		await vi.advanceTimersByTimeAsync(0);
		const line = screen.getByTestId('sub-agent-of');
		expect(line.textContent).toContain('Sub-agent of Christmas shopping');
		expect(line.querySelector('a')!.getAttribute('href')).toBe('/?session=boss');
	});

	it('shows nothing for a session no parent started', async () => {
		await mount([], null);
		expect(screen.queryByTestId('sub-agent-of')).toBeNull();
	});
});

// IMM-3101: the box under a sub-agent's tab belongs to that session, never to the parent.
describe('the follow-up box under a sub-agent tab', () => {
	async function open() {
		const kid = childOf([ev(1, 'child-main', 'child words')]);
		// A child that has replied takes messages (IMM-3101).
		kid.session!.session = { ...kid.session!.session, status: 'idle' } as never;
		const ctrl = await mount([], kid);
		await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Open name-kid' }));
		return { kid, ctrl };
	}

	it('sends a message composed under the child tab to the child, not the parent', async () => {
		vi.mocked(sendSessionMessage).mockResolvedValue({ n: 1, prompt_id: 'p1', message: 'x', sent_at: '2026-01-01T00:00:01Z' } as never);
		await open();
		await typeMarkdown(screen.getByLabelText('Follow-up'), 'hello child');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(vi.mocked(sendSessionMessage)).toHaveBeenCalledTimes(1);
		expect(vi.mocked(sendSessionMessage).mock.calls[0][2]).toBe('kid');
		expect(vi.mocked(sendSessionMessage).mock.calls[0][3]).toContain('hello child');
	});

	it('sends from Main to the parent', async () => {
		vi.mocked(sendSessionMessage).mockResolvedValue({ n: 1, prompt_id: 'p1', message: 'x', sent_at: '2026-01-01T00:00:01Z' } as never);
		await mount([], childOf([]));
		await typeMarkdown(screen.getByLabelText('Follow-up'), 'hello parent');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(vi.mocked(sendSessionMessage).mock.calls[0][2]).toBe('c-1');
	});

	const openKid = async (kid: SessionController) => {
		await mount([], kid);
		await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Open name-kid' }));
	};

	it('shows a neutral wait note, with no box, before the sub-agent has replied', async () => {
		const kid = childOf([ev(1, 'child-main', 'child words')]);
		kid.session!.session = { ...kid.session!.session, single_reply: true, parent_session_id: 'c-1', status: 'running' } as never;
		await openKid(kid);
		const note = screen.getByTestId('single-reply-note');
		expect(note.textContent).toContain('working on its task');
		expect(note.textContent).toContain('once it has replied');
		expect(note.getAttribute('role')).toBeNull();
		expect(screen.queryByLabelText('Follow-up')).toBeNull();
		expect(vi.mocked(sendSessionMessage)).not.toHaveBeenCalled();
	});

	it('says the reply is being delivered for a stopped sub-agent whose first turn completed but is still single-reply', async () => {
		const kid = childOf([ev(1, 'child-main', 'child words')]);
		kid.session!.session = { ...kid.session!.session, single_reply: true, parent_session_id: 'c-1', status: 'stopped', summary: { turns: 1 } } as never;
		await openKid(kid);
		const note = screen.getByTestId('single-reply-note');
		expect(note.textContent).toContain('being delivered');
		expect(note.textContent).not.toContain('ended before it replied');
		expect(screen.queryByLabelText('Follow-up')).toBeNull();
	});

	it('says it ended before it replied for a stopped sub-agent with no completed turn', async () => {
		const kid = childOf([ev(1, 'child-main', 'child words')]);
		kid.session!.session = { ...kid.session!.session, single_reply: true, parent_session_id: 'c-1', status: 'stopped', summary: { turns: 0 } } as never;
		await openKid(kid);
		expect(screen.getByTestId('single-reply-note').textContent).toContain('ended before it replied');
	});

	it('shows the composer for an opened sub-agent that is idle after its reply', async () => {
		const kid = childOf([ev(1, 'child-main', 'child words')]);
		kid.session!.session = { ...kid.session!.session, parent_session_id: 'c-1', status: 'idle', summary: { turns: 1 } } as never;
		await openKid(kid);
		expect(screen.queryByTestId('single-reply-note')).toBeNull();
		expect(screen.getByLabelText('Follow-up')).toBeTruthy();
	});

	it('shows the composer once the sub-agent has replied, and Resume when it is stopped', async () => {
		const kid = childOf([ev(1, 'child-main', 'child words')]);
		kid.session!.session = { ...kid.session!.session, parent_session_id: 'c-1', status: 'stopped' } as never;
		await openKid(kid);
		expect(screen.queryByTestId('single-reply-note')).toBeNull();
		expect(screen.getByTestId('resume-button')).toBeTruthy();
	});

	it('shows a plain one-message note on a single-reply session no parent started', async () => {
		const ctrl = new SessionController('p');
		ctrl.session = newConv({ ...conv, id: 'solo', single_reply: true, status: 'running' } as never);
		render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', slug: 'p' } });
		await vi.advanceTimersByTimeAsync(0);
		const note = screen.getByTestId('single-reply-note');
		expect(note.textContent).toBe('This conversation takes one message.');
		expect(note.textContent).not.toMatch(/sub-agent|parent/i);
	});

	it('stops saying it is loading when the sub-agent could not be read', async () => {
		const kid = new SessionController('p');
		kid.sync = vi.fn().mockResolvedValue(undefined) as never;
		kid.openError = { id: 'kid', notFound: true, message: 'This session was not found, or you do not have access to it.' };
		await mount([], kid);
		await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Open name-kid' }));
		expect(screen.getByTestId('sub-agent-error')).toBeTruthy();
		expect(screen.queryByTestId('sub-agent-loading')).toBeNull();
	});
});
