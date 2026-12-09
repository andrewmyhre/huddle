import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import PersonalTokens from './PersonalTokens.svelte';
import {
	listPersonalTokens,
	createPersonalToken,
	revokePersonalToken,
	rotatePersonalToken,
	ApiError,
	type PersonalToken
} from '$lib/api';
import { dayFromNow } from './tokenExpiry';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listPersonalTokens: vi.fn(),
		createPersonalToken: vi.fn(),
		revokePersonalToken: vi.fn(),
		rotatePersonalToken: vi.fn()
	};
});

const SECRET = 'hgo_' + 'C'.repeat(43);
const live: PersonalToken = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'assistant',
	scopes: ['read_sessions'],
	status: 'active',
	created_at: '2026-11-01T00:00:00Z',
	last_used_at: null,
	expires_at: '2026-12-01T00:00:00Z',
	revoked_at: null,
	rotated_at: null
};
const revoked: PersonalToken = { ...live, id: '22222222-2222-4222-8222-222222222222', name: 'gone', status: 'revoked', revoked_at: '2026-11-03T00:00:00Z' };
const rotated: PersonalToken = { ...live, id: '33333333-3333-4333-8333-333333333333', name: 'was', rotated_at: '2026-11-05T00:00:00Z' };

const list = vi.mocked(listPersonalTokens);
const create = vi.mocked(createPersonalToken);
const revoke = vi.mocked(revokePersonalToken);
const rotate = vi.mocked(rotatePersonalToken);

beforeEach(() => {
	vi.clearAllMocks();
	list.mockResolvedValue([live, revoked, rotated]);
});

function row(name: string): HTMLElement {
	const li = screen.getByText(name).closest('li');
	if (!li) throw new Error(`no row for ${name}`);
	return li;
}

async function fillAndSubmit(name: string) {
	await fireEvent.input(screen.getByLabelText('Token name'), { target: { value: name } });
	await fireEvent.click(screen.getByRole('button', { name: 'Create token' }));
}

describe('personal tokens on /account (IMM-2871)', () => {
	it('lists the tokens with their scopes and offers Rotate and Revoke only where they apply', async () => {
		render(PersonalTokens);
		await screen.findByText('assistant');
		expect(within(row('assistant')).getByText(/Scopes: Read sessions/)).toBeTruthy();
		expect(within(row('assistant')).getByRole('button', { name: 'Rotate' })).toBeTruthy();
		expect(within(row('assistant')).getByRole('button', { name: 'Revoke' })).toBeTruthy();
		expect(within(row('gone')).queryByRole('button')).toBeNull();
		expect(within(row('was')).queryByRole('button', { name: 'Rotate' })).toBeNull();
		expect(within(row('was')).getByRole('button', { name: 'Revoke' })).toBeTruthy();
	});

	it('creates with the chosen scopes and a 30 day expiry by default, then shows the secret once', async () => {
		list.mockResolvedValue([]);
		create.mockResolvedValue({ token: { ...live, name: 'new-one' }, secret: SECRET });
		render(PersonalTokens);
		await screen.findByText('No tokens yet.');
		expect((screen.getByLabelText('Expires on') as HTMLInputElement).value).toBe(dayFromNow(30));
		expect((screen.getByRole('checkbox', { name: 'Read sessions' }) as HTMLInputElement).checked).toBe(true);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Send messages' }));
		await fillAndSubmit('new-one');
		await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
		const body = create.mock.calls[0][1];
		expect(body.name).toBe('new-one');
		expect([...(body.scopes ?? [])].sort()).toEqual(['read_sessions', 'send_messages']);
		const days = (new Date(body.expires_at as string).getTime() - Date.now()) / 86_400_000;
		expect(days).toBeGreaterThan(29);
		expect(days).toBeLessThan(31);
		expect(((await screen.findByLabelText('Secret')) as HTMLInputElement).value).toBe(SECRET);
		await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
		expect(screen.queryByLabelText('Secret')).toBeNull();
		expect(document.body.textContent).not.toContain(SECRET);
	});

	it('offers the two workflow scopes with plain descriptions, off by default, and sends them when chosen (IMM-3079)', async () => {
		list.mockResolvedValue([]);
		create.mockResolvedValue({ token: { ...live, name: 'flow' }, secret: SECRET });
		render(PersonalTokens);
		await screen.findByText('No tokens yet.');
		const manage = screen.getByRole('checkbox', { name: 'Manage workflows' }) as HTMLInputElement;
		const run = screen.getByRole('checkbox', { name: 'Run workflows' }) as HTMLInputElement;
		expect(manage.checked).toBe(false);
		expect(run.checked).toBe(false);
		expect(document.body.textContent).toMatch(/List, read, create, change and delete an organization's workflows/);
		expect(document.body.textContent).toMatch(/start and cancel runs/);
		await fireEvent.click(manage);
		await fireEvent.click(run);
		await fillAndSubmit('flow');
		await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
		expect([...(create.mock.calls[0][1].scopes ?? [])].sort()).toEqual(['manage_workflows', 'read_sessions', 'run_workflows']);
	});

	it('cannot be created with no scope or an expiry past a year', async () => {
		list.mockResolvedValue([]);
		render(PersonalTokens);
		await screen.findByText('No tokens yet.');
		await fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'x' } });
		const submit = screen.getByRole('button', { name: 'Create token' }) as HTMLButtonElement;
		expect(submit.disabled).toBe(false);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Read sessions' }));
		expect(submit.disabled).toBe(true);
		expect(screen.getByTestId('scope-none')).toBeTruthy();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Read sessions' }));
		expect(submit.disabled).toBe(false);
		await fireEvent.input(screen.getByLabelText('Expires on'), { target: { value: dayFromNow(400) } });
		expect(submit.disabled).toBe(true);
		expect(screen.getByTestId('expiry-problem').textContent).toMatch(/personal token can last at most 365 days/);
		await fireEvent.input(screen.getByLabelText('Expires on'), { target: { value: '' } });
		expect(submit.disabled).toBe(true);
		expect(screen.getByTestId('expiry-problem').textContent).toMatch(/personal token must expire/);
	});

	it('says so when the name is taken', async () => {
		list.mockResolvedValue([]);
		create.mockRejectedValue(new ApiError(409, 'POST /api/v1/me/tokens', { status: 409, title: 'Conflict', type: 'about:blank', detail: 'dup' }));
		render(PersonalTokens);
		await screen.findByText('No tokens yet.');
		await fillAndSubmit('assistant');
		expect((await screen.findByRole('alert')).textContent).toMatch(/already have a token with that name/);
		expect(screen.queryByLabelText('Secret')).toBeNull();
	});

	it('rotates after a confirm and shows the replacement once, with the grace', async () => {
		rotate.mockResolvedValue({ token: { ...live, id: 'x', name: 'assistant-2' }, secret: SECRET, previous: { ...live, rotated_at: '2026-11-06T00:00:00Z' } });
		render(PersonalTokens);
		await screen.findByText('assistant');
		await fireEvent.click(within(row('assistant')).getByRole('button', { name: 'Rotate' }));
		expect(rotate).not.toHaveBeenCalled();
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotate).toHaveBeenCalledWith(undefined, live.id));
		expect(((await screen.findByLabelText('Secret')) as HTMLInputElement).value).toBe(SECRET);
		expect(screen.getByTestId('rotate-grace').textContent).toMatch(/“assistant” keeps working for 24 hours/);
	});

	it('revokes after a confirm, and not before', async () => {
		revoke.mockResolvedValue(undefined);
		render(PersonalTokens);
		await screen.findByText('assistant');
		await fireEvent.click(within(row('assistant')).getByRole('button', { name: 'Revoke' }));
		expect(revoke).not.toHaveBeenCalled();
		const dialog = await screen.findByRole('alertdialog');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Revoke' }));
		await waitFor(() => expect(revoke).toHaveBeenCalledWith(undefined, live.id));
	});
});
