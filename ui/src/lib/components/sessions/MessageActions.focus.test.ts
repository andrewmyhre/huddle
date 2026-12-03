import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import MessageActions from './MessageActions.svelte';
import { listProjectProviders, processNextRequest, redirectRequest, sendNowRequest, type RequestItem } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, processNextRequest: vi.fn(), sendNowRequest: vi.fn(), redirectRequest: vi.fn(), listProjectProviders: vi.fn() };
});

const moveMock = vi.mocked(processNextRequest);
const sendMock = vi.mocked(sendNowRequest);
const redirectMock = vi.mocked(redirectRequest);
const choicesMock = vi.mocked(listProjectProviders);

function req(over: Partial<RequestItem> = {}): RequestItem {
	return {
		project_id: 'p-web',
		project_slug: 'web',
		project_name: 'Web',
		organization_slug: 'acme',
		session_id: 'c-1',
		n: 3,
		sender: 'u-me',
		prompt: 'Fix it',
		provider_id: 'pr-claude',
		provider_name: 'Claude',
		model: 'claude-opus-5-5',
		state: 'queued',
		waiting: false,
		can_process_next: true,
		can_redirect: true,
		can_cancel: false,
		can_send_now: true,
		will_interrupt: true,
		position: 1,
		created_at: '2026-11-18T09:00:00Z',
		...over
	};
}

beforeEach(() => {
	for (const m of [moveMock, sendMock, redirectMock, choicesMock]) m.mockReset();
	choicesMock.mockResolvedValue({ default: null, providers: [{ id: 'pr-claude', name: 'Claude', models: ['claude-opus-5-5', 'm2'] }] } as never);
	document.body.focus();
});
afterEach(cleanup);

function mount(over: Partial<RequestItem> = {}) {
	const announce = vi.fn();
	const focusFallback = vi.fn();
	const changed = vi.fn(async () => {});
	render(MessageActions, { item: req(over), changed, announce, focusFallback });
	return { announce, focusFallback, changed };
}

describe('focus after a queue action (PR #211 review)', () => {
	it('Process next: focus returns to the button when it still exists, and the result is announced', async () => {
		moveMock.mockResolvedValue({} as never);
		const { announce, focusFallback } = mount();
		const btn = screen.getByRole('button', { name: /Process next/ });
		btn.focus();
		await fireEvent.click(btn);
		await waitFor(() => expect(document.activeElement).toBe(btn));
		expect(focusFallback).not.toHaveBeenCalled();
		expect(announce).toHaveBeenCalledWith('Request 3 will be processed next');
	});

	it('focus is restored without scrolling the page', async () => {
		moveMock.mockResolvedValue({} as never);
		mount();
		const btn = screen.getByRole('button', { name: /Process next/ });
		const spy = vi.spyOn(btn, 'focus');
		await fireEvent.click(btn);
		await waitFor(() => expect(spy).toHaveBeenCalledWith({ preventScroll: true }));
	});

	it('Process next: falls back when the button is gone after the refresh', async () => {
		moveMock.mockResolvedValue({} as never);
		const { focusFallback } = mount();
		const btn = screen.getByRole('button', { name: /Process next/ });
		await fireEvent.click(btn);
		btn.remove();
		await waitFor(() => expect(focusFallback).toHaveBeenCalledTimes(1));
	});

	it('Process next failure moves focus nowhere and announces nothing (the alert says it)', async () => {
		moveMock.mockRejectedValue(new Error('x'));
		const { announce, focusFallback } = mount();
		const btn = screen.getByRole('button', { name: /Process next/ });
		btn.focus();
		await fireEvent.click(btn);
		await screen.findByRole('alert');
		expect(announce).not.toHaveBeenCalled();
		expect(focusFallback).not.toHaveBeenCalled();
	});

	it('Send now over a running turn sends on one press: success returns focus to the Send now button', async () => {
		sendMock.mockResolvedValue({} as never);
		const { announce } = mount();
		const open = screen.getByRole('button', { name: /^Send now/ });
		open.focus();
		await fireEvent.click(open);
		await waitFor(() => expect(sendMock).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(document.activeElement).toBe(open));
		expect(announce).toHaveBeenCalledWith('Request 3 sent now');
	});

	it('cancelling the Redirect form returns focus to the Redirect button', async () => {
		const { announce } = mount();
		const open = screen.getByRole('button', { name: /^Redirect/ });
		await fireEvent.click(open);
		await screen.findByLabelText('Provider');
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(document.activeElement).toBe(open));
		expect(announce).not.toHaveBeenCalled();
	});

	it('a successful redirect returns focus to the Redirect button and announces the new model', async () => {
		redirectMock.mockResolvedValue({} as never);
		const { announce } = mount();
		const open = screen.getByRole('button', { name: /^Redirect/ });
		await fireEvent.click(open);
		await screen.findByLabelText('Provider');
		await fireEvent.click(screen.getByRole('button', { name: 'Redirect request' }));
		await waitFor(() => expect(document.activeElement).toBe(open));
		expect(announce).toHaveBeenCalledWith(expect.stringMatching(/^Request 3 redirected to /));
	});
});
