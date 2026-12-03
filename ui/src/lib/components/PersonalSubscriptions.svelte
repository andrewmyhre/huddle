<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import SubscriptionSignIn from '$lib/components/SubscriptionSignIn.svelte';
	import { ApiError, problemText } from '$lib/api';
	import {
		deleteSubscription,
		listSubscriptions,
		logoutSubscription,
		patchSubscription,
		type ClaudeSubscription
	} from '$lib/api/subscriptions';

	/**
	 * The Subscriptions section of /account (IMM-2957): the user's own Claude subscriptions, signed in through Claude
	 * Code's own sign-in (IMM-2961). Each shows its name, the account it signed in, its status and whether it is the
	 * default; rename, set default, sign in again, sign out and delete. Private to the user: the routes are keyed by the
	 * session's subject and another user's subscription is a 404. Huddle holds no credential, so none is shown or kept.
	 */
	const STATUS: Record<ClaudeSubscription['status'], { icon: string; label: string }> = {
		active: { icon: '✓', label: 'Signed in' },
		pending_login: { icon: '…', label: 'Not signed in yet' },
		signed_out: { icon: '○', label: 'Signed out' },
		error: { icon: '✕', label: 'Sign-in failed' }
	};

	let subs: ClaudeSubscription[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);

	let signIn: { existing: ClaudeSubscription | null } | null = $state(null);
	let toRename: ClaudeSubscription | null = $state(null);
	let renameTo = $state('');
	let toSignOut: ClaudeSubscription | null = $state(null);
	let toDelete: ClaudeSubscription | null = $state(null);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (text !== '') return text;
			if (e.status === 409) return 'That conflicts with another subscription or a sign-in that is running. Please check and try again.';
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load() {
		try {
			subs = await listSubscriptions();
			listError = null;
		} catch {
			listError = 'Could not load subscriptions. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	async function act(fn: () => Promise<unknown>) {
		busy = true;
		actionError = null;
		try {
			await fn();
			await load();
		} catch (e) {
			actionError = describe(e);
		} finally {
			busy = false;
		}
	}

	const makeDefault = (s: ClaudeSubscription) => act(() => patchSubscription(undefined, s.id, { is_default: true }));

	async function confirmRename() {
		const target = toRename;
		if (!target) return;
		toRename = null;
		await act(() => patchSubscription(undefined, target.id, { name: renameTo.trim() }));
	}

	async function confirmSignOut() {
		const target = toSignOut;
		toSignOut = null;
		if (target) await act(() => logoutSubscription(undefined, target.id));
	}

	async function confirmDelete() {
		const target = toDelete;
		toDelete = null;
		if (target) await act(() => deleteSubscription(undefined, target.id));
	}

	function startRename(s: ClaudeSubscription) {
		renameTo = s.name ?? '';
		toRename = s;
	}

	const label = (s: ClaudeSubscription) => s.name ?? 'Unnamed subscription';
</script>

<section class="subs" aria-labelledby="subscriptions-heading">
	<h2 id="subscriptions-heading">Subscriptions</h2>
	<p class="lede">
		Your own Claude subscriptions, for the sessions you start. <strong class="private">Private to you</strong>: no one else can see or use them.
		Huddle keeps no copy of the credential: Claude Code stores it when you sign in.
	</p>

	{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}

	<div>
		<button type="button" class="button primary" onclick={() => (signIn = { existing: null })}>Add Claude subscription</button>
	</div>

	{#if loading}
		<p role="status">Loading subscriptions…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if subs.length === 0}
		<p class="empty">No subscriptions yet.</p>
	{:else}
		<ul class="list" aria-label="Claude subscriptions">
			{#each subs as s (s.id)}
				{@const st = STATUS[s.status]}
				<li class="sub">
					<div class="main">
						<span class="name">{label(s)}</span>
						<span class="chip chip-{s.status}"><span aria-hidden="true">{st.icon}</span> {st.label}</span>
						{#if s.is_default}<span class="chip chip-default">Default</span>{/if}
						{#if s.account_email}<span class="meta">{s.account_email}{s.account_org ? ` · ${s.account_org}` : ''}</span>{/if}
					</div>
					<div class="actions">
						<button type="button" class="button" onclick={() => (signIn = { existing: s })} disabled={busy}>
							{s.status === 'active' ? 'Sign in again' : 'Sign in'}
						</button>
						{#if !s.is_default}<button type="button" class="button" onclick={() => makeDefault(s)} disabled={busy}>Make default</button>{/if}
						<button type="button" class="button" onclick={() => startRename(s)} disabled={busy}>Rename</button>
						{#if s.status === 'active'}<button type="button" class="button" onclick={() => (toSignOut = s)} disabled={busy}>Sign out</button>{/if}
						<button type="button" class="button danger" onclick={() => (toDelete = s)} disabled={busy}>Delete</button>
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	{#if signIn}
		<SubscriptionSignIn existing={signIn.existing} onclose={() => ((signIn = null), load())} onchange={load} />
	{/if}

	{#if toRename}
		<ConfirmDialog title="Rename {label(toRename)}" confirmLabel="Save" busyLabel="Saving…" danger={false} oncancel={() => (toRename = null)} onconfirm={confirmRename}>
			<div class="field">
				<label for="sub-rename">Name (empty clears it)</label>
				<input id="sub-rename" type="text" bind:value={renameTo} maxlength="64" autocomplete="off" spellcheck="false" />
			</div>
		</ConfirmDialog>
	{/if}

	{#if toSignOut}
		<ConfirmDialog title="Sign out of {label(toSignOut)}?" confirmLabel="Sign out" busyLabel="Signing out…" danger={false} oncancel={() => (toSignOut = null)} onconfirm={confirmSignOut}>
			<p>This removes the sign-in from Huddle and tells Anthropic. Sessions cannot use it until you sign in again.</p>
		</ConfirmDialog>
	{/if}

	{#if toDelete}
		<ConfirmDialog title="Delete {label(toDelete)}?" confirmLabel="Delete" busyLabel="Deleting…" oncancel={() => (toDelete = null)} onconfirm={confirmDelete}>
			<p>The subscription and its stored sign-in are removed. This cannot be undone.</p>
		</ConfirmDialog>
	{/if}
</section>

<style>
	.subs {
		display: grid;
		gap: var(--space-m);
		max-width: 44rem;
		min-width: 0;
	}

	h2 {
		margin: 0;
	}

	.lede,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.private {
		color: var(--ink);
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.button {
		min-height: 44px;
		box-sizing: border-box;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
	}

	.sub {
		display: grid;
		gap: var(--space-s);
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		background: var(--surface);
		min-width: 0;
	}

	.main {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xxs) var(--space-s);
		min-width: 0;
	}

	.name {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	.meta {
		flex-basis: 100%;
		font-size: var(--text-s);
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.chip {
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
	}

	.chip-active {
		color: var(--tone-green);
	}

	.chip-pending_login,
	.chip-signed_out {
		color: var(--tone-amber);
	}

	.chip-error {
		color: var(--tone-red);
	}

	.chip-default {
		color: var(--ink-dim);
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.field {
		display: grid;
		gap: var(--space-xs);
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.field input {
		font: inherit;
		min-height: 44px;
		box-sizing: border-box;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		min-width: 0;
		width: 100%;
	}
</style>
