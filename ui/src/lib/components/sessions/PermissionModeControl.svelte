<script lang="ts">
	import { tick } from 'svelte';
	import { ApiError, problemText, type PermissionMode } from '$lib/api';
	import ModalDialog from './ModalDialog.svelte';

	/**
	 * A session's permission mode (IMM-2581, IMM-2579), in the status row (IMM-2586): one small icon button named
	 * "Permission mode: Manual", "Permission mode: Auto-accept edits" or "Permission mode: Auto", with no visible text (IMM-2868): the shield takes the active tone when Auto or Auto edits is on, so it is never on by
	 * surprise, at every width. Choosing a mode opens a dialog (so the comms area stays as short as it is at rest) that says what each
	 * one does; Auto asks for its own confirm button. Turning Auto off is one tap, and from Auto-accept edits the
	 * dialog offers Ask again. The server decides who may (PermissionRules: Create, and PermissionPrompts: Answer),
	 * so a 403 is shown as one.
	 */
	let {
		mode,
		title,
		toggle = true,
		locked = false,
		capped = false,
		onset
	}: {
		/** The session's mode; absent until it has been read, when nothing shows. */
		mode?: PermissionMode;
		/** The session's title, which names the confirm. */
		title: string;
		/** Offer the button (an open session); the chip shows either way. */
		toggle?: boolean;
		/** The caller may not turn Auto or Auto-accept edits on (PermissionRules: Create, IMM-2928): those are offered disabled. */
		locked?: boolean;
		/** The session started in Manual because its default was more than its creator may hold (IMM-2928). */
		capped?: boolean;
		/** Set the mode; rejects with the API error on a refusal. */
		onset: (mode: PermissionMode) => Promise<unknown>;
	} = $props();

	let asking = $state(false);
	let busy = $state(false);
	let error: string | null = $state(null);
	let opener: HTMLElement | undefined = $state();

	function refusal(e: unknown): string {
		if (e instanceof ApiError && e.status === 403) return 'You do not have permission to change the permission mode.';
		if (e instanceof ApiError) return problemText(e.problem) || `The server refused that (${e.status}). Please try again.`;
		return 'Could not change the permission mode. Please try again.';
	}

	async function set(next: PermissionMode) {
		const wasAsking = asking;
		let ok = false;
		busy = true;
		error = null;
		try {
			await onset(next);
			asking = false;
			ok = true;
		} catch (e) {
			error = refusal(e);
		} finally {
			busy = false;
		}
		// Focus goes back to the button, as Done, Escape and the scrim do (IMM-2586 review). The button is
		// disabled while busy, so this waits until it is enabled again.
		if (ok && wasAsking) {
			await tick();
			opener?.focus();
		}
	}

	const names: Record<PermissionMode, string> = { ask: 'Manual', accept_edits: 'Auto-accept edits', auto: 'Auto' };
	const NEEDS = 'Auto needs permission';
	const NEEDS_HINT = 'You do not have permission to turn Auto or Auto-accept edits on in this project.';
	/** The name of the current mode, with the reason when a default was capped to Manual. */
	const current = $derived(mode ? (mode === 'ask' && capped ? `Manual (${NEEDS})` : names[mode]) : '');

	function press() {
		error = null;
		if (mode === 'auto') void set('ask');
		else asking = true;
	}
</script>

{#snippet face(m: PermissionMode)}
	<svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false"
		><path d="M12 3 5 6v5c0 4.5 3 8 7 10 4-2 7-5.5 7-10V6z" />{#if m === 'auto'}<path d="m9 12 2.2 2.2L15.5 10" />{:else if m === 'accept_edits'}<path d="m9.5 14.5 5-5" />{/if}</svg
	>
{/snippet}

{#if mode}
	<span class="mode" data-testid="permission-mode" data-mode={mode}>
		<!-- One control (IMM-2868), no visible text: the shield is the state. Auto is the ticked shield and Auto edits the
		     half-ticked one, both in the active tone; Manual is the plain shield in the muted icon colour. -->
		{#if toggle}
			<button
				type="button"
				class="icon"
				class:on={mode === 'auto'}
				class:half={mode === 'accept_edits'}
				data-testid={mode === 'auto' ? 'auto-badge' : mode === 'accept_edits' ? 'edits-badge' : undefined}
				bind:this={opener}
				disabled={busy}
				aria-label={`Permission mode: ${current}`}
				title={mode === 'auto'
					? 'Permission mode: Auto. Every tool call is allowed without asking. Tap to turn it off'
					: mode === 'accept_edits'
						? 'Permission mode: Auto-accept edits. File edits in the working directory are allowed without asking. Tap to change it'
						: capped
							? `Permission mode: Manual. The default was more than you may use (${NEEDS}). Each tool call is asked first`
							: 'Permission mode: Manual. Each tool call is asked first. Tap to change it'}
				onclick={press}
			>
				{@render face(mode)}
			</button>
		{:else if mode !== 'ask'}
			<span
				class="icon static"
				class:on={mode === 'auto'}
				class:half={mode === 'accept_edits'}
				data-testid={mode === 'auto' ? 'auto-badge' : 'edits-badge'}
				role="img"
				aria-label={`Permission mode: ${names[mode]}`}
				title={`Permission mode: ${names[mode]}`}>{@render face(mode)}</span
			>
		{/if}
		{#if error && !asking}<span class="error" role="alert">{error}</span>{/if}
	</span>
	{#if toggle}
		<ModalDialog bind:open={asking} {opener} title={`Permission mode for ${title}`} titleID="auto-confirm-title" testid="auto-confirm-backdrop">
			<p class="current">Now: {current}.</p>
			{#if mode === 'accept_edits'}
				<button type="button" class="button" disabled={busy} onclick={() => set('ask')}>Ask before each tool call</button>
			{:else}
				<p class="says">Auto-accept edits runs file edits inside the working directory without a prompt. Everything else is still asked.</p>
				<button type="button" class="button" disabled={busy || locked} title={locked ? NEEDS_HINT : undefined} onclick={() => set('accept_edits')}>{busy ? 'Turning on…' : 'Auto-accept edits'}</button>
			{/if}
			<p class="says">
				Auto allows every tool call this agent asks for, with no prompt, including commands and file changes. Prompts waiting now are
				allowed too. Each call is still shown in the stream.
			</p>
			<button type="button" class="button danger" disabled={busy || locked} title={locked ? NEEDS_HINT : undefined} onclick={() => set('auto')}>{busy ? 'Turning on…' : 'Turn on Auto'}</button>
			{#if locked}<p class="says" data-testid="permission-mode-hint">{NEEDS_HINT}</p>{/if}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
		</ModalDialog>
	{/if}
{/if}

<style>
	.mode {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		flex: none;
	}

	.icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0;
		border: none;
		border-radius: 0.35rem;
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.icon.static {
		cursor: default;
	}

	/* The shield itself takes the active tone (3:1 or better against the page in both themes); no fill behind it. */
	.icon.on,
	.icon.half {
		color: var(--tone-amber);
	}

	.icon svg {
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.icon:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	.says,
	.current,
	.error {
		margin: 0;
	}

	.error {
		color: var(--tone-red);
	}

	.button {
		font: inherit;
		min-height: var(--touch, 44px);
		padding: 0 1rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
		justify-self: start;
	}

	.button.danger {
		border-color: var(--tone-red);
		color: var(--tone-red);
	}
</style>
