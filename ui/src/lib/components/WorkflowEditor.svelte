<script lang="ts">
	import WorkflowCanvas from '$lib/components/WorkflowCanvas.svelte';
	import WorkflowSteps from '$lib/components/WorkflowSteps.svelte';

	/**
	 * A workflow's steps and links (IMM-3038): the canvas is the default view, and the list editor stays one tap
	 * away as the path with no dragging, for keyboard and screen-reader use.
	 */
	let {
		orgID,
		workflowID,
		canManage = false,
		loadSkills = async () => []
	}: { orgID: string; workflowID: string; canManage?: boolean; loadSkills?: () => Promise<string[]> } = $props();

	let view: 'canvas' | 'list' = $state('canvas');
</script>

<div class="editor">
	<div class="views" role="group" aria-label="Editor view">
		<button type="button" class="button" aria-pressed={view === 'canvas'} onclick={() => (view = 'canvas')}>Canvas</button>
		<button type="button" class="button" aria-pressed={view === 'list'} onclick={() => (view = 'list')}>List</button>
	</div>
	{#if view === 'canvas'}
		<WorkflowCanvas {orgID} {workflowID} {canManage} {loadSkills} />
	{:else}
		<WorkflowSteps {orgID} {workflowID} {canManage} {loadSkills} />
	{/if}
</div>

<style>
	.editor {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	.views {
		display: flex;
		gap: var(--space-xs, 0.25rem);
	}
	.views :global(.button) {
		min-height: 44px;
		min-width: 44px;
	}
	.views :global(.button[aria-pressed='true']) {
		font-weight: var(--font-semibold);
		border-color: var(--ink);
	}
</style>
