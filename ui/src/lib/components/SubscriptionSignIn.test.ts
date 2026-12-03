import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import SubscriptionSignIn from './SubscriptionSignIn.svelte';
import { ApiError } from '$lib/api';
import {
	cancelSubscriptionLogin,
	createSubscription,
	startSubscriptionLogin,
	submitSubscriptionLoginCode,
	type ClaudeSubscription
} from '$lib/api/subscriptions';

vi.mock('$lib/api/subscriptions', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		createSubscription: vi.fn(),
		startSubscriptionLogin: vi.fn(),
		submitSubscriptionLoginCode: vi.fn(),
		cancelSubscriptionLogin: vi.fn()
	};
});

const SID = '11111111-1111-4111-8111-111111111111';
const URL_ = 'https://claude.ai/oauth/authorize?client_id=x&state=STATE123';
const CODE = 'SECRETCODEVALUE1234567890#STATE123';
const made = { id: SID, name: 'Personal', status: 'pending_login' } as ClaudeSubscription;
const create = vi.mocked(createSubscription);
const start = vi.mocked(startSubscriptionLogin);
const submit = vi.mocked(submitSubscriptionLoginCode);
const cancel = vi.mocked(cancelSubscriptionLogin);
const onclose = vi.fn();
const onchange = vi.fn();
let open: ReturnType<typeof vi.fn>;

function problem(status: number, detail: string) {
	return new ApiError(status, 'x', { detail } as never);
}
const mountNew = (existing: ClaudeSubscription | null = null) => render(SubscriptionSignIn, { existing, onclose, onchange });
const field = () => screen.getByLabelText('Paste the code shown after you sign in') as HTMLInputElement;

async function reachCodeStep() {
	mountNew();
	await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
	await screen.findByLabelText('Paste the code shown after you sign in');
}

beforeEach(() => {
	vi.clearAllMocks();
	create.mockResolvedValue(made);
	start.mockResolvedValue({ url: URL_, expires_at: '2026-12-02T10:10:00Z' });
	submit.mockResolvedValue({ status: 'active', account_email: 'me@example.com', account_org: 'Acme' });
	cancel.mockResolvedValue(undefined);
	open = vi.fn(() => null);
	vi.stubGlobal('open', open);
	localStorage.clear();
	sessionStorage.clear();
});
afterEach(() => vi.unstubAllGlobals());

describe('the Sign in with Claude dialog (IMM-2957)', () => {
	it('says what the user is signing in to, the account risk under Anthropic terms with the link, and Private to you', () => {
		mountNew();
		expect(screen.getByText(/signing in to Claude Code running in Huddle/)).toBeTruthy();
		expect(screen.getByText(/at your own account risk, under Anthropic/)).toBeTruthy();
		const link = screen.getByRole('link', { name: 'Legal and compliance' });
		expect(link.getAttribute('href')).toBe('https://code.claude.com/docs/en/legal-and-compliance');
		expect(link.getAttribute('target')).toBe('_blank');
		expect(link.getAttribute('rel')).toContain('noopener');
		expect(screen.getByText('Private to you.')).toBeTruthy();
	});

	it('creates the subscription with the optional name, starts the sign-in and opens its address in a new tab', async () => {
		mountNew();
		await fireEvent.input(screen.getByLabelText('Name (optional)'), { target: { value: ' Personal ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(create).toHaveBeenCalledWith(undefined, { name: 'Personal' });
		expect(start).toHaveBeenCalledWith(undefined, SID);
		expect(open).toHaveBeenCalledWith(URL_, '_blank', 'noopener,noreferrer');
		const fallback = screen.getByRole('link', { name: 'Open the Claude sign-in page' });
		expect(fallback.getAttribute('href')).toBe(URL_);
		expect(onchange).toHaveBeenCalled();
	});

	it('sends no name when none is typed', async () => {
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(create).toHaveBeenCalledWith(undefined, {});
	});

	it('signs an existing subscription in again without creating one', async () => {
		mountNew({ ...made, name: 'Work', status: 'active' });
		expect(screen.queryByLabelText('Name (optional)')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(create).not.toHaveBeenCalled();
		expect(start).toHaveBeenCalledWith(undefined, SID);
	});

	it('relays the pasted code, shows the account email, and never keeps the code anywhere', async () => {
		const before = window.location.href;
		await reachCodeStep();
		await fireEvent.input(field(), { target: { value: CODE } });
		await fireEvent.click(screen.getByRole('button', { name: 'Finish sign-in' }));
		const done = await screen.findByTestId('signin-done');
		expect(submit).toHaveBeenCalledWith(undefined, SID, CODE);
		expect(done.textContent).toContain('Signed in as me@example.com');
		// The code is in no URL, no storage, and no text on the page.
		expect(window.location.href).toBe(before);
		expect(JSON.stringify({ ...localStorage })).not.toContain('SECRETCODE');
		expect(JSON.stringify({ ...sessionStorage })).not.toContain('SECRETCODE');
		expect(document.body.innerHTML).not.toContain('SECRETCODE');
		expect(document.body.textContent).not.toContain('SECRETCODE');
		expect(screen.getByRole('button', { name: 'Close' })).toBeTruthy();
	});

	it('submits with Enter without navigating, and has a field with no name that autofill or a GET could carry', async () => {
		const before = window.location.href;
		await reachCodeStep();
		expect(field().getAttribute('name')).toBeNull();
		expect(field().getAttribute('autocomplete')).toBe('off');
		await fireEvent.input(field(), { target: { value: CODE } });
		const form = screen.getByRole('form', { name: 'Paste the code' });
		const ev = new Event('submit', { bubbles: true, cancelable: true });
		form.dispatchEvent(ev);
		expect(ev.defaultPrevented).toBe(true);
		await screen.findByTestId('signin-done');
		expect(window.location.href).toBe(before);
	});

	it('keeps Finish disabled until there is a code, and clears the field as the code is sent', async () => {
		await reachCodeStep();
		const finish = screen.getByRole('button', { name: 'Finish sign-in' }) as HTMLButtonElement;
		expect(finish.disabled).toBe(true);
		let release: (v: never) => void = () => {};
		submit.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		await fireEvent.input(field(), { target: { value: CODE } });
		expect(finish.disabled).toBe(false);
		await fireEvent.click(finish);
		await waitFor(() => expect(field().value).toBe(''));
		expect(screen.getByRole('button', { name: 'Signing in…' })).toBeTruthy();
		release({ status: 'active', account_email: '', account_org: '' } as never);
		expect((await screen.findByTestId('signin-done')).textContent).toContain('Signed in.');
	});

	it('shows the reason of a 422 and offers a new sign-in, which starts again on the same subscription', async () => {
		submit.mockRejectedValueOnce(problem(422, 'the sign-in refused that code'));
		await reachCodeStep();
		await fireEvent.input(field(), { target: { value: CODE } });
		await fireEvent.click(screen.getByRole('button', { name: 'Finish sign-in' }));
		expect((await screen.findByTestId('signin-error')).textContent).toBe('the sign-in refused that code');
		expect(document.body.textContent).not.toContain('SECRETCODE');
		await fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(create).toHaveBeenCalledTimes(1);
		expect(start).toHaveBeenCalledTimes(2);
		expect(field().value).toBe('');
	});

	it('offers cancel and retry on a 409, and the cancel calls DELETE .../login', async () => {
		start.mockRejectedValueOnce(problem(409, 'busy'));
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		expect((await screen.findByTestId('signin-error')).textContent).toBe('A sign-in for this subscription is already running.');
		expect(screen.getByRole('button', { name: 'Try again' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel the running sign-in' }));
		await waitFor(() => expect(cancel).toHaveBeenCalledWith(undefined, SID));
		expect(await screen.findByText(/running sign-in was cancelled/)).toBeTruthy();
		expect(screen.queryByTestId('signin-error')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(create).toHaveBeenCalledTimes(1);
	});

	it('shows a refused create (a name in use) and lets the user change it', async () => {
		create.mockRejectedValueOnce(problem(409, 'you already have a subscription with that name'));
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		expect((await screen.findByTestId('signin-error')).textContent).toBe('you already have a subscription with that name');
		expect(screen.getByLabelText('Name (optional)')).toBeTruthy();
		expect(start).not.toHaveBeenCalled();
	});

	it.each([
		[404, 'That sign-in is no longer running.'],
		[504, /did not finish signing in in time/]
	])('explains a %s on the code', async (status, text) => {
		submit.mockRejectedValueOnce(new ApiError(status as number, 'x'));
		await reachCodeStep();
		await fireEvent.input(field(), { target: { value: CODE } });
		await fireEvent.click(screen.getByRole('button', { name: 'Finish sign-in' }));
		const t = (await screen.findByTestId('signin-error')).textContent ?? '';
		expect(typeof text === 'string' ? t === text : text.test(t)).toBe(true);
	});

	it('cancels the running sign-in when closed mid-login', async () => {
		await reachCodeStep();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(onclose).toHaveBeenCalled());
		expect(cancel).toHaveBeenCalledWith(undefined, SID);
	});

	it('cancels when closed with Escape too', async () => {
		await reachCodeStep();
		await fireEvent.keyDown(document.querySelector('[role=alertdialog]')!, { key: 'Escape' });
		await waitFor(() => expect(onclose).toHaveBeenCalled());
		expect(cancel).toHaveBeenCalledWith(undefined, SID);
	});

	it('does not cancel anything when closed before a sign-in started, and not after it finished', async () => {
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(onclose).toHaveBeenCalledTimes(1);
		expect(cancel).not.toHaveBeenCalled();
	});

	it('does not cancel a finished sign-in on Close', async () => {
		await reachCodeStep();
		await fireEvent.input(field(), { target: { value: CODE } });
		await fireEvent.click(screen.getByRole('button', { name: 'Finish sign-in' }));
		await screen.findByTestId('signin-done');
		await fireEvent.click(screen.getByRole('button', { name: 'Close' }));
		expect(cancel).not.toHaveBeenCalled();
		expect(onclose).toHaveBeenCalled();
	});

	it('cancels a sign-in that answers after the dialog was closed', async () => {
		let release: (v: never) => void = () => {};
		start.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		await waitFor(() => expect(start).toHaveBeenCalled());
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(onclose).toHaveBeenCalled());
		cancel.mockClear();
		release({ url: URL_, expires_at: '2026-12-02T10:10:00Z' } as never);
		await waitFor(() => expect(cancel).toHaveBeenCalledWith(undefined, SID));
		expect(open).not.toHaveBeenCalled();
	});

	it('survives the user going to the other tab and coming back: the state stays', async () => {
		await reachCodeStep();
		await fireEvent.input(field(), { target: { value: 'half' } });
		document.dispatchEvent(new Event('visibilitychange'));
		window.dispatchEvent(new Event('blur'));
		window.dispatchEvent(new Event('focus'));
		expect(field().value).toBe('half');
		expect(cancel).not.toHaveBeenCalled();
	});

	it('does not cancel while the code is in flight: Cancel, Escape and the scrim do nothing, and the result still lands', async () => {
		await reachCodeStep();
		let release: (v: never) => void = () => {};
		submit.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		await fireEvent.input(field(), { target: { value: CODE } });
		await fireEvent.click(screen.getByRole('button', { name: 'Finish sign-in' }));
		await screen.findByRole('button', { name: 'Signing in…' });
		const dlg = document.querySelector('[role=alertdialog]')!;
		expect((screen.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement).disabled).toBe(true);
		await fireEvent.keyDown(dlg, { key: 'Escape' });
		await fireEvent.click(document.querySelector('.scrim')!);
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(cancel).not.toHaveBeenCalled();
		expect(onclose).not.toHaveBeenCalled();
		release({ status: 'active', account_email: 'me@example.com', account_org: '' } as never);
		expect((await screen.findByTestId('signin-done')).textContent).toContain('me@example.com');
		expect(cancel).not.toHaveBeenCalled();
	});

	it('starts once on a double click: one create and one login start', async () => {
		let release: (v: never) => void = () => {};
		create.mockReturnValueOnce(new Promise((r) => (release = r as never)));
		mountNew();
		const btn = screen.getByRole('button', { name: 'Sign in with Claude' });
		btn.click();
		btn.click();
		release(made as never);
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(create).toHaveBeenCalledTimes(1);
		expect(start).toHaveBeenCalledTimes(1);
		expect(open).toHaveBeenCalledTimes(1);
	});

	it.each([
		['a javascript: address', 'javascript:alert(1)'],
		['a foreign host', 'https://evil.example/oauth/authorize?x=1'],
		['a lookalike host', 'https://claude.ai.evil.example/oauth/authorize'],
		['plain http', 'http://claude.ai/oauth/authorize'],
		['the wrong path', 'https://claude.ai/login'],
		['not a URL', 'not a url'],
		['user info', 'https://claude.ai@evil.example/oauth/authorize']
	])('opens nothing for %s, cancels it and says so', async (_n, bad) => {
		start.mockResolvedValueOnce({ url: bad, expires_at: '2026-12-02T10:10:00Z' });
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		expect((await screen.findByTestId('signin-error')).textContent).toMatch(/not Claude’s/);
		expect(open).not.toHaveBeenCalled();
		expect(document.querySelector('a[href*="evil"], a[href^="javascript"]')).toBeNull();
		expect(screen.queryByLabelText('Paste the code shown after you sign in')).toBeNull();
		await waitFor(() => expect(cancel).toHaveBeenCalledWith(undefined, SID));
	});

	it.each(['https://claude.com/cai/oauth/authorize?x=1', 'https://console.claude.ai/oauth/authorize'])('accepts %s', async (good) => {
		start.mockResolvedValueOnce({ url: good, expires_at: '2026-12-02T10:10:00Z' });
		mountNew();
		await fireEvent.click(screen.getByRole('button', { name: 'Sign in with Claude' }));
		await screen.findByLabelText('Paste the code shown after you sign in');
		expect(open).toHaveBeenCalledWith(good, '_blank', 'noopener,noreferrer');
	});

	describe('the Paste button', () => {
		it('fills the field from the clipboard', async () => {
			const readText = vi.fn(async () => `  ${CODE}\n`);
			vi.stubGlobal('navigator', { clipboard: { readText } });
			await reachCodeStep();
			await fireEvent.click(screen.getByRole('button', { name: 'Paste' }));
			await waitFor(() => expect(field().value).toBe(CODE));
			expect(screen.queryByTestId('paste-hint')).toBeNull();
		});

		it('falls back to a hint when the browser refuses', async () => {
			vi.stubGlobal('navigator', { clipboard: { readText: vi.fn(async () => Promise.reject(new Error('denied'))) } });
			await reachCodeStep();
			await fireEvent.click(screen.getByRole('button', { name: 'Paste' }));
			expect((await screen.findByTestId('paste-hint')).textContent).toMatch(/did not allow pasting/);
			expect(field().value).toBe('');
		});

		it('falls back when there is no clipboard API at all, and says so for an empty clipboard', async () => {
			vi.stubGlobal('navigator', {});
			await reachCodeStep();
			await fireEvent.click(screen.getByRole('button', { name: 'Paste' }));
			expect((await screen.findByTestId('paste-hint')).textContent).toMatch(/did not allow pasting/);
			vi.stubGlobal('navigator', { clipboard: { readText: vi.fn(async () => '  ') } });
			await fireEvent.click(screen.getByRole('button', { name: 'Paste' }));
			await waitFor(() => expect(screen.getByTestId('paste-hint').textContent).toMatch(/clipboard is empty/));
		});
	});
});
