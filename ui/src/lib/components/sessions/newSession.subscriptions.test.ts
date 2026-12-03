import { typeMarkdown } from './editorTestKit';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { createSession, listSessionPage, listProjectProviders, getSession, listSessionEvents, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { sessionProviderLabel } from './sessionState';
import NewSession from './NewSession.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		createSession: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn()
	};
});

// The caller's own Claude subscriptions in the New Session picker (IMM-2959).

const SUB = '5d0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b77';
const SUB2 = '6e0c7a1e-1c2b-4a52-8a43-aa1d2e7c9b66';
const createMock = createSession as ReturnType<typeof vi.fn>;

function choices(over: Record<string, unknown> = {}) {
	return {
		providers: [{ id: 'p1', name: 'Local', accepts_temperature: true, models: ['m1', 'm2'] }],
		subscriptions: [
			{ id: SUB, name: 'My Claude subscription: work', models: ['sonnet', 'opus', 'haiku'], default: true },
			{ id: SUB2, name: 'My Claude subscription', models: ['sonnet', 'opus', 'haiku'], default: false }
		],
		default: { provider_id: 'p1', model: 'm1' },
		default_source: 'project',
		default_subscription: null,
		...over
	};
}

beforeEach(() => {
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [], next_cursor: null } as never);
	vi.mocked(listProjectProviders).mockResolvedValue(choices() as never);
	vi.mocked(getSession).mockResolvedValue({ session: {}, messages: [], view: null } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	createMock.mockReset().mockResolvedValue({ id: 'c1', title: 'c1', status: 'idle', provider_name: 'x', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session);
});

afterEach(cleanup);

async function composer() {
	const ctrl = new SessionController('proj');
	await ctrl.load();
	render(NewSession, { ctrl });
	return ctrl;
}

const select = (name: string) => screen.getByLabelText(name) as HTMLSelectElement;
const optionTexts = (name: string) => Array.from(select(name).options).map((o) => o.textContent);

async function start() {
	await typeMarkdown(screen.getByLabelText('First message'), 'hi');
	await fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
}

describe('the subscription picker', () => {
	it('lists the subscriptions in the provider select after the providers, by name', async () => {
		await composer();
		expect(optionTexts('Provider')).toEqual(['Local', 'My Claude subscription: work', 'My Claude subscription']);
		// The project's default decides when no personal default does.
		expect(select('Provider').value).toBe('p1');
		expect(optionTexts('Model')).toEqual(['m1', 'm2']);
	});

	it('narrows the model select to the Claude models on choosing one, and back on a provider', async () => {
		await composer();
		await fireEvent.change(select('Provider'), { target: { value: `subscription:${SUB}` } });
		expect(optionTexts('Model')).toEqual(['sonnet', 'opus', 'haiku']);
		expect(select('Model').value).toBe('sonnet');
		await fireEvent.change(select('Provider'), { target: { value: 'p1' } });
		expect(optionTexts('Model')).toEqual(['m1', 'm2']);
	});

	it('sends subscription_id and no provider_id when one is chosen', async () => {
		await composer();
		await fireEvent.change(select('Provider'), { target: { value: `subscription:${SUB}` } });
		await fireEvent.change(select('Model'), { target: { value: 'opus' } });
		await start();
		expect(createMock).toHaveBeenCalledTimes(1);
		const input = createMock.mock.calls[0][2];
		expect(input.subscription_id).toBe(SUB);
		expect('provider_id' in input).toBe(false);
		expect(input.model).toBe('opus');
	});

	it('sends the provider and no subscription_id when a provider is chosen', async () => {
		await composer();
		await start();
		const input = createMock.mock.calls[0][2];
		expect(input.provider_id).toBe('p1');
		expect('subscription_id' in input).toBe(false);
	});

	it('starts on the personal default subscription ahead of the project default', async () => {
		vi.mocked(listProjectProviders).mockResolvedValue(
			choices({ default_source: 'subscription', default_subscription: { subscription_id: SUB, model: 'sonnet' } }) as never
		);
		const ctrl = await composer();
		expect(ctrl.subscriptionID).toBe(SUB);
		expect(ctrl.providerID).toBe('');
		expect(select('Provider').value).toBe(`subscription:${SUB}`);
		expect(select('Model').value).toBe('sonnet');
		await start();
		expect(createMock.mock.calls[0][2].subscription_id).toBe(SUB);
	});

	it('falls back to the provider default when the default subscription is not among the choices', async () => {
		vi.mocked(listProjectProviders).mockResolvedValue(
			choices({ subscriptions: [], default_source: 'subscription', default_subscription: { subscription_id: SUB, model: 'sonnet' } }) as never
		);
		const ctrl = await composer();
		expect(ctrl.subscriptionID).toBe('');
		expect(select('Provider').value).toBe('p1');
	});

	it('shows no subscription option when the server lists none, and tolerates an older answer without the field', async () => {
		vi.mocked(listProjectProviders).mockResolvedValue({ providers: [{ id: 'p1', name: 'Local', accepts_temperature: true, models: ['m1'] }], default: null } as never);
		await composer();
		expect(optionTexts('Provider')).toEqual(['Local']);
	});

	it('can start on a subscription when the project has no provider at all', async () => {
		vi.mocked(listProjectProviders).mockResolvedValue(choices({ providers: [], default: null }) as never);
		const ctrl = await composer();
		expect(screen.queryByText(/has no providers it may use/)).toBeNull();
		expect(ctrl.subscriptionID).toBe(SUB);
		await start();
		expect(createMock.mock.calls[0][2].subscription_id).toBe(SUB);
	});

	it('refuses a temperature on a subscription, as the server does', async () => {
		const ctrl = await composer();
		await fireEvent.change(select('Provider'), { target: { value: `subscription:${SUB}` } });
		expect(ctrl.temperatureRefusal).toContain('takes no temperature');
	});
});

describe('naming what a session runs on', () => {
	const subs = [{ id: SUB, name: 'My Claude subscription: work' }];
	it('uses the subscription name, never anything else, and the provider name otherwise', () => {
		expect(sessionProviderLabel(subs, { provider_name: 'Claude subscription', subscription_id: SUB })).toBe('My Claude subscription: work');
		// Another user's, or one not among the choices: the session's own provider name.
		expect(sessionProviderLabel(subs, { provider_name: 'Claude subscription', subscription_id: SUB2 })).toBe('Claude subscription');
		expect(sessionProviderLabel(undefined, { provider_name: 'Claude subscription', subscription_id: SUB })).toBe('Claude subscription');
		// A session on a provider is labelled by it even if a subscription of that id exists.
		expect(sessionProviderLabel(subs, { provider_name: 'Local' })).toBe('Local');
	});
});
