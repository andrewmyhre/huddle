<script lang="ts">
	import { tick } from 'svelte';
	import type { LabPermissionRequest } from '$lib/api';
	import { allowAll, allowAllMessage, promptSummary, type AllowAllResult } from '$lib/allowAll';

	/**
	 * Allow all pending prompts of the open session at once (IMM-2582): shown when more than one waits, in the
	 * session header, so it is reachable without opening each prompt. One tap opens a list of exactly what will be
	 * allowed; Allow all in that list sends them. The list is fixed when it opens, so a prompt that arrives
	 * meanwhile is not allowed unseen. A prompt answered meanwhile is skipped and said so.
	 */
	let {
		pending,
		title,
		answer
	}: {
		/** The prompts waiting now (held, not answered). */
		pending: LabPermissionRequest[];
		/** The session's title, which names the buttons. */
		title: string;
		/** Answer one request (the controller's, which reads the session again). */
		answer: (requestID: string, a: { allow: boolean }) => Promise<boolean>;
	} = $props();

	let asking = $state(false);
	let listed: LabPermissionRequest[] = $state([]);
	let busy = $state(false);
	let result: AllowAllResult | null = $state(null);
	let root: HTMLElement | undefined = $state();

	async function open() {
		result = null;
		listed = pending.slice();
		asking = true;
		await tick();
		root?.querySelector<HTMLElement>('.keep')?.focus();
	}

	async function cancel() {
		asking = false;
		await tick();
		root?.querySelector<HTMLElement>('.start')?.focus();
	}

	async function confirm() {
		busy = true;
		try {
			result = await allowAll(
				listed.map((p) => p.request_id),
				answer
			);
		} finally {
			busy = false;
			asking = false;
		}
	}
</script>

{#if pending.length > 1 || asking || result}
	<div class="allowall" bind:this={root} data-testid="allow-all">
		{#if asking}
			<div class="confirm" role="group" aria-label={`Allow all ${listed.length} prompts for ${title}?`}>
				<p>Allow these {listed.length} tool calls?</p>
				<ul>
					{#each listed as p (p.request_id)}
						<li><code>{promptSummary(p)}</code></li>
					{/each}
				</ul>
				<button type="button" class="button primary" disabled={busy} onclick={confirm}>{busy ? 'Allowing…' : `Allow all ${listed.length}`}</button>
				<button type="button" class="button keep" disabled={busy} onclick={cancel}>Cancel</button>
			</div>
		{:else if pending.length > 1}
			<button type="button" class="button start" aria-label={`Allow all ${pending.length} pending prompts for ${title}`} onclick={open}
				>Allow all ({pending.length})</button
			>
		{/if}
		{#if result}
			<p class="result" role="status" data-testid="allow-all-result">{allowAllMessage(result)}</p>
		{/if}
	</div>
{/if}

<style>
	.allowall {
		display: grid;
		gap: 0.3rem;
		min-width: 0;
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem;
	}

	.confirm p,
	.confirm ul {
		margin: 0;
		flex-basis: 100%;
	}

	.confirm ul {
		padding-left: 1.2rem;
		max-height: 12rem;
		overflow: auto;
		overflow-wrap: anywhere;
	}

	.result {
		margin: 0;
		color: var(--ink-dim);
	}

	.button {
		font: inherit;
		padding: 0.3rem 0.7rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
		min-height: 2rem;
	}

	.button:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	@media (max-width: 640px) {
		.button {
			min-height: var(--touch, 44px);
		}
	}
</style>
