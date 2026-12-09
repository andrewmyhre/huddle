<script lang="ts">
	import type { NodeProps } from '@xyflow/svelte';
	import WorkflowCard from './WorkflowCard.svelte';
	import type { StepFlowNode } from './workflowCanvasContext';

	/** A join step's card (IMM-3169): no fields, only the Any output. It waits for the branches of the split that led here. */
	let { data }: NodeProps<StepFlowNode> = $props();
</script>

<WorkflowCard {data}>
	{#snippet body()}
		<p class="prompt">Waits for every branch of the split before it, then carries on from Any.</p>
	{/snippet}
</WorkflowCard>
