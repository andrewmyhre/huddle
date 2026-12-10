<script lang="ts">
	import StepCard from './StepCard.svelte';
	import type { FlowNode } from './flow';

	/**
	 * The new editor's graph (IMM-3184). Nodes place themselves: the flow is a
	 * centred column in order, joined by connectors, so nothing is dragged and
	 * everything lines up. Branches will nest as columns side by side.
	 */
	let {
		nodes,
		onchange,
		ondelete
	}: {
		nodes: FlowNode[];
		onchange: (id: string, change: { title?: string; prompt?: string }) => void;
		ondelete: (id: string) => void;
	} = $props();
</script>

<ol class="flow" aria-label="Workflow steps">
	{#each nodes as node (node.id)}
		<li class="item" data-kind={node.kind} data-testid="flow-node">
			{#if node.kind === 'start'}
				<div class="start">Start</div>
			{:else}
				<StepCard step={node} onchange={(c) => onchange(node.id, c)} ondelete={() => ondelete(node.id)} />
			{/if}
		</li>
	{/each}
</ol>

<style>
	.flow {
		--node-w: 18rem;
		--gap: 2.5rem;
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: var(--gap);
		margin: 0;
		padding: 2.5rem 1rem;
		list-style: none;
	}

	.item {
		position: relative;
		display: flex;
		justify-content: center;
	}

	/* The connector: a line from the node above to this one, ending in an arrowhead. */
	.item + .item::before {
		content: '';
		position: absolute;
		left: 50%;
		bottom: 100%;
		height: var(--gap);
		border-left: 2px solid var(--border);
		transform: translateX(-1px);
	}

	.item + .item::after {
		content: '';
		position: absolute;
		left: 50%;
		top: -6px;
		border: 5px solid transparent;
		border-top-color: var(--border);
		transform: translateX(-5px);
	}

	.start {
		box-sizing: border-box;
		min-width: 6rem;
		padding: 0.5rem 1.25rem;
		border: 1px solid var(--divider);
		border-radius: 999px;
		background: var(--surface);
		color: var(--ink);
		font-weight: var(--font-semibold);
		text-align: center;
	}
</style>
