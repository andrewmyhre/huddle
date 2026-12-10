<script lang="ts">
	import type { FlowNode } from './flow';

	/**
	 * The new editor's graph (IMM-3184). Nodes place themselves: the flow is a
	 * centred column in order, joined by connectors, so nothing is dragged and
	 * everything lines up. Branches will nest as columns side by side.
	 */
	let { nodes }: { nodes: FlowNode[] } = $props();
</script>

<ol class="flow" aria-label="Workflow steps">
	{#each nodes as node (node.id)}
		<li class="item" data-kind={node.kind} data-testid="flow-node">
			<div class="node {node.kind}">
				<span class="label">{node.label}</span>
				{#if node.hint}<span class="hint">{node.hint}</span>{/if}
			</div>
		</li>
	{/each}
</ol>

<style>
	.flow {
		--node-w: 16rem;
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
		border-left: 2px solid var(--divider);
		transform: translateX(-1px);
	}

	.item + .item::after {
		content: '';
		position: absolute;
		left: 50%;
		top: -6px;
		border: 5px solid transparent;
		border-top-color: var(--divider);
		transform: translateX(-5px);
	}

	.node {
		display: grid;
		gap: 0.15rem;
		box-sizing: border-box;
		width: var(--node-w);
		padding: 0.75rem 1rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		text-align: center;
	}

	.start {
		width: auto;
		min-width: 6rem;
		padding: 0.5rem 1.25rem;
		border-radius: 999px;
		font-weight: var(--font-semibold);
	}

	.placeholder {
		border-style: dashed;
		background: transparent;
	}

	.placeholder .label {
		font-weight: var(--font-semibold);
	}

	.hint {
		font-size: var(--text-s);
		opacity: 0.7;
	}
</style>
