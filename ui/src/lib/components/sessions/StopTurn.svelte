<script lang="ts">
	import type { SessionController } from './sessionController.svelte';
	import { runningTurnID, type Conv } from './sessionState';

	/**
	 * Stop (IMM-2578), the old Cancel turn link (IMM-2452) as a square-icon
	 * button in the live status line's row (IMM-2575), so it takes no line of
	 * its own. Shown only while a turn runs, and it does what Cancel did: cuts
	 * the running turn at once, with no confirmation (the session stays
	 * up and goes idle). Its name is "Stop"; what the queue will still do is
	 * in its title. A failed cancel shows as an alert under the row.
	 */
	let { ctrl, s }: { ctrl: SessionController; s: Conv } = $props();

	// The turn the agent is running, which Stop cuts (IMM-2452).
	const runningTurn = $derived(runningTurnID(s));
	// Stop keeps the queue (IMM-2452): what waits behind the turn still runs, so its hint says so.
	const queuedBehind = $derived(s.messages.filter((m) => m.queued).length);
	const hint = $derived(
		'Cut the running turn short. The session stays up and goes idle' +
			(queuedBehind > 0
				? ` once the ${queuedBehind} queued message${queuedBehind === 1 ? '' : 's'} behind it ${queuedBehind === 1 ? 'has' : 'have'} run; stop the session to drop them.`
				: '.')
	);
	const cancelling = $derived(!!runningTurn && ctrl.cancellingTurn === runningTurn);
	// The accessible name opens with the visible word and says what the queue will still do (IMM-2578 review).
	const name = $derived(
		cancelling
			? 'Stopping…'
			: queuedBehind > 0
				? `Stop turn (${queuedBehind} queued message${queuedBehind === 1 ? '' : 's'} will still run)`
				: 'Stop turn'
	);
</script>

<button
	type="button"
	class="stop"
	data-testid="stop-turn"
	onclick={ctrl.cancelTurn}
	disabled={cancelling}
	title={cancelling ? 'Stopping…' : hint}
	aria-label={name}
>
	<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" focusable="false"><rect x="6" y="6" width="12" height="12" rx="1.5" /></svg
	><span class="word" aria-hidden="true">{cancelling ? 'Stopping…' : 'Stop'}</span>
</button>

<style>
	/* A 44px touch target at every width (IMM-2578 review). */
	.stop {
		flex: none;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.3rem;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		font: inherit;
		font-size: var(--text-s, 0.85rem);
		border: 1px solid currentColor;
		border-radius: 0.35rem;
		background: transparent;
		color: var(--red);
		cursor: pointer;
	}

	.stop svg {
		fill: currentColor;
	}

	.stop[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	/* A phone: an icon, so the status text keeps the room (IMM-2586); the name is still "Stop turn". */
	@media (max-width: 640px) {
		.stop {
			padding: 0;
		}

		.stop .word {
			display: none;
		}
	}

	.stop:focus-visible {
		outline: 2px solid currentColor;
		outline-offset: 2px;
	}
</style>
