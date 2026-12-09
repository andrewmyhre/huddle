<script lang="ts">
	import WorkflowCanvas from '$lib/components/WorkflowCanvas.svelte';
	import type { NameList } from '$lib/components/NamePicker.svelte';
	import WorkflowSteps from '$lib/components/WorkflowSteps.svelte';
	import type { WorkflowDeclaredInput } from '$lib/api/workflows';

	/**
	 * A workflow's steps and links (IMM-3038): the canvas is the default view, and the list editor stays one tap
	 * away as the path with no dragging, for keyboard and screen-reader use.
	 */
	let {
		orgID,
		workflowID,
		canManage = false,
		loadSkills = async () => null,
		loadProfiles = async () => null,
		inputs = []
	}: { orgID: string; workflowID: string; canManage?: boolean; inputs?: WorkflowDeclaredInput[]; loadSkills?: () => Promise<NameList | null>; loadProfiles?: () => Promise<NameList | null> } = $props();

	let view: 'graph' | 'list' = $state('graph');
</script>

<div class="editor">
	<div class="views" role="group" aria-label="Editor view">
		<button type="button" class="glyph" aria-label="Graph" title="Graph" aria-pressed={view === 'graph'} onclick={() => (view = 'graph')}>
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="3.5" cy="8" r="2" fill="none" stroke="currentColor" stroke-width="1.4" /><circle cx="12.5" cy="3.5" r="2" fill="none" stroke="currentColor" stroke-width="1.4" /><circle cx="12.5" cy="12.5" r="2" fill="none" stroke="currentColor" stroke-width="1.4" /><path d="M5.3 7l5.4-2.5M5.3 9l5.4 2.5" stroke="currentColor" stroke-width="1.4" /></svg>
		</button>
		<button type="button" class="glyph" aria-label="List" title="List" aria-pressed={view === 'list'} onclick={() => (view = 'list')}>
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M5 3.5h9M5 8h9M5 12.5h9M1.5 3.5h1M1.5 8h1M1.5 12.5h1" stroke="currentColor" stroke-width="1.4" /></svg>
		</button>
	</div>
	{#if view === 'graph'}
		<WorkflowCanvas {orgID} {workflowID} {canManage} {inputs} {loadSkills} {loadProfiles} />
	{:else}
		<div class="list"><WorkflowSteps {orgID} {workflowID} {canManage} {inputs} {loadSkills} {loadProfiles} /></div>
	{/if}
</div>

<style>
	/* Fills its container, width and height, directly under the Steps heading. */
	.editor {
		display: flex;
		flex-direction: column;
		gap: var(--space-xs, 0.25rem);
		flex: 1;
		min-width: 0;
		min-height: 0;
		width: 100%;
	}
	.list {
		min-width: 0;
		overflow: auto;
	}
	.views {
		display: flex;
		gap: var(--space-xs, 0.25rem);
	}
	/* Small glyphs; the 44px touch target is an invisible hit area on touch screens. */
	.glyph {
		position: relative;
		display: inline-grid;
		place-items: center;
		width: 28px;
		height: 28px;
		padding: 0;
		color: var(--ink);
		background: var(--surface);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		cursor: pointer;
	}
	.glyph[aria-pressed='true'] {
		border-color: var(--ink);
		background: var(--selected);
	}
	@media (pointer: coarse) {
		.glyph::after {
			content: '';
			position: absolute;
			inset: -8px;
		}
	}
</style>
