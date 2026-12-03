import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { changeSessionModel, listProjectProviders, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import ChangeModel from './ChangeModel.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, changeSessionModel: vi.fn(), listProjectProviders: vi.fn() };
});

const changeMock = changeSessionModel as ReturnType<typeof vi.fn>;
const providersMock = listProjectProviders as ReturnType<typeof vi.fn>;

const choices = {
	default: null,
	providers: [{ id: 'p1', name: 'Claude', accepts_temperature: false, anthropic: true, models: ['m-1', 'm-2'] }],
	subscriptions: [{ id: 's1', name: 'Work plan', models: ['sonnet', 'opus'], default: true }]
};

function conv(status: string, extra: Partial<Session> = {}): Session {
	return { id: 'c1', title: 'c1', status, created_by: 'me', provider_id: 'p1', provider_name: 'Claude', model: 'm-1', permission_mode: 'ask', updated_at: '2026-01-01T00:00:00Z', ...extra } as unknown as Session;
}

function show(c: Session, meID: string | undefined) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv(c);
	render(ChangeModel, { ctrl, s: ctrl.session!, meID });
	return ctrl;
}
const openMenu = async () => {
	await fireEvent.click(screen.getByTestId('model-link'));
	return screen.findAllByRole('menuitemradio');
};
const labels = (items: HTMLElement[]) => items.map((o) => o.textContent!.trim());

beforeEach(() => {
	changeMock.mockReset();
	providersMock.mockReset().mockResolvedValue(choices);
});
afterEach(() => cleanup());

// IMM-2968: switch a running conversation onto the owner's own Claude subscription, from the model control.
describe('Change model lists the owner subscriptions (IMM-2968)', () => {
	it('lists them after the providers for the owner of an idle session', async () => {
		show(conv('idle'), 'me');
		expect(labels(await openMenu())).toEqual(['Claude · m-1', 'Claude · m-2', 'Work plan · sonnet', 'Work plan · opus']);
	});

	it('shows none to a participant, a person not signed in, a running session or one already on a subscription', async () => {
		for (const [c, me] of [
			[conv('idle'), 'someone-else'],
			[conv('idle'), undefined],
			[conv('running'), 'me']
		] as const) {
			cleanup();
			show(c, me);
			expect(labels(await openMenu())).toEqual(['Claude · m-1', 'Claude · m-2']);
		}
		cleanup();
		show(conv('idle', { subscription_id: 's1', provider_id: null as never, provider_name: 'Claude subscription', model: 'sonnet' }), 'me');
		expect(screen.queryByTestId('model-link')).toBeNull();
	});

	it('is offered while stopped or interrupted too, since only a running or queued session carries a turn', async () => {
		for (const status of ['stopped', 'interrupted']) {
			cleanup();
			show(conv(status), 'me');
			expect(labels(await openMenu())).toEqual(['Claude · m-1', 'Claude · m-2', 'Work plan · sonnet', 'Work plan · opus']);
		}
		for (const status of ['running', 'queued']) {
			cleanup();
			show(conv(status), 'me');
			expect(labels(await openMenu())).toEqual(['Claude · m-1', 'Claude · m-2']);
		}
	});

	it('is not offered for a session on another kind of provider, or one the choices do not list', async () => {
		providersMock.mockResolvedValue({ ...choices, providers: [{ ...choices.providers[0], anthropic: false }] });
		show(conv('idle'), 'me');
		expect(labels(await openMenu())).toEqual(['Claude · m-1', 'Claude · m-2']);
		cleanup();
		providersMock.mockResolvedValue({ ...choices, providers: [{ ...choices.providers[0], id: 'other' }] });
		show(conv('idle'), 'me');
		expect(labels(await openMenu()).some((l) => l.startsWith('Work plan'))).toBe(false);
	});

	it('asks first, and Keep sends nothing', async () => {
		show(conv('idle'), 'me');
		await fireEvent.click((await openMenu())[3]);
		const ask = screen.getByTestId('model-subscription-ask');
		expect(ask.textContent).toContain('cannot be undone');
		expect(screen.getByTestId('model-yes').textContent).toBe('Switch to subscription');
		expect(changeMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByTestId('model-keep'));
		expect(changeMock).not.toHaveBeenCalled();
		expect(screen.queryByTestId('model-subscription-ask')).toBeNull();
	});

	it('confirming sends the subscription and model with no provider, and the answer replaces the open session', async () => {
		changeMock.mockResolvedValue({
			session: conv('idle', { subscription_id: 's1', provider_id: null as never, provider_name: 'Claude subscription', model: 'opus' }),
			messages: [],
			view: null
		});
		const ctrl = show(conv('idle'), 'me');
		await fireEvent.click((await openMenu())[3]);
		await fireEvent.click(screen.getByTestId('model-yes'));
		await waitFor(() => expect(changeMock).toHaveBeenCalledTimes(1));
		expect(changeMock.mock.calls[0].slice(1)).toEqual(['proj', 'c1', { subscription_id: 's1', model: 'opus' }]);
		await waitFor(() => expect(ctrl.session!.session.subscription_id).toBe('s1'));
		expect(screen.queryByTestId('model-cross-provider')).toBeNull();
	});

	it('shows the server refusal', async () => {
		const { ApiError } = await import('$lib/api');
		changeMock.mockRejectedValue(new ApiError(409, 'PUT /model', { type: 'about:blank', title: 'Conflict', status: 409, detail: 'none of them is Anthropic' }));
		show(conv('idle'), 'me');
		await fireEvent.click((await openMenu())[2]);
		await fireEvent.click(screen.getByTestId('model-yes'));
		expect((await screen.findByTestId('model-error')).textContent).toContain('none of them is Anthropic');
	});
});
