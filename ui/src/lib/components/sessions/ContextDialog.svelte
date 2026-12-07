<script lang="ts">
	import type { SessionController } from './sessionController.svelte';
	import { compactBlocker, contextPercent, launchChangeable, mcpServersLabel, sessionProviderLabel, reopenable, restartBlocker, sessionImage, stopBlocker, time, type Conv } from './sessionState';
	import ModalDialog from './ModalDialog.svelte';
	import RestartSession from './RestartSession.svelte';
	import StopConfirm from './StopConfirm.svelte';

	/**
	 * How full the agent's context is, and Compact (IMM-2455), in a modal the
	 * status row's context indicator opens (IMM-2491). The token count lives
	 * here, not in the row. Compact keeps its guards: disabled while it does not
	 * apply (with why) and while one is being sent, and its error shows here.
	 */
	let {
		open = $bindable(false),
		ctrl,
		s,
		opener
	}: {
		open: boolean;
		ctrl: SessionController;
		s: Conv;
		/** The indicator that opened it, which gets focus back on close. */
		opener?: HTMLElement | null;
	} = $props();

	const fill = $derived(s.session.context);
	const percent = $derived(fill ? contextPercent(fill.used_tokens, fill.window_tokens) : null);
	const image = $derived(sessionImage(s.session, (id) => ctrl.imageOf(id)));
	const mcp = $derived(mcpServersLabel(s.session.mcp_servers));
	const blocker = $derived(compactBlocker(s));
	const restartWhy = $derived(restartBlocker(s));
	const stopWhy = $derived(stopBlocker(s));
	const stopBusy = $derived(ctrl.stopping || ctrl.stoppingIDs.includes(s.session.id));
	const stopError = $derived(ctrl.stopErrors[s.session.id]);
	let stopAsking = $state(false);
	let actions: HTMLElement | undefined = $state();
	/** After a confirmed Stop the question's buttons are gone: focus the dialog itself, which stays open. */
	const afterStop = () => actions?.closest<HTMLElement>('[role="dialog"]');
	const n = (x: number) => x.toLocaleString('en-US');
</script>

<ModalDialog bind:open {opener} title="Context" titleID="context-dialog-title" testid="context-backdrop">
	<!-- The model and image moved here from the status row (IMM-2586), read-only: they change from the links under the message field (IMM-2790). -->
	<p class="dim" data-testid="context-model">Model: {sessionProviderLabel(ctrl.subscriptions, s.session)} · {s.session.model}</p>
	<p class="dim" data-testid="context-image">Image: {image.name}{image.stock && image.name !== 'Stock' ? ' (stock)' : ''}{image.reference ? ` (${image.reference})` : ''}</p>
	{#if s.session.harness_cli_image}
		<p class="dim" data-testid="context-harness-cli">Harness: {s.session.harness_cli_image}</p>
	{/if}
	{#if launchChangeable(s)}<p class="dim" data-testid="context-change-hint">{reopenable(s) ? 'Change the model or image from the links below, before you resume.' : 'Change the model or image from the model and image links under the message field.'}</p>{/if}
	{#if mcp}<p class="dim" data-testid="context-mcp">MCP servers: {mcp}</p>{/if}
	{#if fill && percent !== null}
		<p class="fill" data-testid="context-detail">
			{percent}% used: {n(fill.used_tokens)} of {n(fill.window_tokens)} tokens{fill.estimated ? ' (estimated)' : ''}
			<meter min="0" max="1" high="0.8" value={Math.min(fill.fraction, 1)} aria-hidden="true"></meter>
		</p>
		<p class="dim">Measured at {time(fill.measured_at)}{fill.model ? ` for ${fill.model}` : ''}.</p>
	{:else}
		<p class="dim" data-testid="context-detail">No reading of the context yet.</p>
	{/if}
	{#if s.session.compacting}<p class="dim">Compacting…</p>{/if}
	<p class="dim">Compact summarises the session so far to free room in the agent's context. The agent keeps the summary, not every earlier message.</p>
	<button type="button" class="button compact" onclick={ctrl.compact} disabled={ctrl.compacting || blocker !== null}>
		{ctrl.compacting ? 'Compacting…' : 'Compact context'}
	</button>
	{#if blocker}<p class="dim" data-testid="compact-blocker">{blocker}</p>{/if}
	{#if ctrl.compactError}<p class="error" role="alert">{ctrl.compactError}</p>{/if}
	<!-- Restart and Stop (IMM-2910): always here, whether or not settings changed; disabled with why where they do not apply. -->
	<div class="actions" data-testid="context-session-actions" bind:this={actions}>
		<p class="dim">Restart ends the agent and brings it back with the project's current settings; the history stays. Stop ends the session for good.</p>
		<div class="row">
			{#if stopAsking}
				<!-- The Stop question takes the row (StopConfirm's contract): Restart waits for the answer. -->
			{:else if restartWhy === null}
				<RestartSession {ctrl} {s} />
			{:else}
				<button type="button" class="button" data-testid="restart-disabled" disabled>Restart</button>
			{/if}
			{#if stopWhy === null}
				<StopConfirm title={s.session.title} busy={stopBusy} bind:asking={stopAsking} {afterStop} onstop={() => ctrl.stop(s.session)} />
			{:else}
				<button type="button" class="button danger" data-testid="stop-disabled" disabled>Stop session</button>
			{/if}
		</div>
		{#if restartWhy && !stopAsking}<p class="dim" data-testid="restart-blocker">{restartWhy}</p>{/if}
		{#if stopWhy}<p class="dim" data-testid="stop-blocker">{stopWhy}</p>{/if}
		{#if stopError}<p class="error" role="alert" data-testid="stop-error">{stopError}</p>{/if}
	</div>
</ModalDialog>

<style>
	p {
		margin: 0;
	}

	.fill {
		display: grid;
		gap: 0.3rem;
		overflow-wrap: anywhere;
	}

	meter {
		width: 100%;
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.actions {
		display: grid;
		gap: 0.5rem;
	}

	.row {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		align-items: center;
	}

	.button.danger {
		color: var(--red);
		border-color: currentColor;
	}

	.error {
		color: var(--red);
	}

	.button {
		justify-self: start;
		min-height: var(--touch, 44px);
		font: inherit;
		padding: 0 1rem;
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
</style>
