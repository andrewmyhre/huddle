<script lang="ts" generics="T">
	import { tick } from 'svelte';

	/**
	 * Dismiss all with the same two-tap confirm as Stop (IMM-2647, StopConfirm.svelte): the first tap turns the control
	 * into a question with Keep focused first, and Yes dismisses. The caller decides whether to offer it at all, and
	 * only to a person who may dismiss every row it names.
	 */
	let {
		rows,
		busy = false,
		ondismiss
	}: {
		/** The sessions it would move to History now; the set is fixed when the person first taps. */
		rows: readonly T[];
		/** The dismissals are being sent: the button waits. */
		busy?: boolean;
		/** Yes was tapped, with the rows the question named (a poll since then adds none). The caller reports any failure. */
		ondismiss: (rows: readonly T[]) => Promise<unknown>;
	} = $props();

	let asking = $state(false);
	let held: readonly T[] = $state.raw([]);
	const count = $derived(asking ? held.length : rows.length);
	let root: HTMLElement | undefined = $state();

	async function ask() {
		held = [...rows];
		asking = true;
		await tick();
		root?.querySelector<HTMLElement>('.keep')?.focus();
	}
	async function keep() {
		asking = false;
		await tick();
		root?.querySelector<HTMLElement>('.dismiss-all')?.focus();
	}
	async function confirm() {
		asking = false;
		await ondismiss(held);
	}
</script>

<div class="box" bind:this={root}>
	{#if asking}
		<div class="confirm" role="group" aria-label="Dismiss all {count} failed and interrupted sessions?">
			<p>Move {count} sessions to Closed?</p>
			<button type="button" class="button yes" aria-label="Yes, dismiss all {count}" onclick={confirm}>Dismiss all</button>
			<button type="button" class="button keep" aria-label="Keep them" onclick={keep}>Keep</button>
		</div>
	{:else}
		<button type="button" class="button dismiss-all" disabled={busy} title="Move to Closed" onclick={ask}>{busy ? 'Dismissing…' : `Dismiss all (${count})`}</button>
	{/if}
</div>

<style>
	.box {
		margin-bottom: var(--space-s, 0.5rem);
	}

	.button {
		font: inherit;
		min-height: var(--touch, 44px);
		padding: 0 0.8rem;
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

	.confirm {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}

	.confirm p {
		flex: 1 1 100%;
		margin: 0;
		font-weight: 600;
	}

	.confirm .button {
		flex: 1 1 0;
	}
</style>
