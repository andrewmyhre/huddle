<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		listPersonalTokens,
		createPersonalToken,
		revokePersonalToken,
		rotatePersonalToken,
		problemText,
		ApiError,
		PERSONAL_TOKEN_SCOPES,
		PERSONAL_TOKEN_DEFAULT_DAYS,
		PERSONAL_TOKEN_MAX_DAYS,
		type PersonalToken,
		type PersonalTokenScope
	} from '$lib/api';
	import { dayFromNow, expiryInstant, installExpiryProblem } from './tokenExpiry';

	/**
	 * The Tokens section of /account (IMM-2871): personal API tokens that act as the signed-in user, so an
	 * assistant on a host can read sessions (and, if asked, send messages) as them. Create one with a name, its
	 * scopes and an expiry (30 days by default, at most a year); the secret is shown once; list, rotate (a 24 hour
	 * grace for the old one) and revoke. The API is the authority; a refusal is shown as it comes.
	 *
	 * The secret lives only in `revealed` until the user dismisses it: it is never written to the list, storage or
	 * the URL, and the API never sends it again.
	 */
	let { active = true }: { active?: boolean } = $props();

	const NAME_PATTERN = String.raw`[a-z0-9]([a-z0-9._\-]{0,62}[a-z0-9])?`;

	let tokens: PersonalToken[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);

	let name = $state('');
	let chosen = $state<PersonalTokenScope[]>(['read_sessions']);
	let expires = $state(dayFromNow(PERSONAL_TOKEN_DEFAULT_DAYS));

	let revealed: { name: string; secret: string; replaces?: string } | null = $state(null);
	let copied = $state(false);
	$effect(() => {
		if (!active) {
			revealed = null;
			copied = false;
		}
	});
	let toRevoke: PersonalToken | null = $state(null);
	let toRotate: PersonalToken | null = $state(null);

	const maxDay = $derived(dayFromNow(PERSONAL_TOKEN_MAX_DAYS));
	// The same rule as an install token's: set, in the future, at most a year out.
	const expiryProblem = $derived(
		installExpiryProblem(expires, PERSONAL_TOKEN_MAX_DAYS)
			?.replace('an install token must expire', 'a personal token must expire')
			.replace('An install token', 'A personal token') ?? null
	);

	function toggle(scope: PersonalTokenScope, on: boolean) {
		chosen = on ? [...chosen.filter((s) => s !== scope), scope] : chosen.filter((s) => s !== scope);
	}

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 409) return 'You already have a token with that name (revoked tokens included). Choose another.';
			const text = problemText(e.problem);
			if (e.status === 403) return text !== '' ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load() {
		loading = true;
		listError = null;
		try {
			tokens = await listPersonalTokens();
		} catch {
			tokens = [];
			listError = 'Could not load tokens. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	async function create(e: SubmitEvent) {
		e.preventDefault();
		busy = true;
		actionError = null;
		try {
			const out = await createPersonalToken(undefined, {
				name: name.trim(),
				scopes: [...chosen],
				expires_at: expiryInstant(expires, PERSONAL_TOKEN_MAX_DAYS).toISOString()
			});
			revealed = { name: out.token.name, secret: out.secret };
			copied = false;
			name = '';
			chosen = ['read_sessions'];
			expires = dayFromNow(PERSONAL_TOKEN_DEFAULT_DAYS);
			await load();
		} catch (err) {
			actionError = describe(err);
		} finally {
			busy = false;
		}
	}

	async function copy() {
		if (!revealed) return;
		try {
			await navigator.clipboard.writeText(revealed.secret);
			copied = true;
		} catch {
			actionError = 'Could not copy. Select the secret and copy it by hand.';
		}
	}

	async function confirmRevoke() {
		const target = toRevoke;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			await revokePersonalToken(undefined, target.id);
			toRevoke = null;
			await load();
		} catch (err) {
			actionError = describe(err);
			toRevoke = null;
		} finally {
			busy = false;
		}
	}

	async function confirmRotate() {
		const target = toRotate;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			const out = await rotatePersonalToken(undefined, target.id);
			revealed = { name: out.token.name, secret: out.secret, replaces: target.name };
			copied = false;
			toRotate = null;
			await load();
		} catch (err) {
			if (err instanceof ApiError && err.status === 409) {
				actionError = 'That token was already rotated or revoked. The list has been reloaded; rotate its replacement instead.';
				await load();
			} else {
				actionError = describe(err);
			}
			toRotate = null;
		} finally {
			busy = false;
		}
	}

	function when(s: string | null): string {
		return s === null ? '' : new Date(s).toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
	}

	const STATUS_LABEL: Record<PersonalToken['status'], string> = { active: 'Active', expired: 'Expired', revoked: 'Revoked' };
	const SCOPE_LABEL = Object.fromEntries(PERSONAL_TOKEN_SCOPES.map((s) => [s.scope, s.label])) as Record<string, string>;
</script>

<section class="tokens" aria-labelledby="personal-tokens-heading">
	<h2 id="personal-tokens-heading">Tokens</h2>
	<p class="lede" data-testid="personal-lede">
		A personal token lets an assistant or script, such as Claude Code on a host, act as you. It reaches only what you
		can see, in every organization and project (your personal organization’s General project included), and stops
		working when you lose access. It never reaches admin, token or settings routes. Send it as
		<code>Authorization: Bearer &lt;secret&gt;</code>.
	</p>

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}

	{#if revealed}
		<div class="reveal" role="region" aria-label="New token secret">
			<p class="reveal-head">
				{#if revealed.replaces}
					Token “{revealed.name}” replaces “{revealed.replaces}”. Copy its secret now. You will not see it again.
				{:else}
					Token “{revealed.name}” created. Copy its secret now. You will not see it again.
				{/if}
			</p>
			{#if revealed.replaces}
				<p class="note" data-testid="rotate-grace">“{revealed.replaces}” keeps working for 24 hours (or until it would have expired, if sooner), so switch over now.</p>
			{/if}
			<div class="secret-row">
				<input
					class="secret"
					type="text"
					readonly
					aria-label="Secret"
					value={revealed.secret}
					onfocus={(e) => (e.currentTarget as HTMLInputElement).select()}
				/>
				<button type="button" class="button primary" onclick={copy}>{copied ? 'Copied' : 'Copy'}</button>
			</div>
			<p class="note">Huddle stores only a hash of it. If it is lost, revoke the token and create a new one.</p>
			<button type="button" class="button" onclick={() => (revealed = null)}>Done</button>
		</div>
	{/if}

	<form class="create" onsubmit={create} aria-label="Create a personal token">
		<div class="field">
			<label for="personal-token-name">Token name</label>
			<input
				id="personal-token-name"
				type="text"
				bind:value={name}
				required
				maxlength="64"
				pattern={NAME_PATTERN}
				autocomplete="off"
				spellcheck="false"
			/>
			<p class="field-note">Lowercase letters, digits, “.”, “_” and “-”. Unique among your tokens.</p>
		</div>
		<fieldset class="field">
			<legend>Scopes</legend>
			<div class="verbs">
				{#each PERSONAL_TOKEN_SCOPES as s (s.scope)}
					<label class="check">
						<input
							type="checkbox"
							checked={chosen.includes(s.scope)}
							onchange={(e) => toggle(s.scope, (e.currentTarget as HTMLInputElement).checked)}
						/>
						<span>{s.label}</span>
					</label>
					<p class="field-note scope-help">{s.help}</p>
				{/each}
			</div>
			{#if chosen.length === 0}<p class="field-note" data-testid="scope-none">Tick at least one scope.</p>{/if}
		</fieldset>
		<div class="field">
			<label for="personal-token-expires">Expires on</label>
			<input id="personal-token-expires" type="date" bind:value={expires} required max={maxDay} />
			<p class="field-note">
				Required: a personal token lasts at most {PERSONAL_TOKEN_MAX_DAYS} days ({PERSONAL_TOKEN_DEFAULT_DAYS} by default). It
				stops working at the end of that day.
			</p>
			{#if expiryProblem}<p class="error" role="alert" data-testid="expiry-problem">{expiryProblem}</p>{/if}
		</div>
		<div>
			<button type="submit" class="button primary" disabled={busy || name.trim() === '' || chosen.length === 0 || expiryProblem !== null}>
				{busy ? 'Working…' : 'Create token'}
			</button>
		</div>
	</form>

	{#if loading}
		<p role="status">Loading tokens…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if tokens.length === 0}
		<p class="empty">No tokens yet.</p>
	{:else}
		<ul class="list" aria-label="Personal tokens">
			{#each tokens as t (t.id)}
				<li class="token">
					<div class="token-main">
						<span class="token-name">{t.name}</span>
						<span class="status status-{t.status}">{STATUS_LABEL[t.status]}</span>
						<span class="token-meta token-perms">Scopes: {t.scopes.map((s) => SCOPE_LABEL[s] ?? s).join(', ')}</span>
						<span class="token-meta">
							Created {when(t.created_at)}
							· {t.last_used_at ? `last used ${when(t.last_used_at)}` : 'never used'}
							· expires {when(t.expires_at)}
							{#if t.revoked_at}· revoked {when(t.revoked_at)}{/if}
						</span>
					</div>
					{#if t.status !== 'revoked'}
						<div class="row-actions">
							{#if t.rotated_at === null}
								<button type="button" class="button" onclick={() => (toRotate = t)} disabled={busy}>Rotate</button>
							{/if}
							<button type="button" class="button danger" onclick={() => (toRevoke = t)} disabled={busy}>Revoke</button>
						</div>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if toRotate}
		<ConfirmDialog
			title="Rotate “{toRotate.name}”?"
			confirmLabel="Rotate"
			busyLabel="Rotating…"
			danger={false}
			{busy}
			oncancel={() => (toRotate = null)}
			onconfirm={confirmRotate}
		>
			<p>
				A new token with the same scopes is created and its secret shown once. “{toRotate.name}” keeps working for 24
				hours (or until it would have expired, if sooner), then stops. A token can be rotated once.
			</p>
		</ConfirmDialog>
	{/if}

	{#if toRevoke}
		<ConfirmDialog
			title="Revoke “{toRevoke.name}”?"
			confirmLabel="Revoke"
			busyLabel="Revoking…"
			{busy}
			oncancel={() => (toRevoke = null)}
			onconfirm={confirmRevoke}
		>
			<p>Anything using it is refused from now on. This cannot be undone, and the name stays taken.</p>
		</ConfirmDialog>
	{/if}
</section>

<style>
	.tokens {
		display: grid;
		gap: var(--space-m);
		max-width: 44rem;
		min-width: 0;
	}

	h2 {
		margin: 0;
	}

	.lede,
	.empty,
	.note,
	.field-note {
		margin: 0;
		color: var(--ink-dim);
	}

	.field-note,
	.note {
		font-size: var(--text-s);
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	code {
		font-family: var(--font-mono, monospace);
		overflow-wrap: anywhere;
	}

	.create {
		display: grid;
		gap: var(--space-m);
	}

	.field {
		display: grid;
		gap: var(--space-xs);
		margin: 0;
		padding: 0;
		border: none;
		min-width: 0;
	}

	.field label,
	.field legend {
		font-weight: var(--font-semibold);
		padding: 0;
	}

	.field input[type='text'],
	.field input[type='date'],
	.secret {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
		/* A 44px touch target on a phone. */
		min-height: 44px;
		box-sizing: border-box;
	}

	.verbs {
		display: grid;
		gap: var(--space-xxs);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s);
		min-height: 44px;
		font-weight: var(--font-medium);
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}

	.scope-help {
		margin-top: calc(-1 * var(--space-xs));
	}

	.row-actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.token-perms {
		overflow-wrap: anywhere;
	}

	.reveal {
		display: grid;
		gap: var(--space-s);
		padding: var(--space-m);
		border: 1px solid var(--tone-amber);
		border-radius: var(--radius-m);
		background: var(--surface);
		justify-items: start;
	}

	.reveal-head {
		margin: 0;
		font-weight: var(--font-semibold);
		color: var(--tone-amber);
	}

	.secret-row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
		width: 100%;
	}

	.secret {
		flex: 1 1 16rem;
		font-family: var(--font-mono, monospace);
		max-width: none;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
	}

	.token {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s) var(--space-m);
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		background: var(--surface);
	}

	.token-main {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xxs) var(--space-s);
		min-width: 0;
	}

	.token-name {
		font-weight: var(--font-semibold);
		font-family: var(--font-mono, monospace);
		overflow-wrap: anywhere;
	}

	.token-meta {
		flex-basis: 100%;
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.status {
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
	}

	.status-active {
		color: var(--tone-green);
	}

	.status-expired {
		color: var(--tone-amber);
	}

	.status-revoked {
		color: var(--tone-gray);
	}
</style>
