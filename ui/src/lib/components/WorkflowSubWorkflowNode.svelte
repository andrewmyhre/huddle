<script lang="ts">
	import type { NodeProps } from '@xyflow/svelte';
	import WorkflowCard from './WorkflowCard.svelte';
	import { getCanvasContext, type StepFlowNode } from './workflowCanvasContext';
	import { callSummary } from '$lib/workflowKinds';

	/** A sub-workflow step's card (IMM-3169): which workflow it runs, and the button for its target and input mapping. Declared answers match the called run's final answer. */
	let { data }: NodeProps<StepFlowNode> = $props();
	const ctx = getCanvasContext();
	const s = $derived(data.step);
	const summary = $derived(callSummary(s, data.callee));
</script>

<WorkflowCard {data}>
	{#snippet body()}
		<p class="prompt" title={summary}>{summary}</p>
		{#if ctx.canManage}
			<div class="actions">
				<button type="button" class="chip nodrag nopan" onclick={() => ctx.openDetails(s)}>Edit workflow<span class="sr-only"> of {s.name}</span></button>
			</div>
		{/if}
	{/snippet}
</WorkflowCard>
