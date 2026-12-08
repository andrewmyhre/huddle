import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import type { Session, SessionMessage } from '$lib/api';
import { narrow } from '$lib/narrow.svelte';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import { sessionChrome } from './sessionChrome.svelte';
import { ParticipantsController } from './participants.svelte';
import SessionThread from './SessionThread.svelte';
import FollowUpBox from './FollowUpBox.svelte';
import AgentSwitcher from './AgentSwitcher.svelte';
import PeopleMenu from './PeopleMenu.svelte';

// IMM-3104: a phone's session view is one row above the stream (the page's bar, with the agent switcher and the people
// control) and one below it (the composer). happy-dom does no layout, so what is pinned is the structure and the names.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn().mockResolvedValue({ default: null, providers: [] }),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listRequests: vi.fn(),
		listProjectImages: vi.fn().mockResolvedValue({ default_image_id: '', images: [] })
	};
});

const kids = [
	{ id: 'k1', name: 'coder', status: 'running' },
	{ id: 'k2', name: 'reviewer', status: 'idle' }
];
const running = { message_id: 'm', turn_id: 't1', queued: false, completed_at: null, sent_at: '2026-01-01T00:00:00Z', consumed_at: '2026-01-01T00:00:01Z' } as unknown as SessionMessage;

function session(extra: Record<string, unknown> = {}) {
	const ctrl = new SessionController('p');
	ctrl.session = newConv({ id: 'c-1', title: 'My session', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z', context: { used_tokens: 500, window_tokens: 1000, fraction: 0.5 }, ...extra } as unknown as Session);
	ctrl.session.view = { roots: [{ id: 'a', name: 'Main', state: 'AGENT_STATE_WORKING', children: [] }], lost: false } as never;
	return ctrl;
}

function thread(ctrl: SessionController) {
	return render(SessionThread, { ctrl, s: ctrl.session!, projectFiles: { projectID: 'p', organization: 'acme', slug: 'research', sessionID: 'c-1' }, tab: 'chat' });
}

beforeEach(() => {
	vi.stubGlobal('IntersectionObserver', class { observe() {} unobserve() {} disconnect() {} });
});
afterEach(() => {
	cleanup();
	narrow.current = false;
	vi.unstubAllGlobals();
});

describe('the phone thread is the stream and one composer (IMM-3104)', () => {
	it('draws no agent tab row and no status row, with or without child sessions', () => {
		narrow.current = true;
		for (const dispatched_children of [[], kids]) {
			const ctrl = session({ dispatched_children });
			thread(ctrl);
			expect(screen.queryByTestId('agent-tabs')).toBeNull();
			expect(screen.queryByTestId('status-row')).toBeNull();
			expect(screen.queryByTestId('status-icons')).toBeNull();
			expect(screen.getAllByTestId('composer')).toHaveLength(1);
			ctrl.destroy();
			cleanup();
		}
	});

	it('keeps the status row on a desktop', () => {
		const ctrl = session({ dispatched_children: kids });
		thread(ctrl);
		expect(screen.getByTestId('status-row')).toBeTruthy();
		expect(screen.queryByTestId('composer-tools')).toBeNull();
		ctrl.destroy();
	});
});

describe('the agent switcher (IMM-3104)', () => {
	it('names the showing agent, badges the running ones, and discloses a list of Main and each child with its status', async () => {
		narrow.current = true;
		const ctrl = session({ dispatched_children: kids });
		thread(ctrl);
		render(AgentSwitcher);
		const button = screen.getByRole('button', { name: 'Agent: Main, 1 running' });
		expect(button.getAttribute('aria-controls')).toBe('agent-switcher-list');
		expect(screen.getByTestId('agent-switcher-badge').textContent).toBe('1');
		await fireEvent.click(button);
		const menu = screen.getByRole('list', { name: 'Agents' });
		expect(screen.getByRole('button', { name: /^Agent: / }).getAttribute('aria-expanded')).toBe('true');
		expect(within(menu).getByRole('button', { name: 'Main' }).getAttribute('aria-current')).toBe('true');
		expect(within(menu).getByRole('button', { name: /^coder\s*, running$/  })).toBeTruthy();
		expect(within(menu).getByRole('button', { name: /^reviewer\s*, idle$/  })).toBeTruthy();
		await fireEvent.click(within(menu).getByRole('button', { name: /^coder\s*, running$/  }));
		expect(screen.getByTestId('agent-panel')).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Agent: coder, 1 running' })).toBeTruthy();
		expect(screen.queryByRole('list', { name: 'Agents' })).toBeNull();
		ctrl.destroy();
	});

	it('has no badge when nothing runs, and draws nothing without a session', () => {
		render(AgentSwitcher);
		expect(screen.queryByTestId('agent-switcher')).toBeNull();
		cleanup();
		narrow.current = true;
		const ctrl = session({ dispatched_children: [kids[1]] });
		thread(ctrl);
		render(AgentSwitcher);
		expect(screen.queryByTestId('agent-switcher-badge')).toBeNull();
		ctrl.destroy();
	});
});

describe('the agent switcher folds finished sub-agents (IMM-3115)', () => {
	const endedAt = (m: number) => new Date(Date.UTC(2026, 11, 8, 10, m)).toISOString();
	const many = [
		{ id: 'd1', name: 'done-1', status: 'stopped', ended_at: endedAt(1) },
		{ id: 'r1', name: 'live', status: 'running' },
		...[2, 3, 4, 5, 6, 7].map((m) => ({ id: `d${m}`, name: `done-${m}`, status: m === 4 ? 'failed' : 'stopped', ended_at: endedAt(m) }))
	];
	const names = (menu: HTMLElement) =>
		within(menu)
			.getAllByRole('button')
			.map((b) => (b.dataset.testid === 'agent-switcher-more' ? `[${b.textContent?.replace(/[▸▾]/g, '').trim()}]` : (b.firstChild?.nextSibling?.textContent ?? b.textContent ?? '').trim()));

	it('lists live agents first, then the five most recently ended, and the rest behind "N finished"', async () => {
		narrow.current = true;
		const ctrl = session({ dispatched_children: many });
		thread(ctrl);
		render(AgentSwitcher);
		await fireEvent.click(screen.getByTestId('agent-switcher-button'));
		const menu = screen.getByTestId('agent-switcher-menu');
		expect(names(menu)).toEqual(['Main', 'live', 'done-7', 'done-6', 'done-5', 'done-4', 'done-3', '[2 finished]']);
		const more = screen.getByTestId('agent-switcher-more');
		expect(more.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(more);
		expect(more.getAttribute('aria-expanded')).toBe('true');
		expect(names(menu)).toEqual(['Main', 'live', 'done-7', 'done-6', 'done-5', 'done-4', 'done-3', '[2 finished]', 'done-2', 'done-1']);
		// Picking a folded one shows it, and it stays reachable when the menu opens again.
		await fireEvent.click(within(menu).getByRole('button', { name: /^done-1\s*, stopped$/ }));
		expect(screen.getByRole('button', { name: 'Agent: done-1, 1 running' })).toBeTruthy();
		await fireEvent.click(screen.getByTestId('agent-switcher-button'));
		const again = screen.getByTestId('agent-switcher-menu');
		expect(within(again).getByRole('button', { name: /^done-1\s*, stopped$/ }).getAttribute('aria-current')).toBe('true');
		ctrl.destroy();
	});

	it('has no expander with five or fewer finished', async () => {
		narrow.current = true;
		const ctrl = session({ dispatched_children: many.slice(0, 6) });
		thread(ctrl);
		render(AgentSwitcher);
		await fireEvent.click(screen.getByTestId('agent-switcher-button'));
		expect(screen.queryByTestId('agent-switcher-more')).toBeNull();
		ctrl.destroy();
	});
});

describe('the toolbar folds into the composer (IMM-3104)', () => {
	it('shows Stop in the ringed action slot while a turn runs and the field is empty', () => {
		const ctrl = session();
		ctrl.session!.messages = [running];
		render(FollowUpBox, { ctrl, s: ctrl.session!, compact: true });
		const slot = screen.getByTestId('composer-action');
		expect(within(slot).getByRole('button', { name: 'Stop turn' })).toBeTruthy();
		expect(slot.classList.contains('ringed')).toBe(true);
		expect(slot.style.getPropertyValue('--ring')).toBe('180deg');
		ctrl.destroy();
	});

	it('shows Send, still ringed, once text is typed during a turn, and it queues', async () => {
		const ctrl = session();
		ctrl.session!.messages = [running];
		const send = vi.spyOn(ctrl, 'sendFollowUp').mockResolvedValue(undefined as never);
		ctrl.followUp = 'and then this';
		render(FollowUpBox, { ctrl, s: ctrl.session!, compact: true });
		const slot = screen.getByTestId('composer-action');
		expect(slot.classList.contains('ringed')).toBe(true);
		expect(within(slot).queryByRole('button', { name: 'Stop turn' })).toBeNull();
		await fireEvent.click(within(slot).getByRole('button', { name: 'Send' }));
		expect(send).toHaveBeenCalledOnce();
		ctrl.destroy();
	});

	it('shows Send, still ringed, when the agent is idle', () => {
		const ctrl = session({ status: 'idle' });
		render(FollowUpBox, { ctrl, s: ctrl.session!, compact: true });
		expect(within(screen.getByTestId('composer-action')).getByRole('button', { name: 'Send' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Stop turn' })).toBeNull();
		ctrl.destroy();
	});

	it('keeps the image, goal, permissions, filters and context reachable from the gear, each with its name', async () => {
		const ctrl = session({ status: 'idle', permission_mode: 'manual' });
		const filters = vi.fn();
		const context = vi.fn();
		render(FollowUpBox, { ctrl, s: ctrl.session!, compact: true, onfilters: filters, oncontext: context });
		expect(screen.queryByTestId('status-row')).toBeNull();
		const gear = screen.getByRole('button', { name: 'Options' });
		await fireEvent.click(gear);
		expect(gear.getAttribute('aria-expanded')).toBe('true');
		const tools = screen.getByTestId('composer-tools');
		expect(within(tools).getByTestId('image-link')).toBeTruthy();
		expect(within(tools).getByRole('button', { name: /Permission mode/ })).toBeTruthy();
		await fireEvent.click(within(tools).getByRole('button', { name: 'Filters' }));
		expect(filters).toHaveBeenCalledOnce();
		const ctx = within(tools).getByTestId('context-button');
		expect(ctx.textContent).toContain('50%');
		await fireEvent.click(ctx);
		expect(context).toHaveBeenCalledOnce();
		ctrl.destroy();
	});

	it('still offers the controls when there is no composer to fold into', async () => {
		const ctrl = session({ status: 'failed' });
		render(FollowUpBox, { ctrl, s: ctrl.session!, compact: true, onfilters: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'Session controls' }));
		expect(within(screen.getByTestId('composer-tools')).getByRole('button', { name: 'Filters' })).toBeTruthy();
		ctrl.destroy();
	});
});

describe('one participants control (IMM-3104)', () => {
	it('shows both counts and lists people and agents in separate groups', async () => {
		narrow.current = true;
		const ctrl = session({ dispatched_children: kids });
		thread(ctrl);
		const people = new ParticipantsController('p', 'c-1', {} as never);
		people.participants = [
			{ user_id: 'u1', state: 'joined', role: 'owner' },
			{ user_id: 'u2', state: 'invited', role: 'member' }
		] as never;
		people.loaded = true;
		render(PeopleMenu, { people, meID: 'u1', href: '/?session=c-1&tab=participants' });
		const button = screen.getByRole('button', { name: 'Participants: 1 person, 1 agent running' });
		expect(button.textContent).toContain('1 · 1');
		await fireEvent.click(button);
		const panel = screen.getByTestId('people-menu-panel');
		expect(within(within(panel).getByRole('region', { name: 'People' })).getByText('You')).toBeTruthy();
		const agents = within(panel).getByRole('region', { name: 'Agents' });
		expect(within(agents).getByText('coder')).toBeTruthy();
		expect(within(panel).getByRole('link', { name: 'Manage people' }).getAttribute('href')).toBe('/?session=c-1&tab=participants');
		expect(within(agents).getByRole('button', { name: 'Show agent tree' })).toBeTruthy();
		ctrl.destroy();
		people.destroy();
	});
});

describe('the menus close on their own (IMM-3104)', () => {
	it('closes the agent list on a press outside, and the people panel on focus leaving', async () => {
		narrow.current = true;
		const ctrl = session({ dispatched_children: kids });
		thread(ctrl);
		render(AgentSwitcher);
		await fireEvent.click(screen.getByTestId('agent-switcher-button'));
		expect(screen.getByTestId('agent-switcher-menu')).toBeTruthy();
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByTestId('agent-switcher-menu')).toBeNull();
		cleanup();
		const people = new ParticipantsController('p', 'c-1', {} as never);
		render(PeopleMenu, { people, href: '/x', current: true });
		const button = screen.getByTestId('people-menu-button');
		expect(button.getAttribute('aria-current')).toBe('page');
		await fireEvent.click(button);
		expect(screen.getByTestId('people-menu-panel')).toBeTruthy();
		await fireEvent.focusOut(screen.getByTestId('people-menu'), { relatedTarget: document.body });
		expect(screen.queryByTestId('people-menu-panel')).toBeNull();
		ctrl.destroy();
		people.destroy();
	});
});

describe('the registry', () => {
	it('is empty once the thread goes', () => {
		const ctrl = session();
		const { unmount } = thread(ctrl);
		expect(sessionChrome.current).not.toBeNull();
		unmount();
		expect(sessionChrome.current).toBeNull();
		ctrl.destroy();
	});
});
