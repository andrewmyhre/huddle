import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import MessageActions from './MessageActions.svelte';
import { ApiError, cancelQueuedRequest, listProjectProviders, processNextRequest, redirectRequest, sendNowRequest, type RequestItem } from '$lib/api';
import { CANCEL_CONFIRM } from '$lib/requestActions';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, processNextRequest: vi.fn(), sendNowRequest: vi.fn(), cancelQueuedRequest: vi.fn(), redirectRequest: vi.fn(), listProjectProviders: vi.fn() };
});

const moveMock = vi.mocked(processNextRequest);
const sendMock = vi.mocked(sendNowRequest);
const redirectMock = vi.mocked(redirectRequest);
const cancelMock = vi.mocked(cancelQueuedRequest);
const choicesMock = vi.mocked(listProjectProviders);

const choices = {
	default: null,
	providers: [
		{ id: 'pr-claude', name: 'Claude', models: ['claude-opus-5-5', 'claude-sonnet-5-5'] },
		{ id: 'pr-qwen', name: 'Qwen', models: ['qwen3.8', 'qwen3.8-small'] }
	]
};

function req(over: Partial<RequestItem> = {}): RequestItem {
	return {
		project_id: 'p-web',
		project_slug: 'web',
		project_name: 'Web',
		organization_slug: 'acme',
		session_id: 'c-1',
		n: 3,
		sender: 'u-me',
		prompt: 'Fix the flaky test',
		provider_id: 'pr-claude',
		provider_name: 'Claude',
		model: 'claude-opus-5-5',
		state: 'queued',
		waiting: false,
		can_process_next: false,
		can_redirect: false,
		can_cancel: false,
		can_send_now: false,
		will_interrupt: false,
		position: 1,
		created_at: '2026-11-18T09:00:00Z',
		...over
	};
}

const all = { can_process_next: true, can_send_now: true, can_redirect: true };
const problem = (status: number, detail: string) => new ApiError(status, 'POST x', { detail } as never);
const ELLIPSIS = 'Queue actions, request 3: Fix the flaky test';

function mount(item: RequestItem, changed = vi.fn(async () => {})) {
	render(MessageActions, { item, changed, menu: true });
	return changed;
}

const open = async () => fireEvent.click(screen.getByRole('button', { name: ELLIPSIS }));
const items = () => screen.queryAllByRole('menuitem').map((b) => b.textContent?.trim());

beforeEach(() => {
	for (const m of [moveMock, sendMock, redirectMock, cancelMock, choicesMock]) m.mockReset();
	choicesMock.mockResolvedValue(choices as never);
});
afterEach(cleanup);

describe('MessageActions menu form (IMM-2784)', () => {
	it('renders nothing when no flag is set, and nothing for a running request', () => {
		mount(req());
		expect(screen.queryByRole('button')).toBeNull();
		cleanup();
		mount(req({ ...all, state: 'running' }));
		expect(screen.queryByRole('button')).toBeNull();
	});

	it('keeps the actions behind one ellipsis button until it is opened', async () => {
		mount(req(all));
		const btn = screen.getByRole('button', { name: ELLIPSIS });
		expect(btn.getAttribute('aria-haspopup')).toBe('menu');
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		expect(screen.queryByRole('menu')).toBeNull();
		await fireEvent.click(btn);
		expect(btn.getAttribute('aria-expanded')).toBe('true');
		expect(items()).toEqual(['Process next', 'Process now', 'Change model']);
	});

	it.each([
		['can_process_next', 'Process next'],
		['can_send_now', 'Process now'],
		['can_redirect', 'Change model']
	])('offers %s as %s and nothing else', async (flag, label) => {
		mount(req({ [flag]: true }));
		await open();
		expect(items()).toEqual([label]);
	});

	it('Process next calls the API for that request, closes the menu and reads again', async () => {
		moveMock.mockResolvedValue({} as never);
		const changed = mount(req(all));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process next/ }));
		await waitFor(() => expect(changed).toHaveBeenCalled());
		expect(moveMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('Process now with no turn to stop sends at once', async () => {
		sendMock.mockResolvedValue({} as never);
		const changed = mount(req(all));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process now/ }));
		await waitFor(() => expect(changed).toHaveBeenCalled());
		expect(sendMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3);
	});

	it('Process now over a running turn sends on the first press, with no confirmation (IMM-2825)', async () => {
		sendMock.mockResolvedValue({} as never);
		const changed = mount(req({ ...all, will_interrupt: true }));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process now/ }));
		await waitFor(() => expect(sendMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3));
		expect(sendMock).toHaveBeenCalledTimes(1);
		await waitFor(() => expect(changed).toHaveBeenCalled());
		expect(screen.queryByRole('button', { name: /Stop the turn/ })).toBeNull();
		expect(screen.queryByRole('group', { name: /Confirm send now/ })).toBeNull();
	});

	it('Process now returns focus to the ellipsis button, not body, once the menu has closed on it', async () => {
		sendMock.mockResolvedValue({} as never);
		mount(req({ ...all, will_interrupt: true }));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process now/ }));
		const ellipsis = screen.getByRole('button', { name: /Queue actions/ });
		await waitFor(() => expect(document.activeElement).toBe(ellipsis));
	});

	it('Change model opens the picker and redirects to the choice', async () => {
		redirectMock.mockResolvedValue({} as never);
		const changed = mount(req(all));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Change model/ }));
		await waitFor(() => expect(choicesMock).toHaveBeenCalledWith(undefined, 'p-web'));
		const provider = (await screen.findByLabelText('Provider')) as HTMLSelectElement;
		await fireEvent.change(provider, { target: { value: 'pr-qwen' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Redirect request' }));
		await waitFor(() => expect(changed).toHaveBeenCalled());
		expect(redirectMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3, { provider_id: 'pr-qwen', model: 'qwen3.8' });
	});

	it("shows the server's reason when an action is refused", async () => {
		moveMock.mockRejectedValue(problem(409, 'Another message is already next.'));
		mount(req(all));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process next/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('Another message is already next.');
	});

	it('is keyboard operable: ArrowDown opens on the first item, arrows wrap, Home and End jump', async () => {
		mount(req(all));
		const btn = screen.getByRole('button', { name: ELLIPSIS });
		btn.focus();
		await fireEvent.keyDown(btn, { key: 'ArrowDown' });
		const menu = await screen.findByRole('menu');
		const [a, b, c] = screen.getAllByRole('menuitem');
		await waitFor(() => expect(document.activeElement).toBe(a));
		await fireEvent.keyDown(menu, { key: 'ArrowDown' });
		expect(document.activeElement).toBe(b);
		await fireEvent.keyDown(menu, { key: 'End' });
		expect(document.activeElement).toBe(c);
		await fireEvent.keyDown(menu, { key: 'ArrowDown' });
		expect(document.activeElement).toBe(a);
		await fireEvent.keyDown(menu, { key: 'ArrowUp' });
		expect(document.activeElement).toBe(c);
		await fireEvent.keyDown(menu, { key: 'Home' });
		expect(document.activeElement).toBe(a);
	});

	it('ArrowUp on the button opens on the last item; Escape closes and returns focus to the button', async () => {
		mount(req(all));
		const btn = screen.getByRole('button', { name: ELLIPSIS });
		btn.focus();
		await fireEvent.keyDown(btn, { key: 'ArrowUp' });
		const menu = await screen.findByRole('menu');
		const last = screen.getAllByRole('menuitem').at(-1);
		await waitFor(() => expect(document.activeElement).toBe(last));
		await fireEvent.keyDown(menu, { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(btn);
	});

	it('a click outside closes the menu', async () => {
		mount(req(all));
		await open();
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('after an action focus returns to the ellipsis button, not the page', async () => {
		moveMock.mockResolvedValue({} as never);
		mount(req(all));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Process next/ }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: ELLIPSIS })));
	});
});

describe('MessageActions menu scrolling (IMM-2784)', () => {
	it('scrolls the opened menu into view, as the panel scroller clips it', async () => {
		const spy = vi.fn();
		const orig = HTMLElement.prototype.scrollIntoView;
		HTMLElement.prototype.scrollIntoView = spy;
		try {
			mount(req(all));
			await open();
			await waitFor(() => expect(spy).toHaveBeenCalledWith({ block: 'nearest' }));
			expect((spy.mock.contexts[0] as HTMLElement).getAttribute('role')).toBe('menu');
		} finally {
			HTMLElement.prototype.scrollIntoView = orig;
		}
	});
});

describe('MessageActions menu stays out of the line when opened (IMM-2784)', () => {
	it('keeps the cancel confirm as a sibling of the ellipsis, so the line can wrap it below', async () => {
		const { container } = render(MessageActions, { item: req({ ...all, can_cancel: true }), changed: vi.fn(), menu: true });
		const root = container.querySelector('.queue-actions')!;
		expect(root.classList.contains('inline-actions')).toBe(true);
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Cancel message/ }));
		expect(screen.getByText(CANCEL_CONFIRM).closest('.confirm')?.parentElement).toBe(root);
		expect(root.querySelector('.menu-wrap')?.parentElement).toBe(root);
	});
});

describe('MessageActions menu Cancel (IMM-2786)', () => {
	it('offers Cancel message only where can_cancel says so, and renders the menu for it alone', async () => {
		mount(req({ can_cancel: true }));
		await open();
		expect(items()).toEqual(['Cancel message']);
		cleanup();
		mount(req({ ...all, can_cancel: false }));
		await open();
		expect(items()).not.toContain('Cancel message');
		cleanup();
		mount(req({ ...all, can_cancel: true }));
		await open();
		expect(items()).toEqual(['Process next', 'Process now', 'Change model', 'Cancel message']);
	});

	it('is not offered on a request that is running', () => {
		mount(req({ can_cancel: true, state: 'running' }));
		expect(screen.queryByRole('button')).toBeNull();
	});

	it('asks first; nothing is called until the person confirms', async () => {
		cancelMock.mockResolvedValue({} as never);
		const changed = mount(req({ can_cancel: true }));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Cancel message, request 3: Fix the flaky test' }));
		expect(screen.getByText(CANCEL_CONFIRM)).toBeTruthy();
		expect(screen.queryByRole('menu')).toBeNull();
		expect(cancelMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: /Cancel this message/ }));
		await waitFor(() => expect(changed).toHaveBeenCalled());
		expect(cancelMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3);
		expect(screen.queryByText(CANCEL_CONFIRM)).toBeNull();
	});

	it('Keep it closes the confirm without a call and returns focus to the ellipsis button', async () => {
		mount(req({ can_cancel: true }));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Cancel message/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Keep it' }));
		expect(cancelMock).not.toHaveBeenCalled();
		expect(screen.queryByText(CANCEL_CONFIRM)).toBeNull();
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: ELLIPSIS })));
	});

	it("shows the server's reason when it refuses, and reads again when the queue moved on", async () => {
		cancelMock.mockRejectedValue(problem(409, 'the message is already with the agent'));
		const changed = mount(req({ can_cancel: true }));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Cancel message/ }));
		await fireEvent.click(screen.getByRole('button', { name: /Cancel this message/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('the message is already with the agent');
		expect(changed).toHaveBeenCalled();
		expect(screen.queryByText(CANCEL_CONFIRM)).toBeNull();
	});

	it('says a generic retry for any other failure and keeps the confirm open', async () => {
		cancelMock.mockRejectedValue(problem(500, 'boom'));
		mount(req({ can_cancel: true }));
		await open();
		await fireEvent.click(screen.getByRole('menuitem', { name: /Cancel message/ }));
		await fireEvent.click(screen.getByRole('button', { name: /Cancel this message/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('Could not cancel the request. Try again.');
		expect(screen.getByText(CANCEL_CONFIRM)).toBeTruthy();
	});
});
