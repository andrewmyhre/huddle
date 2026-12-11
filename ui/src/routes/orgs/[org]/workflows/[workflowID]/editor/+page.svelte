<script lang="ts">
	import { page } from '$app/state';
	import { listOrganizations } from '$lib/api';
	import { workflowErrorText, workflowsRegistry, type Workflow } from '$lib/api/workflows';
	import FlowGraph from '$lib/components/workflowEditor/FlowGraph.svelte';
	import { addForEach, addStep, deleteStep, emptyFlow, moveStep, removeForEach, updateRow, updateStep, type Flow } from '$lib/components/workflowEditor/flow';

	/**
	 * The new workflow editor (IMM-3184), built from scratch a step at a time.
	 * For now: the workflow's title at the top and the graph below it, filling
	 * the rest of the page at full width: the Start node and a placeholder first
	 * step, placed and aligned automatically, edited in place, grouped by
	 * dragging one step beside another (not saved yet). It sits outside the
	 * organization's tab layout so nothing else takes the space.
	 */
	type View =
		| { kind: 'loading' }
		| { kind: 'error'; message: string }
		| { kind: 'missing' }
		| { kind: 'ready'; workflow: Workflow };

	let view = $state<View>({ kind: 'loading' });
	/** The graph being edited. Nothing is saved yet: edits live in the page until the editor learns to save. */
	let flow = $state<Flow>(emptyFlow());

	async function load(orgRef: string, workflowID: string) {
		view = { kind: 'loading' };
		try {
			const org = (await listOrganizations()).find((o) => o.slug === orgRef || o.id === orgRef);
			if (!org) {
				view = { kind: 'missing' };
				return;
			}
			view = { kind: 'ready', workflow: await workflowsRegistry(org.id).get(workflowID) };
		} catch (e) {
			view = { kind: 'error', message: workflowErrorText(e, 'read') };
		}
	}

	$effect(() => {
		load(page.params.org ?? '', page.params.workflowID ?? '');
	});

	const title = $derived(view.kind === 'ready' ? view.workflow.name : 'Workflow');
</script>

<svelte:head><title>{title} - Workflow editor</title></svelte:head>

<div class="editor" data-testid="workflow-editor-page">
	<header class="title-bar">
		<h1>{title}</h1>
	</header>
	<div class="graph-area" data-testid="workflow-graph" role="region" aria-label="Workflow graph">
		{#if view.kind === 'loading'}
			<p class="status" role="status">Loading workflow…</p>
		{:else if view.kind === 'error'}
			<p class="status error" role="alert">{view.message}</p>
		{:else if view.kind === 'missing'}
			<p class="status">There is no such organization, or you are not in it.</p>
		{:else}
			<FlowGraph
				{flow}
				onchange={(id, change) => (flow = updateStep(flow, id, change))}
				ondelete={(id) => (flow = deleteStep(flow, id))}
				onmove={(id, target) => (flow = moveStep(flow, id, target))}
				onadd={() => (flow = addStep(flow))}
				onrowchange={(id, change) => (flow = updateRow(flow, id, change))}
				onforeach={(stepId, fieldId) => (flow = addForEach(flow, stepId, fieldId))}
				onremoveforeach={(id) => (flow = removeForEach(flow, id))}
			/>
		{/if}
	</div>
</div>

<style>
	/* Fill the shell's main pane: take back the page padding and use the full viewport height. */
	.editor {
		display: flex;
		flex-direction: column;
		/* Below the phone menu bar the page has the viewport less the bar; elsewhere --menu-bar is unset. */
		height: calc(100dvh - var(--menu-bar, 0px));
		margin: calc(-1 * var(--content-pad-y, 0px)) calc(-1 * var(--content-pad-x, 0px));
		min-width: 0;
	}

	.title-bar {
		flex: none;
		padding: 0.75rem 1rem;
		border-bottom: 1px solid var(--divider);
		background: var(--page);
	}

	h1 {
		margin: 0;
		font-size: 1.25rem;
		overflow-wrap: anywhere;
	}

	.graph-area {
		position: relative;
		flex: 1 1 auto;
		width: 100%;
		min-height: 0;
		overflow: auto;
		background: var(--page);
	}

	.status {
		margin: 0;
		padding: 1rem;
	}

	.error {
		color: var(--tone-red);
	}
</style>
