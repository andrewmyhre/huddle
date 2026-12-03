<script lang="ts">
	import { runningTurnID, restartable, type Conv } from './sessionState';
	import type { SessionController } from './sessionController.svelte';

	/**
	 * Restart (IMM-2641): ends the session's harness and brings it back with the project's current secrets,
	 * instructions, image resources and network rules, which a running harness never reads. The history and the
	 * permission mode stay. While a turn is running it asks first, since the restart ends that turn and any
	 * sub-agent running with it; otherwise one tap. Used by the settings notice and the Agents dialog's header.
	 * Offered only while a harness is up; a stopped session has Resume, a dormant one needs nothing.
	 */
	let {
		ctrl,
		s,
		label = 'Restart'
	}: {
		ctrl: Pick<SessionController, 'restart' | 'restarting' | 'restartError'>;
		s: Conv;
		/** The button's text. */
		label?: string;
	} = $props();

	let asking = $state(false);
	// A turn is running when one has started and not completed, or the session reads running.
	const turnRunning = $derived(runningTurnID(s) !== '' || s.session.status === 'running' || s.session.status === 'queued');

	function press() {
		if (turnRunning) asking = true;
		else void ctrl.restart();
	}
	async function confirm() {
		asking = false;
		await ctrl.restart();
	}
</script>

{#if restartable(s)}
	<span class="restart" data-testid="restart">
		{#if asking}
			<span class="confirm" role="group" aria-label="Restart this session?">
				<span class="ask">This ends the current turn and stops any running sub-agents. Nothing runs until your next message.</span>
				<button type="button" class="button danger" data-testid="restart-yes" onclick={confirm}>Restart</button>
				<button type="button" class="button" data-testid="restart-keep" onclick={() => (asking = false)}>Keep running</button>
			</span>
		{:else}
			<button type="button" class="button" data-testid="restart-button" disabled={ctrl.restarting} onclick={press}>{ctrl.restarting ? 'Restarting…' : label}</button>
		{/if}
		{#if ctrl.restartError}<span class="error" role="alert">{ctrl.restartError}</span>{/if}
	</span>
{/if}

<style>
	.restart {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem;
	}

	.ask {
		flex: 1 1 100%;
		font-weight: 600;
	}

	.button {
		font: inherit;
		padding: 0.4rem 0.8rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.button.danger {
		color: var(--red);
		border-color: currentColor;
	}

	.button[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.error {
		flex: 1 1 100%;
		color: var(--red);
		font-size: var(--text-s, 0.85rem);
	}

	@media (max-width: 640px) {
		.button {
			min-height: var(--touch, 44px);
		}

		.confirm .button {
			flex: 1 1 0;
		}
	}
</style>
