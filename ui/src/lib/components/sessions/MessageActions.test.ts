import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import MessageActions from './MessageActions.svelte';
import { ApiError, listProjectProviders, processNextRequest, redirectRequest, sendNowRequest, type RequestItem } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, processNextRequest: vi.fn(), sendNowRequest: vi.fn(), redirectRequest: vi.fn(), listProjectProviders: vi.fn() };
});

const moveMock = vi.mocked(processNextRequest);
const sendMock = vi.mocked(sendNowRequest);
const redirectMock = vi.mocked(redirectRequest);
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

const problem = (status: number, detail: string) => new ApiError(status, 'POST x', { detail } as never);

function mount(item: RequestItem, changed = vi.fn(async () => {})) {
	render(MessageActions, { item, changed });
	return changed;
}

beforeEach(() => {
	for (const m of [moveMock, sendMock, redirectMock, choicesMock]) m.mockReset();
	choicesMock.mockResolvedValue(choices as never);
});
afterEach(cleanup);

describe('MessageActions visibility (IMM-2404)', () => {
	it('renders nothing when no flag is set', () => {
		mount(req());
		expect(screen.queryByRole('button')).toBeNull();
		expect(screen.queryByRole('group')).toBeNull();
	});

	it('shows exactly the buttons whose flag is set, with per-message names', () => {
		mount(req({ can_process_next: true }));
		expect(screen.getByRole('button', { name: 'Process next, request 3: Fix the flaky test' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Send now/ })).toBeNull();
		expect(screen.queryByRole('button', { name: /Redirect/ })).toBeNull();
		cleanup();
		mount(req({ can_send_now: true }));
		expect(screen.getByRole('button', { name: 'Send now, request 3: Fix the flaky test' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Process next/ })).toBeNull();
		cleanup();
		mount(req({ can_redirect: true }));
		expect(screen.getByRole('button', { name: 'Redirect, request 3: Fix the flaky test' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Process next|Send now/ })).toBeNull();
	});

	it('shows nothing for a running request even with flags set', () => {
		mount(req({ state: 'running', can_process_next: true, can_send_now: true, can_redirect: true }));
		expect(screen.queryByRole('button')).toBeNull();
	});
});

describe('Process next', () => {
	it('calls the endpoint for this message, is busy while in flight, then refreshes', async () => {
		let release!: (v: unknown) => void;
		moveMock.mockReturnValue(new Promise((r) => (release = r)) as never);
		const changed = mount(req({ can_process_next: true }));
		await fireEvent.click(screen.getByRole('button', { name: /Process next/ }));
		expect(moveMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3);
		const busy = screen.getByRole('button', { name: /Moving, request 3/ }) as HTMLButtonElement;
		expect(busy.disabled).toBe(true);
		expect(changed).not.toHaveBeenCalled();
		release({});
		await waitFor(() => expect(changed).toHaveBeenCalledTimes(1));
	});

	it('shows the server text for 409 and refreshes; a generic text for other failures without refreshing', async () => {
		moveMock.mockRejectedValueOnce(problem(409, 'Already with the harness.'));
		const changed = mount(req({ can_process_next: true }));
		await fireEvent.click(screen.getByRole('button', { name: /Process next/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('Already with the harness.');
		expect(changed).toHaveBeenCalledTimes(1);
		moveMock.mockRejectedValueOnce(new ApiError(500, 'POST x', undefined as never));
		await fireEvent.click(screen.getByRole('button', { name: /Process next/ }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('Could not move the request. Try again.'));
		expect(changed).toHaveBeenCalledTimes(1);
	});
});

describe('Send now', () => {
	it('calls at once when it will not interrupt', async () => {
		sendMock.mockResolvedValue({} as never);
		const changed = mount(req({ can_send_now: true, will_interrupt: false }));
		const b = screen.getByRole('button', { name: /^Send now/ });
		expect(b.getAttribute('aria-expanded')).toBeNull();
		await fireEvent.click(b);
		expect(sendMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3);
		await waitFor(() => expect(changed).toHaveBeenCalledTimes(1));
		expect(screen.queryByRole('group', { name: /Confirm/ })).toBeNull();
	});

	it('sends on the first press when it will interrupt, with no confirmation (IMM-2825)', async () => {
		sendMock.mockResolvedValue({} as never);
		const changed = mount(req({ can_send_now: true, will_interrupt: true }));
		const b = screen.getByRole('button', { name: /^Send now/ });
		expect(b.getAttribute('aria-expanded')).toBeNull();
		await fireEvent.click(b);
		expect(sendMock).toHaveBeenCalledTimes(1);
		expect(sendMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3);
		await waitFor(() => expect(changed).toHaveBeenCalledTimes(1));
		expect(screen.queryByRole('group', { name: /Confirm/ })).toBeNull();
		expect(screen.queryByRole('button', { name: /Stop the turn/ })).toBeNull();
	});

	it('a second press while it is sending sends nothing more', async () => {
		let release!: () => void;
		sendMock.mockReturnValue(new Promise((r) => (release = () => r({} as never))));
		mount(req({ can_send_now: true, will_interrupt: true }));
		const b = screen.getByRole('button', { name: /^Send now/ });
		// Two clicks in one tick: the disabled state has not painted, so only the guard can stop the second.
		b.click();
		b.click();
		expect(sendMock).toHaveBeenCalledTimes(1);
		await waitFor(() => expect((b as HTMLButtonElement).disabled).toBe(true));
		await fireEvent.click(b);
		expect(sendMock).toHaveBeenCalledTimes(1);
		release();
	});

	it('409 shows the server text and refreshes; a generic failure shows the generic text and does not refresh', async () => {
		sendMock.mockRejectedValueOnce(problem(409, 'An interrupt is in progress.'));
		const changed = mount(req({ can_send_now: true, will_interrupt: true }));
		await fireEvent.click(screen.getByRole('button', { name: /^Send now/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('An interrupt is in progress.');
		expect(changed).toHaveBeenCalledTimes(1);
		sendMock.mockRejectedValueOnce(new ApiError(500, 'POST x', undefined as never));
		await fireEvent.click(screen.getByRole('button', { name: /^Send now/ }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('Could not send the request now. Try again.'));
		expect(changed).toHaveBeenCalledTimes(1);
		expect(sendMock).toHaveBeenCalledTimes(2);
	});
});

describe('Redirect', () => {
	it('opens the form with the session own choices as defaults', async () => {
		mount(req({ can_redirect: true }));
		const b = screen.getByRole('button', { name: /^Redirect/ });
		expect(b.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(b);
		expect(b.getAttribute('aria-expanded')).toBe('true');
		expect(choicesMock).toHaveBeenCalledWith(undefined, 'p-web');
		const form = await screen.findByRole('form', { name: 'Redirect request 3' });
		expect(b.getAttribute('aria-controls')).toBe(form.id);
		await waitFor(() => expect((screen.getByLabelText('Provider') as HTMLSelectElement).value).toBe('pr-claude'));
		expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('claude-opus-5-5');
		expect(form.textContent).toContain('The whole session switches');
	});

	it('submits the picked provider and model, then closes and refreshes', async () => {
		redirectMock.mockResolvedValue({} as never);
		const changed = mount(req({ can_redirect: true }));
		await fireEvent.click(screen.getByRole('button', { name: /^Redirect/ }));
		await waitFor(() => expect((screen.getByLabelText('Provider') as HTMLSelectElement).value).toBe('pr-claude'));
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: 'pr-qwen' } });
		expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('qwen3.8');
		await fireEvent.change(screen.getByLabelText('Model'), { target: { value: 'qwen3.8-small' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Redirect request' }));
		expect(redirectMock).toHaveBeenCalledWith(undefined, 'p-web', 'c-1', 3, { provider_id: 'pr-qwen', model: 'qwen3.8-small' });
		await waitFor(() => expect(changed).toHaveBeenCalledTimes(1));
		expect(screen.queryByRole('form')).toBeNull();
	});

	it('shows a 422 in the form without refreshing and keeps it open; a 409 also refreshes', async () => {
		redirectMock.mockRejectedValueOnce(problem(422, 'The project may not use that model.'));
		const changed = mount(req({ can_redirect: true }));
		await fireEvent.click(screen.getByRole('button', { name: /^Redirect/ }));
		await waitFor(() => expect((screen.getByLabelText('Provider') as HTMLSelectElement).value).toBe('pr-claude'));
		await fireEvent.click(screen.getByRole('button', { name: 'Redirect request' }));
		expect((await screen.findByRole('alert')).textContent).toBe('The project may not use that model.');
		expect(changed).not.toHaveBeenCalled();
		expect(screen.getByRole('form')).toBeTruthy();
		redirectMock.mockRejectedValueOnce(problem(409, 'A turn is running.'));
		await fireEvent.click(screen.getByRole('button', { name: 'Redirect request' }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('A turn is running.'));
		expect(changed).toHaveBeenCalledTimes(1);
	});

	it('shows why the choices could not load, and cancel closes without a call', async () => {
		choicesMock.mockRejectedValue(problem(403, 'You may not create sessions here.'));
		mount(req({ can_redirect: true }));
		await fireEvent.click(screen.getByRole('button', { name: /^Redirect/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('You may not create sessions here.');
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('form')).toBeNull();
		expect(redirectMock).not.toHaveBeenCalled();
	});
});
