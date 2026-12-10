<script lang="ts">
	import type { NodeProps } from '@xyflow/svelte';
	import WorkflowCard from './WorkflowCard.svelte';
	import { getCanvasContext, type StepFlowNode } from './workflowCanvasContext';

	/** An approval step's card (IMM-3179): the message a person reads when the run waits here, and the button for the gate's message, shown outputs and fields. Its answers are the card's outputs, like a prompt step's. */
	let { data }: NodeProps<StepFlowNode> = $props();
	const ctx = getCanvasContext();
	const s = $derived(data.step);
	const message = $derived((s.prompt ?? '').trim());
</script>

<WorkflowCard {data}>
	{#snippet body()}
		<p class="prompt" title={message}>{message || 'No message yet.'}</p>
		{#if ctx.canManage}
			<div class="actions">
				<button type="button" class="chip nodrag nopan" onclick={() => ctx.openPrompt(s)}>Edit gate<span class="sr-only"> {s.name}</span></button>
			</div>
		{/if}
	{/snippet}
</WorkflowCard>
