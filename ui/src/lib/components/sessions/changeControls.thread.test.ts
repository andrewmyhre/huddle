import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { getSession, getMySettings, listSessionEvents, listSessionEventsBefore, listSessionPage, listRequests, listProjectProviders, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';
import FollowUpBox from './FollowUpBox.svelte';
import ContextDialog from './ContextDialog.svelte';
import { newConv } from './sessionState';

// IMM-2790: the model and image links sit under the input, and a stopped session (no composer, so no cog) still has
// them beside Resume. happy-dom does no layout, so phone width is unverified.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionEventsBefore: vi.fn(),
		listRequests: vi.fn(),
		getMySettings: vi.fn(),
		listProjectImages: vi.fn().mockResolvedValue({ default_image_id: '', images: [] })
	};
});

const choices = { default: null, providers: [{ id: 'p1', name: 'Claude', accepts_temperature: false, models: ['m-1', 'm-2'] }] };
const conv = (status: string) => ({ id: 'c-1', title: 'T', status, provider_id: 'p1', provider_name: 'Claude', model: 'm-1', updated_at: '2026-01-01T00:00:00Z' }) as unknown as Session;

beforeEach(() => {
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockResolvedValue({ requests: [], truncated: false });
	vi.mocked(listSessionEventsBefore).mockResolvedValue({ events: [], next_after_seq: 0, has_older: false } as never);
	vi.mocked(getMySettings).mockResolvedValue({ display: { messages: true, thoughts: true, tool_uses: true, hooks: true } } as never);
	vi.mocked(listProjectProviders).mockResolvedValue(choices as never);
	vi.stubGlobal('IntersectionObserver', class { observe() {} unobserve() {} disconnect() {} });
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	vi.clearAllMocks();
});

async function thread(status: string) {
	vi.mocked(getSession).mockResolvedValue({ session: { ...conv(status), last_seq: 0 }, messages: [], view: { roots: [] } } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(conv(status));
	await waitFor(() => expect(ctrl.session?.session.status).toBe(status));
	render(SessionThread, { ctrl, s: ctrl.session! });
	return ctrl;
}

describe('model and image links in the session thread (IMM-2790)', () => {
	it('sit under the input, and the Agents dialog has no Change model button', async () => {
		const ctrl = await thread('idle');
		expect(screen.getByTestId('model-link').textContent).toBe('m-1');
		expect(screen.getByTestId('image-link').textContent).toBe('Stock');
		await fireEvent.click(screen.getByTestId('agents-running'));
		await screen.findByTestId('agents-head').catch(() => null);
		expect(screen.queryByTestId('agents-change-model')).toBeNull();
		ctrl.destroy();
	});
});

describe('a stopped session keeps Change model and image (IMM-2781)', () => {
	function stopped() {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv(conv('stopped'));
		return ctrl;
	}

	it('shows both links beside the Resume note, with no cog', async () => {
		const ctrl = stopped();
		render(FollowUpBox, { ctrl, s: ctrl.session! });
		expect(screen.getByTestId('resume-button')).toBeTruthy();
		expect(screen.queryByLabelText('Options')).toBeNull();
		const box = screen.getByTestId('stopped-change');
		expect(box.querySelector('[data-testid="change-model"]')).toBeTruthy();
		expect(box.querySelector('[data-testid="change-image"]')).toBeTruthy();
		expect(screen.getByTestId('model-link').textContent).toBe('m-1');
		await fireEvent.click(screen.getByTestId('model-link'));
		expect((await screen.findAllByRole('menuitemradio')).length).toBe(2);
	});

	it('shows none for a stopped single-reply session, which cannot resume or change', () => {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv({ ...conv('stopped'), single_reply: true } as Session);
		render(FollowUpBox, { ctrl, s: ctrl.session! });
		expect(screen.queryByTestId('stopped-change')).toBeNull();
	});

	it('has the Context hint point below, not at a cog', () => {
		const ctrl = stopped();
		render(ContextDialog, { open: true, ctrl, s: ctrl.session! });
		const hint = screen.getByTestId('context-change-hint').textContent!;
		expect(hint).toContain('before you resume');
		expect(hint).not.toContain('cog');
	});
});
