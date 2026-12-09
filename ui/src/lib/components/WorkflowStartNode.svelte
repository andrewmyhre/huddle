<script lang="ts">
	import { Handle, Position, type NodeProps } from '@xyflow/svelte';
	import { START_HANDLE, START_ID } from '$lib/workflowCanvas';
	import { getCanvasContext, type StartFlowNode } from './workflowCanvasContext';

	/**
	 * The implicit Start node (IMM-3042): one output, linked to the first step, no row in the database. Its body moves
	 * it (the output handle does not: Svelte Flow keeps a handle's drag for the link). A reader sees it and cannot
	 * drag it or link from it.
	 */
	let _: NodeProps<StartFlowNode> = $props();
	const ctx = getCanvasContext();
</script>

<div class="start" data-start>
	<span class="start-body">Start</span>
	<Handle type="source" position={Position.Right} id={START_HANDLE} isConnectable={ctx.canManage} class="wf-handle" aria-label={ctx.canManage ? 'Output of Start' : undefined} data-node="out" data-step={START_ID} data-answer="start" tabindex={ctx.canManage ? 0 : -1} />
</div>

<style>
	.start {
		position: relative;
		display: grid;
		place-items: center;
		width: 100%;
		height: 100%;
		box-sizing: border-box;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		font-weight: var(--font-semibold);
	}
	.start-body {
		display: grid;
		place-items: center;
		width: 100%;
		height: 100%;
	}
</style>
