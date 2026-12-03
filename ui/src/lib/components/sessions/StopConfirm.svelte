<script lang="ts">
	import { tick } from 'svelte';

	/**
	 * Stop with its two-tap confirm (IMM-2491 review, shared by the History tab's rows and the Sessions dashboard's
	 * since IMM-2496): the first tap turns the control into a question with Keep focused first; Yes stops. The caller
	 * decides whether the row offers Stop at all (`stoppable` in sessionState.ts) and hides its own siblings
	 * while `asking`, so the question takes the row.
	 */
	let {
		title,
		busy = false,
		asking = $bindable(false),
		onstop,
		afterStop
	}: {
		/** The session's title, which names the buttons. */
		title: string;
		/** A stop is under way for it: the button waits. */
		busy?: boolean;
		/** The question is showing. */
		asking?: boolean;
		/** Yes was tapped. */
		onstop: () => void | Promise<void>;
		/** Where focus goes once Yes was tapped (Stop is disabled while it is sent); absent, nowhere. */
		afterStop?: () => HTMLElement | null | undefined;
	} = $props();

	let root: HTMLElement | undefined = $state();

	async function ask() {
		asking = true;
		await tick();
		root?.querySelector<HTMLElement>('.keep')?.focus();
	}
	async function keep() {
		asking = false;
		await tick();
		root?.querySelector<HTMLElement>('.stop')?.focus();
	}
	async function confirm() {
		asking = false;
		const done = onstop();
		await tick();
		afterStop?.()?.focus();
		await done;
	}
</script>

<span class="stopbox" class:asking bind:this={root}>
	{#if asking}
		<div class="confirm" role="group" aria-label={`Stop ${title}?`}>
			<p>Stop this session? It cannot be resumed.</p>
			<button type="button" class="button danger" aria-label={`Yes, stop ${title}`} onclick={confirm}>Stop</button>
			<button type="button" class="button keep" aria-label={`Keep ${title}`} onclick={keep}>Keep</button>
		</div>
	{:else}
		<button
			type="button"
			class="button danger stop"
			disabled={busy}
			aria-label={busy ? `Stopping ${title}…` : `Stop ${title}`}
			onclick={ask}>{busy ? 'Stopping…' : 'Stop'}</button
		>
	{/if}
</span>

<style>
	/* The wrapper adds no box of its own: its children lay out in the row they sit in. */
	.stopbox {
		display: contents;
	}

	.button {
		font: inherit;
		padding: 0.4rem 0.8rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
		justify-self: start;
	}

	.button.danger {
		color: var(--red);
		border-color: currentColor;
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
		flex: 1 1 100%;
	}

	.confirm p {
		flex: 1 1 100%;
		margin: 0;
		font-weight: 600;
	}

	/* A phone: a touch target, and Stop small and apart from the row's main control so a mis-tap does not reach it. */
	@media (max-width: 640px) {
		.button {
			min-height: var(--touch, 44px);
		}

		.stop {
			flex: none;
			min-width: var(--touch, 44px);
			font-size: var(--text-s, 0.85rem);
		}

		.confirm .button {
			flex: 1 1 0;
		}
	}
</style>
