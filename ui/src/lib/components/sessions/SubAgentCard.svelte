<script lang="ts">
	import type { Snippet } from 'svelte';
	import type { SubAgentResult } from '$lib/subagentMessage';

	/**
	 * A finished background sub-agent's result (IMM-3098): its own compact card, never a person's message. The reply is
	 * collapsed until asked for; the title opens the child (its agent tab).
	 */
	let {
		result,
		onopenchild,
		meta
	}: {
		result: SubAgentResult;
		onopenchild?: (id: string) => void;
		/** The message's own clock, turn badge and line actions, which the stream renders (a queued result shows as queued). */
		meta?: Snippet;
	} = $props();

	let open = $state(false);
	const outcome = $derived(result.outcome ? ` (${result.outcome})` : '');
</script>

<div class="card" data-testid="subagent-card" data-outcome={result.outcome || undefined}>
	<div class="head">
		{#if meta}{@render meta()}{/if}
		<span class="label">Sub-agent finished:</span>
		{#if onopenchild}
			<button type="button" class="link" aria-label={`Open ${result.title}`} onclick={() => onopenchild(result.childID)}>{result.title}</button>
		{:else}
			<span class="title">{result.title}</span>
		{/if}
		<span class="outcome">{outcome.trim()}</span>
		{#if result.reply}
			<button type="button" class="more" aria-expanded={open} aria-label={open ? `Hide reply of ${result.title}` : `Show reply of ${result.title}`} onclick={() => (open = !open)}>{open ? 'Hide reply' : 'Show reply'}</button>
		{/if}
	</div>
	{#if open && result.reply}
		<pre class="reply">{result.reply}</pre>
	{/if}
</div>

<style>
	.card {
		margin: 0.25rem 0;
		padding: 0.4rem 0.6rem;
		border: var(--edge-control, 1px) solid var(--border);
		border-radius: 0.35rem;
		font-size: var(--text-s, 0.85rem);
		min-width: 0;
	}
	.card[data-outcome='failed'] .outcome {
		color: var(--red);
	}
	.head {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.4rem;
	}
	.label {
		color: var(--ink-dim);
	}
	.link,
	.more {
		font: inherit;
		background: none;
		border: 0;
		padding: 0;
		color: var(--tone-blue);
		cursor: pointer;
		text-decoration: underline;
	}
	.more {
		margin-left: auto;
	}
	.reply {
		margin: 0.4rem 0 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		font: inherit;
	}
	@media (max-width: 640px) {
		.link,
		.more {
			min-height: var(--touch, 44px);
		}
	}
</style>
