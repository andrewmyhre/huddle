<script lang="ts">
	import { tick } from 'svelte';
	import { MenuButton } from '$lib/menuButton.svelte';
	import {
		cancelQueuedRequest,
		listProjectProviders,
		processNextRequest,
		redirectRequest,
		sendNowRequest,
		type ApiClient,
		type ProjectProviderChoices,
		type RequestItem
	} from '$lib/api';
	import {
		buttonName,
		CANCEL_CONFIRM,
		choicesFailure,
		queueMoved,
		REDIRECT_NOTE,
		redirectDefaults,
		refusal
	} from '$lib/requestActions';

	/**
	 * The queue actions of one queued message in the open session
	 * (IMM-2404): Process next, Send now and Redirect, and in the menu form Cancel (IMM-2786)
	 * (docs/request-queue.md). A button shows only where the server's flag says
	 * the caller may use it, so nothing here derives roles. State is per
	 * message because there is one of these per message.
	 */
	let {
		item,
		client,
		changed,
		announce,
		focusFallback,
		menu = false
	}: {
		/** The message's row of GET /api/v1/requests, with the server's flags. */
		item: RequestItem;
		/** The client of the session's organization; the default when absent. */
		client?: ApiClient;
		/** Called after a call, so the flags are read again. */
		changed: () => Promise<void> | void;
		/** Said politely to a screen reader after an action succeeds (IMM-2402). */
		announce?: (text: string) => void;
		/** Where focus goes when the button that had it is gone, e.g. the thread heading (IMM-2402). */
		focusFallback?: () => void;
		/**
		 * The actions sit behind a small ellipsis menu button (IMM-2784, the Activity panel) instead of in a row of
		 * buttons (the thread). Same actions, calls, flags and wording either way.
		 */
		menu?: boolean;
	} = $props();

	let moveBtn: HTMLButtonElement | undefined = $state();
	let sendBtn: HTMLButtonElement | undefined = $state();
	let redirectBtn: HTMLButtonElement | undefined = $state();
	let cancelBtn: HTMLButtonElement | undefined = $state();

	// The ellipsis menu (IMM-2784) is a menu button (ARIA APG), the shared helper's (IMM-2808). It opens below its line,
	// inside a scroller that clips it, so it is brought into view.
	const mb = new MenuButton({ scrollIntoView: true });
	const uid = $props.id();

	/**
	 * After an action or a cancel: back to the button that opened it if it is
	 * still there, else to the fallback. Without this the focused
	 * control disappears and focus drops to body (PR #211 review).
	 */
	async function restoreFocus(el: HTMLButtonElement | undefined) {
		// In the menu form the item that had focus is gone with the menu: the ellipsis button is the way back.
		if (menu) el = mb.trigger as HTMLButtonElement | undefined;
		await tick();
		if (el?.isConnected) el.focus({ preventScroll: true });
		else focusFallback?.();
	}

	let moving = $state(false);
	let moveError: string | null = $state(null);
	let sending = $state(false);
	let sendError: string | null = $state(null);
	let cancelConfirming = $state(false);
	let cancelling = $state(false);
	let cancelError: string | null = $state(null);
	let redirecting = $state(false);
	let choices: ProjectProviderChoices | null = $state(null);
	let choicesError: string | null = $state(null);
	let pickProvider = $state('');
	let pickModel = $state('');
	let redirectBusy = $state(false);
	let redirectError: string | null = $state(null);
	// A later open or cancel makes an earlier choices load stale.
	let openSeq = 0;

	const formID = $derived(`redirect-${item.session_id}-${item.n}`);
	const modelsOf = (id: string) => choices?.providers.find((p) => p.id === id)?.models ?? [];

	async function processNext() {
		moving = true;
		moveError = null;
		let ok = false;
		try {
			await processNextRequest(client, item.project_id, item.session_id, item.n);
			ok = true;
			await changed();
		} catch (e) {
			const f = refusal(e, [404, 409], 'The request can no longer be moved.', 'Could not move the request. Try again.');
			moveError = f.text;
			if (queueMoved(e)) await changed();
		} finally {
			moving = false;
		}
		if (ok) {
			announce?.(`Request ${item.n} will be processed next`);
			await restoreFocus(moveBtn);
		}
	}

	// Send now and Process now act on the first press, with no confirmation (IMM-2825). A press while a send is in
	// flight does nothing: the button is disabled, but a second click can land before the disabled state paints.
	async function sendNow() {
		if (sending) return;
		sending = true;
		sendError = null;
		let ok = false;
		try {
			await sendNowRequest(client, item.project_id, item.session_id, item.n);
			ok = true;
			await changed();
		} catch (e) {
			const f = refusal(e, [404, 409], 'The request can no longer be sent now.', 'Could not send the request now. Try again.');
			sendError = f.text;
			if (queueMoved(e)) await changed();
		} finally {
			sending = false;
		}
		if (ok) {
			announce?.(`Request ${item.n} sent now`);
			await restoreFocus(sendBtn);
		}
	}

	// Cancel (IMM-2786) is a menu item only: it asks first, since a cancelled message is never sent.
	async function cancelQueued() {
		cancelling = true;
		cancelError = null;
		let ok = false;
		try {
			await cancelQueuedRequest(client, item.project_id, item.session_id, item.n);
			ok = true;
			cancelConfirming = false;
			await changed();
		} catch (e) {
			const f = refusal(e, [404, 409], 'The request can no longer be cancelled.', 'Could not cancel the request. Try again.');
			cancelError = f.text;
			if (queueMoved(e)) {
				cancelConfirming = false;
				await changed();
			}
		} finally {
			cancelling = false;
		}
		if (ok) {
			announce?.(`Request ${item.n} cancelled`);
			await restoreFocus(cancelBtn);
		}
	}

	function keepMessage() {
		cancelConfirming = false;
		void restoreFocus(cancelBtn);
	}

	async function openRedirect() {
		const mine = ++openSeq;
		redirecting = true;
		choices = null;
		choicesError = null;
		redirectError = null;
		pickProvider = item.provider_id;
		pickModel = item.model;
		try {
			const c = await listProjectProviders(client, item.project_id);
			if (mine !== openSeq) return;
			choices = c;
			const d = redirectDefaults(c, item);
			pickProvider = d.provider;
			pickModel = d.model;
		} catch (e) {
			if (mine !== openSeq) return;
			choicesError = choicesFailure(e);
		}
	}

	function cancelRedirect() {
		openSeq++;
		redirecting = false;
		void restoreFocus(redirectBtn);
	}

	function pickedProvider(id: string) {
		pickProvider = id;
		pickModel = modelsOf(id)[0] ?? '';
	}

	async function submitRedirect() {
		redirectBusy = true;
		redirectError = null;
		let ok = false;
		const model = pickModel;
		try {
			await redirectRequest(client, item.project_id, item.session_id, item.n, { provider_id: pickProvider, model: pickModel });
			ok = true;
			redirecting = false;
			await changed();
		} catch (e) {
			const f = refusal(e, [404, 409, 422], 'The request can no longer be redirected.', 'Could not redirect the request. Try again.');
			redirectError = f.text;
			// 404 and 409 mean the queue has moved on; 422 is the choice's own refusal.
			if (f.shown && queueMoved(e)) await changed();
		} finally {
			redirectBusy = false;
		}
		if (ok) {
			announce?.(`Request ${item.n} redirected to ${model}`);
			await restoreFocus(redirectBtn);
		}
	}
</script>

{#if item.state === 'queued' && (item.can_process_next || item.can_send_now || item.can_redirect || (menu && item.can_cancel))}
	<div class="queue-actions" class:inline-actions={menu} role="group" aria-label={`Queue actions, request ${item.n}`}>
		{#snippet actionButtons()}
			{#if item.can_process_next}
				<button
					type="button"
					class="button"
					bind:this={moveBtn}
					role={menu ? 'menuitem' : undefined}
					tabindex={menu ? -1 : undefined}
					aria-label={buttonName(moving ? 'Moving' : 'Process next', item)}
					disabled={moving}
					onclick={() => {
						mb.close(false);
						void processNext();
					}}
				>
					{moving ? 'Moving...' : 'Process next'}
				</button>
			{/if}
			{#if item.can_send_now}
				<button
					type="button"
					class="button"
					bind:this={sendBtn}
					role={menu ? 'menuitem' : undefined}
					tabindex={menu ? -1 : undefined}
					aria-label={buttonName(menu ? 'Process now' : 'Send now', item)}
					disabled={sending}
					onclick={() => {
						mb.close(false);
						void sendNow();
					}}
				>
					{menu ? 'Process now' : 'Send now'}
				</button>
			{/if}
			{#if item.can_redirect}
				<button
					type="button"
					class="button"
					bind:this={redirectBtn}
					role={menu ? 'menuitem' : undefined}
					tabindex={menu ? -1 : undefined}
					aria-label={buttonName(menu ? 'Change model' : 'Redirect', item)}
					aria-expanded={menu ? undefined : redirecting}
					aria-controls={menu ? undefined : redirecting ? formID : undefined}
					disabled={redirectBusy}
					onclick={() => {
						mb.close(false);
						if (redirecting && !menu) cancelRedirect();
						else void openRedirect();
					}}
				>
					{menu ? 'Change model' : 'Redirect'}
				</button>
			{/if}
			{#if menu && item.can_cancel}
				<button
					type="button"
					class="button"
					bind:this={cancelBtn}
					role="menuitem"
					tabindex={-1}
					aria-label={buttonName('Cancel message', item)}
					disabled={cancelling}
					onclick={() => {
						mb.close(false);
						cancelConfirming = true;
					}}
				>
					Cancel message
				</button>
			{/if}
		{/snippet}
		{#if menu}
			<div class="menu-wrap">
				<button
					type="button"
					class="ellipsis"
					bind:this={mb.trigger}
					aria-haspopup="menu"
					aria-expanded={mb.open}
					aria-controls={mb.open ? `${uid}-menu` : undefined}
					aria-label={buttonName('Queue actions', item)}
					onclick={() => mb.toggle('first')}
					onkeydown={mb.onTriggerKey}>&#8943;</button
				>
				{#if mb.open}
					<div bind:this={mb.menu} id={`${uid}-menu`} class="msg-menu" role="menu" aria-label={`Queue actions, request ${item.n}`} tabindex="-1" onkeydown={mb.onMenuKey}>
						{@render actionButtons()}
					</div>
				{/if}
			</div>
		{:else}
			<div class="actions">
				{@render actionButtons()}
			</div>
		{/if}
		{#if cancelConfirming && item.can_cancel}
			<div class="confirm" role="group" aria-label={`Confirm cancel, request ${item.n}`}>
				<p>{CANCEL_CONFIRM}</p>
				<button
					type="button"
					class="button primary"
					aria-label={buttonName(cancelling ? 'Cancelling' : 'Cancel this message', item)}
					disabled={cancelling}
					onclick={cancelQueued}
				>
					{cancelling ? 'Cancelling...' : 'Cancel this message'}
				</button>
				<button type="button" class="button" disabled={cancelling} onclick={keepMessage}>Keep it</button>
			</div>
		{/if}
		{#if cancelError}<p class="error" role="alert">{cancelError}</p>{/if}
		{#if sendError}<p class="error" role="alert">{sendError}</p>{/if}
		{#if redirecting}
			<form
				class="redirect"
				id={formID}
				aria-label="Redirect request {item.n}"
				onsubmit={(ev) => {
					ev.preventDefault();
					submitRedirect();
				}}
			>
				<p class="note">{REDIRECT_NOTE}</p>
				{#if choicesError}
					<p class="error" role="alert">{choicesError}</p>
				{:else if !choices}
					<p class="note" role="status">Loading the providers and models.</p>
				{:else if choices.providers.length === 0}
					<p class="note">This project may use no provider.</p>
				{:else}
					<label>
						Provider
						<select value={pickProvider} onchange={(ev) => pickedProvider(ev.currentTarget.value)} disabled={redirectBusy}>
							{#each choices.providers as p (p.id)}
								<option value={p.id}>{p.name}</option>
							{/each}
						</select>
					</label>
					<label>
						Model
						<select value={pickModel} onchange={(ev) => (pickModel = ev.currentTarget.value)} disabled={redirectBusy || modelsOf(pickProvider).length === 0}>
							{#each modelsOf(pickProvider) as m (m)}
								<option value={m}>{m}</option>
							{/each}
						</select>
					</label>
					{#if modelsOf(pickProvider).length === 0}
						<p class="note">No model can be used on this provider right now.</p>
					{/if}
				{/if}
				{#if redirectError}<p class="error" role="alert">{redirectError}</p>{/if}
				<div class="actions">
					<button type="submit" class="button primary" disabled={redirectBusy || !choices || !pickProvider || !pickModel}>
						{redirectBusy ? 'Redirecting...' : 'Redirect request'}
					</button>
					<button type="button" class="button" disabled={redirectBusy} onclick={cancelRedirect}>Cancel</button>
				</div>
			</form>
		{/if}
		{#if moveError}<p class="error" role="alert">{moveError}</p>{/if}
	</div>
{/if}

<style>
	.queue-actions {
		display: grid;
		gap: 0.4rem;
		margin: 0.2rem 0 0.4rem 2rem;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
	}

	/* In the menu form the component sits ON the entry's line: its box dissolves so the ellipsis is a flex item of the
	   line (pushed to the end), and its confirm, form and errors each take a full row under it. The 44px button is pulled
	   into the line's height with negative margins. */
	.queue-actions.inline-actions {
		display: contents;
	}

	.inline-actions > :global(*:not(.menu-wrap)) {
		flex: 1 1 100%;
		margin-left: 2rem;
	}

	.inline-actions .menu-wrap {
		margin-left: auto;
		margin-block: -0.7rem;
	}

	.button {
		font: inherit;
		font-size: var(--text-s, 0.85rem);
		padding: 0.25rem 0.6rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.button[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.menu-wrap {
		position: relative;
		justify-self: end;
	}

	.ellipsis {
		font: inherit;
		line-height: 1;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		border: 1px solid transparent;
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.ellipsis:hover,
	.ellipsis:focus-visible,
	.ellipsis[aria-expanded='true'] {
		border-color: var(--border);
	}

	/* Named msg-menu, not menu: a global .menu rule once styled the app sidebar (height: 100dvh, removed with it in IMM-2938;
	   position: sticky), and a bare .menu here picked up its height and stretched the items (IMM-2833). */
	.msg-menu {
		position: absolute;
		right: 0;
		z-index: 10;
		min-width: 12rem;
		max-width: calc(100vw - 2 * var(--space-m, 1rem));
		display: grid;
		padding: 0.25rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.5rem;
		background: var(--surface-raised);
		color: var(--ink);
	}

	.msg-menu .button {
		text-align: left;
		border: 0;
		min-height: var(--touch, 44px);
	}

	.msg-menu .button:hover,
	.msg-menu .button:focus-visible {
		background: var(--surface);
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: center;
	}

	.confirm p {
		flex-basis: 100%;
		margin: 0;
	}

	.redirect {
		display: grid;
		gap: 0.4rem;
		padding-top: 0.4rem;
		border-top: 1px solid var(--divider);
	}

	.redirect label {
		display: grid;
		gap: 2px;
		font-size: var(--text-s, 0.85rem);
	}

	.note {
		margin: 0;
		color: var(--ink-dim);
	}

	.error {
		margin: 0;
		color: var(--red);
	}

	/* A phone: the actions sit under the message at its own indent, each one a touch target; the confirm and
	   redirect controls stack at full width, and the pickers are 16px so iOS does not zoom. */
	@media (max-width: 640px) {
		.queue-actions {
			margin-left: var(--space-s, 0.5rem);
		}

		.button {
			min-height: var(--touch, 44px);
			padding: 0 var(--space-m, 1rem);
		}

		.actions > .button {
			flex: 1 1 auto;
		}

		.confirm {
			flex-direction: column;
			align-items: stretch;
		}

		.redirect select {
			min-height: var(--touch, 44px);
			font-size: 1rem;
		}
	}
</style>
