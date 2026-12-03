import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionPage, listRequests, type Session, type LabAgent } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';
import { agentLabel, closeTab, MAIN_TABS, openTab } from './agentTabs';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listSessionPage: vi.fn(), listProjectProviders: vi.fn(), getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn() };
});

// IMM-2637: an agent's session as a tab in the session stream window.

const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
const agent = (id: string, state: string, children: LabAgent[] = []) => ({ id, name: `name-${id}`, state, model: '', activity: '', error: '', provider_error: '', children }) as unknown as LabAgent;
const view = (stateOfSub = 'WORKING') => ({ roots: [agent('main', 'IDLE', [agent('sub1', stateOfSub), agent('sub2', 'WORKING')])], lost: false }) as never;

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

async function mount(events: object[]) {
	vi.mocked(listSessionEvents).mockResolvedValueOnce({ events, next_after_seq: events.length } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(conv);
	await vi.advanceTimersByTimeAsync(0);
	ctrl.session!.view = view();
	render(SessionThread, { ctrl, s: ctrl.session! });
	await vi.advanceTimersByTimeAsync(0);
	return ctrl;
}

async function openAgent(id: string) {
	await fireEvent.click(screen.getByRole('button', { name: /agents? running|agents/i }));
	await fireEvent.click(await screen.findByRole('button', { name: `Open name-${id}` }));
}

const panel = () => screen.getByTestId('agent-panel');

describe('the Agents dialog Open action', () => {
	it('reports the agent id and closes the dialog; without a handler there is no Open button', async () => {
		const ctrl = new SessionController('p');
		const { newConv } = await import('./sessionState');
		ctrl.session = newConv(conv);
		ctrl.session.view = view();
		const AgentsDialog = (await import('./AgentsDialog.svelte')).default;
		const onopen = vi.fn();
		const r = render(AgentsDialog, { open: true, s: ctrl.session, ctrl, onopen });
		const n = screen.getAllByRole('button', { name: /^Open / }).length;
		expect(n).toBe(3);
		await fireEvent.click(screen.getByRole('button', { name: 'Open name-sub2' }));
		expect(onopen).toHaveBeenCalledWith('sub2');
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.queryByRole('button', { name: /^Open / })).toBeNull();
		r.unmount();
		render(AgentsDialog, { open: true, s: ctrl.session, ctrl });
		expect(screen.queryByRole('button', { name: /^Open / })).toBeNull();
	});
});

describe('agent tab helpers', () => {
	it('opens a tab once and selects it', () => {
		const a = openTab(MAIN_TABS, 'x', view());
		expect(a).toEqual({ ids: ['x'], active: 'x' });
		expect(openTab({ ids: ['x', 'y'], active: 'y' }, 'x', view())).toEqual({ ids: ['x', 'y'], active: 'x' });
	});

	it('selects Main when the main agent is opened', () => {
		expect(openTab({ ids: ['x'], active: 'x' }, 'main', view())).toEqual({ ids: ['x'], active: null });
	});

	it('closing the showing tab selects its left neighbour or Main; closing another keeps the selection', () => {
		expect(closeTab({ ids: ['a', 'b'], active: 'b' }, 'b')).toEqual({ ids: ['a'], active: 'a' });
		expect(closeTab({ ids: ['a', 'b'], active: 'a' }, 'a')).toEqual({ ids: ['b'], active: null });
		expect(closeTab({ ids: ['a', 'b'], active: 'b' }, 'a')).toEqual({ ids: ['b'], active: 'b' });
		expect(closeTab({ ids: ['a'], active: 'a' }, 'zzz')).toEqual({ ids: ['a'], active: 'a' });
	});

	it('names a tab from the tree, then from agent_started, then the id', () => {
		expect(agentLabel(view(), [], 'sub1')).toBe('name-sub1');
		const started = { seq: 1, kind: 'agent_started', received_at: '', event: { agent_event: { agent_id: 'gone', agent_started: { name: 'Reviewer' } } } } as never;
		expect(agentLabel(view(), [started], 'gone')).toBe('Reviewer');
		expect(agentLabel(null, [], 'gone')).toBe('gone');
	});
});

describe('the session stream window', () => {
	it('has no tab bar until an agent is opened, then Main is first and selected', async () => {
		await mount([ev(1, 'main', 'from main')]);
		expect(screen.queryByTestId('agent-tabs')).toBeNull();
		await openAgent('sub1');
		const tabs = within(screen.getByTestId('agent-tabs')).getAllByRole('tab');
		expect(tabs.map((t) => t.textContent)).toEqual(['Main', 'name-sub1']);
		expect(tabs[1].getAttribute('aria-selected')).toBe('true');
	});

	it('shows only that agent\'s events in the tab, messages and tool calls', async () => {
		await mount([ev(1, 'main', 'from main'), ev(2, 'sub1', 'sub one says hi'), ev(3, 'sub2', 'sub two says hi'), ev(4, 'sub1', 'ls sub', 'tool_started')]);
		await openAgent('sub1');
		expect(panel().textContent).toContain('sub one says hi');
		expect(panel().textContent).toContain('Ran');
		expect(panel().textContent).toContain('ls sub');
		expect(panel().textContent).not.toContain('sub two says hi');
		expect(panel().textContent).not.toContain('from main');
		// The main stream stays mounted under the tab, hidden.
		expect(document.querySelector('.streambox')!.hasAttribute('hidden')).toBe(true);
	});

	it('starts on Main with no tabs when another session is opened', async () => {
		vi.mocked(listSessionEvents).mockResolvedValueOnce({ events: [], next_after_seq: 0 } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		ctrl.session!.view = view();
		const r = render(SessionThread, { ctrl, s: ctrl.session! });
		await vi.advanceTimersByTimeAsync(0);
		await openAgent('sub1');
		expect(screen.getByTestId('agent-tabs')).toBeTruthy();
		const { newConv } = await import('./sessionState');
		await r.rerender({ ctrl, s: newConv({ ...conv, id: 'c-2' } as never) });
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.queryByTestId('agent-tabs')).toBeNull();
		expect(screen.queryByTestId('agent-panel')).toBeNull();
	});

	it('appends a new event of the agent live, and not another agent\'s', async () => {
		const ctrl = await mount([ev(1, 'sub1', 'first')]);
		await openAgent('sub1');
		expect(panel().textContent).toContain('first');
		ctrl.session!.events = [...ctrl.session!.events, ev(2, 'sub1', 'second arrives') as never, ev(3, 'sub2', 'other arrives') as never];
		await vi.advanceTimersByTimeAsync(0);
		expect(panel().textContent).toContain('second arrives');
		expect(panel().textContent).not.toContain('other arrives');
	});

	it('keeps the history of an agent that is out of the tree', async () => {
		const ctrl = await mount([ev(1, 'sub1', 'old words')]);
		await openAgent('sub1');
		ctrl.session!.view = { roots: [agent('main', 'IDLE')], lost: false } as never;
		await vi.advanceTimersByTimeAsync(0);
		expect(panel().textContent).toContain('old words');
		expect(screen.getByRole('tab', { name: 'sub1' })).toBeTruthy();
	});

	it('Main shows the whole stream again, and the agent tab stays open', async () => {
		await mount([ev(1, 'main', 'from main'), ev(2, 'sub1', 'sub one says hi')]);
		await openAgent('sub1');
		await fireEvent.click(screen.getByRole('tab', { name: 'Main' }));
		expect(screen.queryByTestId('agent-panel')).toBeNull();
		expect(document.querySelector('.streambox')!.hasAttribute('hidden')).toBe(false);
		expect(document.querySelector('.streambox')!.textContent).toContain('from main');
		expect(screen.getByRole('tab', { name: 'name-sub1' })).toBeTruthy();
	});

	it('closes a sub-agent tab and falls back to Main, which cannot be closed', async () => {
		await mount([ev(1, 'sub1', 'x')]);
		await openAgent('sub1');
		expect(screen.queryByRole('button', { name: /Close Main/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Close name-sub1 tab' }));
		expect(screen.queryByTestId('agent-tabs')).toBeNull();
		expect(screen.queryByTestId('agent-panel')).toBeNull();
		expect(document.querySelector('.streambox')!.hasAttribute('hidden')).toBe(false);
	});

	it('opens a second agent beside the first, and opening the same one twice adds no tab', async () => {
		await mount([]);
		await openAgent('sub1');
		await openAgent('sub2');
		await openAgent('sub1');
		expect(within(screen.getByTestId('agent-tabs')).getAllByRole('tab').map((t) => t.textContent)).toEqual(['Main', 'name-sub1', 'name-sub2']);
	});
});

// The tab is as usable on a phone as Main: it follows, it offers Jump to latest, and Main is left as it was.
describe('scrolling with agent tabs', () => {
	const scrollUp = async (to: number) => {
		scrollTop = to;
		await fireEvent.scroll(window);
	};

	it('an agent tab follows a live append at the bottom', async () => {
		const ctrl = await mount([ev(1, 'sub1', 'first')]);
		await openAgent('sub1');
		scrollTo.mockClear();
		ctrl.session!.events = [...ctrl.session!.events, ev(2, 'sub1', 'next') as never];
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo).toHaveBeenCalled();
		expect(screen.queryByTestId('agent-jump')).toBeNull();
	});

	it('an agent tab does not follow once scrolled up, and offers Jump to latest, which scrolls down', async () => {
		const ctrl = await mount([ev(1, 'sub1', 'first')]);
		await openAgent('sub1');
		await scrollUp(300);
		scrollTo.mockClear();
		ctrl.session!.events = [...ctrl.session!.events, ev(2, 'sub1', 'next') as never];
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo).not.toHaveBeenCalled();
		const jump = screen.getByTestId('agent-jump');
		expect(jump.textContent).toContain('1 new');
		await fireEvent.click(jump);
		expect(scrollTo).toHaveBeenCalled();
		expect(screen.queryByTestId('agent-jump')).toBeNull();
	});

	it('Main\'s Jump to latest is not drawn while an agent tab shows, and is again on Main', async () => {
		const ctrl = await mount([ev(1, 'main', 'one')]);
		await scrollUp(300);
		ctrl.session!.events = [...ctrl.session!.events, ev(2, 'main', 'two') as never];
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByRole('button', { name: /Jump to latest/ })).toBeTruthy();
		await openAgent('sub1');
		expect(screen.queryByRole('button', { name: /Jump to latest/ })).toBeNull();
		await fireEvent.click(screen.getByRole('tab', { name: 'Main' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByRole('button', { name: /Jump to latest/ })).toBeTruthy();
	});

	it('Main keeps its scroll position across a tab', async () => {
		await mount([ev(1, 'main', 'one')]);
		await scrollUp(420);
		await openAgent('sub1');
		scrollTop = 900; // the agent tab sits at its own bottom
		scrollTo.mockClear();
		await fireEvent.click(screen.getByRole('tab', { name: 'Main' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(scrollTo).toHaveBeenLastCalledWith(expect.objectContaining({ top: 420 }));
	});

	it('the hidden Main box measuring 0 is ignored: growth right after returning is still followed', async () => {
		await mount([ev(1, 'main', 'one')]);
		for (const cb of resizeCallbacks) cb(); // Main measured at 100
		await openAgent('sub1');
		boxHeight = 0;
		for (const cb of resizeCallbacks) cb(); // hidden: not a shrink
		await fireEvent.click(screen.getByRole('tab', { name: 'Main' }));
		await vi.advanceTimersByTimeAsync(0);
		scrollTo.mockClear();
		boxHeight = 150;
		for (const cb of resizeCallbacks) cb();
		expect(scrollTo).toHaveBeenCalled();
	});
});
