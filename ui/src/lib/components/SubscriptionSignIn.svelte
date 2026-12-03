<script lang="ts">
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ApiError, problemText } from '$lib/api';
	import {
		cancelSubscriptionLogin,
		createSubscription,
		startSubscriptionLogin,
		submitSubscriptionLoginCode,
		type ClaudeSubscription
	} from '$lib/api/subscriptions';

	/**
	 * "Add Claude subscription" and "Sign in again" (IMM-2957): name it (optional), Sign in with Claude (the relay of
	 * IMM-2961 answers the address of Claude Code's own sign-in; it opens in a new tab), paste the code that page shows
	 * back, and see the account it signed in. Huddle stores no credential, so there is no token to paste: the code is
	 * relayed once and forgotten.
	 *
	 * The sign-in is a different tab, and on a phone the browser may drop this one to the background, so all state lives
	 * in this component for as long as it stays mounted; nothing is kept elsewhere. THE CODE IS A SECRET: it lives only in
	 * `code` and in the request body. It is never written to the address, localStorage, sessionStorage, a log line or an
	 * error message, the field has no name and sits in a form that never navigates, and it is cleared the moment it is
	 * sent (one code per sign-in).
	 *
	 * Closing the dialog while a sign-in runs cancels it (DELETE .../login), so no pod is left waiting for a code.
	 */
	let {
		existing = null,
		onclose,
		onchange
	}: {
		/** A subscription to sign in again; null registers a new one. */
		existing?: ClaudeSubscription | null;
		onclose: () => void;
		/** The list changed (a subscription was created, or a sign-in finished): reload it. */
		onchange: () => void;
	} = $props();

	type Phase = 'form' | 'starting' | 'waiting' | 'submitting' | 'done';
	type Failure = { kind: 'busy' | 'rejected' | 'other'; text: string };

	const TERMS_URL = 'https://code.claude.com/docs/en/legal-and-compliance';

	let phase: Phase = $state('form');
	// Captured once: the dialog is mounted per use, so a change of the prop does not matter.
	// svelte-ignore state_referenced_locally
	let subId: string | null = $state(existing?.id ?? null);
	let name = $state('');
	let loginUrl = $state('');
	let expiresAt: string | null = $state(null);
	let code = $state('');
	let account: { email: string; org: string } | null = $state(null);
	let failure: Failure | null = $state(null);
	let notice: string | null = $state(null);
	let pasteHint: string | null = $state(null);
	let closed = false;

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	/** The sign-in's pod is gone or never was: either way there is nothing left to cancel. */
	async function cancelQuietly(id: string) {
		try {
			await cancelSubscriptionLogin(undefined, id);
		} catch {
			// 404 means none was running; any other failure ends with the pod's own ten minute limit.
		}
	}

	/** The address of Claude Code's own sign-in, as the server checks it: https, a Claude host, the authorize path. */
	function authorizeUrlOk(raw: string): boolean {
		let u: URL;
		try {
			u = new URL(raw);
		} catch {
			return false;
		}
		if (u.protocol !== 'https:' || u.username !== '' || u.password !== '' || !u.pathname.endsWith('/oauth/authorize')) return false;
		return ['claude.com', 'claude.ai'].some((h) => u.hostname === h || u.hostname.endsWith('.' + h));
	}

	async function signIn() {
		// One start at a time: a second click before the first answers must not create or start again.
		if (phase === 'starting') return;
		failure = null;
		notice = null;
		pasteHint = null;
		phase = 'starting';
		try {
			if (subId === null) {
				const made = await createSubscription(undefined, name.trim() === '' ? {} : { name: name.trim() });
				subId = made.id;
				onchange();
			}
			const id = subId;
			const out = await startSubscriptionLogin(undefined, id);
			if (closed) {
				await cancelQuietly(id);
				return;
			}
			if (!authorizeUrlOk(out.url)) {
				await cancelQuietly(id);
				phase = 'form';
				failure = { kind: 'other', text: 'Huddle was given a sign-in address that is not Claude’s, so it was not opened. Please try again.' };
				return;
			}
			loginUrl = out.url;
			expiresAt = out.expires_at;
			phase = 'waiting';
			// May be refused after the awaits above (a phone browser wants a tap); the link below is the fallback.
			window.open(out.url, '_blank', 'noopener,noreferrer');
		} catch (e) {
			if (closed) return;
			phase = 'form';
			failure = e instanceof ApiError && e.status === 409 && subId !== null ? { kind: 'busy', text: 'A sign-in for this subscription is already running.' } : { kind: 'other', text: describe(e) };
		}
	}

	async function cancelRunning() {
		if (subId === null) return;
		failure = null;
		await cancelQuietly(subId);
		notice = 'The running sign-in was cancelled. You can sign in again now.';
	}

	async function paste() {
		pasteHint = null;
		try {
			code = (await navigator.clipboard.readText()).trim();
			if (code === '') pasteHint = 'Your clipboard is empty. Copy the code on the Claude page, then paste it here.';
		} catch {
			pasteHint = 'Your browser did not allow pasting. Press and hold in the field, then choose Paste.';
		}
	}

	async function submit(e: SubmitEvent) {
		// The form never navigates: a GET would put the code in the address.
		e.preventDefault();
		const id = subId;
		const sent = code.trim();
		if (id === null || sent === '' || phase !== 'waiting') return;
		failure = null;
		phase = 'submitting';
		// One code per sign-in: it is spent whatever the outcome, so it leaves the field now.
		code = '';
		try {
			const out = await submitSubscriptionLoginCode(undefined, id, sent);
			account = { email: out.account_email, org: out.account_org };
			phase = 'done';
			onchange();
		} catch (err) {
			if (closed) return;
			phase = 'form';
			onchange();
			if (err instanceof ApiError && err.status === 422) {
				const why = problemText(err.problem);
				failure = { kind: 'rejected', text: why !== '' ? why : 'Claude did not accept that code.' };
			} else if (err instanceof ApiError && err.status === 404) {
				failure = { kind: 'rejected', text: 'That sign-in is no longer running.' };
			} else if (err instanceof ApiError && err.status === 504) {
				failure = { kind: 'other', text: 'Claude did not finish signing in in time. Check the subscription in the list, or start a new sign-in.' };
			} else {
				failure = { kind: 'other', text: describe(err) };
			}
		}
	}

	async function close() {
		// Not reachable while the code is in flight: the dialog is busy then, so Cancel, Escape and the scrim do nothing
		// (cancelling now could kill a sign-in that is about to succeed).
		closed = true;
		const id = subId;
		if (id !== null && (phase === 'waiting' || phase === 'starting')) await cancelQuietly(id);
		onclose();
	}

	const until = $derived(expiresAt ? new Date(expiresAt).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' }) : '');
</script>

<ConfirmDialog
	title={existing ? 'Sign in with Claude again' : 'Add Claude subscription'}
	confirmLabel=""
	busyLabel=""
	hideConfirm
	busy={phase === 'submitting'}
	cancelLabel={phase === 'done' ? 'Close' : 'Cancel'}
	oncancel={close}
	onconfirm={() => {}}
>
	<div class="signin">
		{#if phase === 'done'}
			<p class="ok" role="status" data-testid="signin-done">
				Signed in{account && account.email !== '' ? ` as ${account.email}` : ''}.
				{#if account && account.org !== ''}<span class="meta">{account.org}</span>{/if}
			</p>
		{:else}
			<p>You are signing in to Claude Code running in Huddle. Huddle does not keep your credential in its database: Claude Code stores it in a volume that only your own sessions use.</p>
			<p class="risk">
				Using your own subscription this way is at your own account risk, under Anthropic’s terms:
				<a href={TERMS_URL} target="_blank" rel="noopener noreferrer">Legal and compliance</a>.
			</p>
			<p class="private">Private to you.</p>

			{#if failure}
				<p class="error" role="alert" data-testid="signin-error">{failure.text}</p>
			{/if}
			{#if notice}
				<p class="meta" role="status">{notice}</p>
			{/if}

			{#if phase === 'form' || phase === 'starting'}
				{#if existing === null && subId === null}
					<div class="field">
						<label for="sub-name">Name (optional)</label>
						<input id="sub-name" type="text" bind:value={name} maxlength="64" autocomplete="off" spellcheck="false" placeholder="Personal Max" />
					</div>
				{:else if existing?.name}
					<p class="meta">Subscription: {existing.name}</p>
				{/if}
				<div class="actions-col">
					{#if failure?.kind === 'busy'}
						<button type="button" class="button" onclick={cancelRunning}>Cancel the running sign-in</button>
					{/if}
					<button type="button" class="button primary" onclick={signIn} disabled={phase === 'starting'}>
						{phase === 'starting' ? 'Starting…' : failure?.kind === 'busy' || failure?.kind === 'rejected' || failure?.kind === 'other' ? 'Try again' : 'Sign in with Claude'}
					</button>
				</div>
			{:else}
				<p>
					<a class="button open" href={loginUrl} target="_blank" rel="noopener noreferrer">Open the Claude sign-in page</a>
				</p>
				<p class="meta">It opens in a new tab. Sign in there, copy the code it shows, then come back to this tab and paste it below.{until ? ` The sign-in expires at ${until}.` : ''}</p>
				<form onsubmit={submit} aria-label="Paste the code">
					<div class="field">
						<label for="sub-code">Paste the code shown after you sign in</label>
						<div class="row">
							<input
								id="sub-code"
								type="text"
								bind:value={code}
								autocomplete="off"
								autocapitalize="none"
								autocorrect="off"
								spellcheck="false"
								disabled={phase === 'submitting'}
							/>
							<button type="button" class="button" onclick={paste} disabled={phase === 'submitting'}>Paste</button>
						</div>
						{#if pasteHint}<p class="meta" role="status" data-testid="paste-hint">{pasteHint}</p>{/if}
					</div>
					<button type="submit" class="button primary" disabled={phase === 'submitting' || code.trim() === ''}>
						{phase === 'submitting' ? 'Signing in…' : 'Finish sign-in'}
					</button>
				</form>
			{/if}
		{/if}
	</div>
</ConfirmDialog>

<style>
	.signin {
		display: grid;
		gap: var(--space-s);
		min-width: 0;
	}

	.signin p {
		overflow-wrap: anywhere;
	}

	.meta {
		font-size: var(--text-s);
	}

	.private {
		font-weight: var(--font-semibold);
	}

	.error {
		color: var(--tone-red) !important;
	}

	.ok {
		color: var(--tone-green) !important;
		font-weight: var(--font-semibold);
	}

	.field {
		display: grid;
		gap: var(--space-xs);
		min-width: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.row {
		display: flex;
		gap: var(--space-xs);
		min-width: 0;
	}

	input[type='text'] {
		font: inherit;
		flex: 1 1 auto;
		min-width: 0;
		min-height: 44px;
		box-sizing: border-box;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
	}

	.button {
		min-height: 44px;
		box-sizing: border-box;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.actions-col {
		display: grid;
		gap: var(--space-xs);
	}

	form {
		display: grid;
		gap: var(--space-s);
	}

	a {
		color: var(--accent);
		overflow-wrap: anywhere;
	}

	a.button {
		color: inherit;
		text-decoration: none;
		width: 100%;
	}
</style>
