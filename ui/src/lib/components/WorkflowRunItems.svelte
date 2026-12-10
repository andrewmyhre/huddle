<script lang="ts">
	import { itemsProgress, type ItemsView } from '$lib/workflowRunState';

	/** A for-each execution's items (IMM-3181): the progress line, then each item's status and a link to its run. A skipped item never started a run, so it has no link. */
	let { items, name, runHref }: { items: ItemsView; name: string; runHref: (runID: string) => string } = $props();
</script>

<details class="items" data-testid="item-runs">
	<summary>{itemsProgress(items)}<span class="sr-only"> for {name}</span></summary>
	<ol aria-label="Items of {name}">
		{#each items.list as it (it.index)}
			<li data-item-status={it.status}>
				Item {it.index + 1}: {it.status}
				{#if it.runID}<a href={runHref(it.runID)}>Open run<span class="sr-only">{' of item '}{it.index + 1}</span></a>{/if}
			</li>
		{/each}
	</ol>
</details>

<style>
	summary {
		display: flex;
		align-items: center;
		min-height: 44px;
	}
	ol {
		margin: 0;
		padding-left: 1.25rem;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	a {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		margin-left: var(--space-s, 0.5rem);
	}
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
