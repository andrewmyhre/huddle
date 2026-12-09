<script lang="ts">
	import type { NodeProps } from '@xyflow/svelte';
	import WorkflowCard from './WorkflowCard.svelte';
	import { getCanvasContext, type StepFlowNode } from './workflowCanvasContext';

	/** A prompt step's card (IMM-3168): the frame (`WorkflowCard`) with the prompt preview and its edit button. */
	let { data }: NodeProps<StepFlowNode> = $props();
	const ctx = getCanvasContext();
	const s = $derived(data.step);
	const preview = $derived((s.prompt ?? '').trim());
</script>

<WorkflowCard {data}>
	{#snippet body()}
		<p class="prompt" title={preview}>{preview || 'No prompt yet.'}</p>
		{#if ctx.canManage}
			<div class="actions">
				<button type="button" class="chip nodrag nopan" onclick={() => ctx.openPrompt(s)}>Edit prompt<span class="sr-only"> of {s.name}</span></button>
			</div>
		{/if}
	{/snippet}
</WorkflowCard>
