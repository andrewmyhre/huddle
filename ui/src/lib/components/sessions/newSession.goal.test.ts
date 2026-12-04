import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { createSession, listSessionPage, listProjectProviders, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import NewSession from './NewSession.svelte';
import { typeMarkdown } from './editorTestKit';

vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	createSession: vi.fn()
}));

const createMock = createSession as ReturnType<typeof vi.fn>;

beforeEach(() => {
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [], next_cursor: null } as never);
	vi.mocked(listProjectProviders).mockResolvedValue({
		providers: [{ id: 'p1', name: 'Local', accepts_temperature: true, models: ['m1'] }],
		subscriptions: [],
		default: { provider_id: 'p1', model: 'm1' },
		default_source: 'project',
		default_subscription: null
	} as never);
	createMock.mockReset().mockResolvedValue({ id: 'c1', title: 'c1', status: 'idle', provider_name: 'x', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session);
});
afterEach(cleanup);

async function open() {
	const ctrl = new SessionController('proj');
	await ctrl.load();
	render(NewSession, { ctrl, advanced: true });
	await fireEvent.click(screen.getByRole('button', { name: /Advanced options/ }));
	return ctrl;
}

async function start() {
	await typeMarkdown(screen.getByLabelText('First message'), 'hi');
	await fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
}

describe('the optional goal on the New session form (IMM-3059)', () => {
	it('sends no goal when none is filled', async () => {
		await open();
		await start();
		expect('goal' in createMock.mock.calls[0][2]).toBe(false);
	});

	it('sends the trimmed goal when the objective is filled, criteria left out when empty', async () => {
		await open();
		await fireEvent.input(screen.getByLabelText('Goal objective'), { target: { value: ' Ship it ' } });
		await start();
		expect(createMock.mock.calls[0][2].goal).toEqual({ objective: 'Ship it' });
	});

	it('sends the criteria with it', async () => {
		await open();
		await fireEvent.input(screen.getByLabelText('Goal objective'), { target: { value: 'Ship it' } });
		await fireEvent.input(screen.getByLabelText('Goal criteria'), { target: { value: 'tests pass' } });
		await start();
		expect(createMock.mock.calls[0][2].goal).toEqual({ objective: 'Ship it', criteria: 'tests pass' });
	});

	it('refuses criteria without an objective, and an over-long objective, sending nothing', async () => {
		await open();
		await fireEvent.input(screen.getByLabelText('Goal criteria'), { target: { value: 'tests pass' } });
		await start();
		expect(createMock).not.toHaveBeenCalled();
		expect(screen.getByText('Say what the session is to achieve.')).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Goal objective'), { target: { value: 'a'.repeat(301) } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
		expect(createMock).not.toHaveBeenCalled();
		expect(screen.getByText(/limit is 300/)).toBeTruthy();
	});
});
