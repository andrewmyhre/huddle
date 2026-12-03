<script lang="ts">
	import type { MessageExtras } from '$lib/messageExtras';

	/** A message's structured reply, and the temperature and schema it was sent with (IMM-2403). Plain text only, never markdown or HTML. */
	let { extras }: { extras: MessageExtras } = $props();
</script>

{#if extras.structured !== undefined}
	<div class="label">Structured reply</div>
	<pre class="block structured" aria-label="Structured reply">{extras.structured}</pre>
{/if}
{#if extras.temperature !== undefined || extras.schema !== undefined}
	<div class="sent dim">
		{#if extras.temperature !== undefined}<span>temperature {extras.temperature}</span>{/if}
		{#if extras.schema !== undefined}
			<details>
				<summary>output schema</summary>
				<pre class="block">{extras.schema}</pre>
			</details>
		{/if}
	</div>
{/if}

<style>
	.label {
		font-size: var(--text-s, 0.85rem);
		font-weight: 600;
		margin-top: 0.25rem;
	}

	.block {
		margin: 0.25rem 0;
		padding: 0.4rem 0.5rem;
		border: var(--edge-width) solid var(--divider);
		box-shadow: var(--shadow-card);
		border-radius: 0.35rem;
		overflow-x: auto;
		white-space: pre-wrap;
		font-size: var(--text-s, 0.85rem);
	}

	.sent {
		display: flex;
		flex-wrap: wrap;
		gap: 0.75rem;
		align-items: baseline;
		font-size: var(--text-s, 0.85rem);
		opacity: 0.8;
	}

	.dim {
		color: var(--ink-dim);
	}
</style>
