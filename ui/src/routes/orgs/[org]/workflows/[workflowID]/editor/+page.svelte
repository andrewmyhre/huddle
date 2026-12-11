<script lang="ts">
	import { onDestroy } from 'svelte';
	import { page } from '$app/state';
	import { listOrganizations } from '$lib/api';
	import { workflowErrorText, workflowsRegistry, type Workflow } from '$lib/api/workflows';
	import { workflowStepsRegistry, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
	import { workflowLinksRegistry, type WorkflowLinksRegistry } from '$lib/api/workflowLinks';
	import { workflowGroupsRegistry, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
	import FlowGraph from '$lib/components/workflowEditor/FlowGraph.svelte';
	import { addForEach, addStep, deleteStep, emptyFlow, moveStep, removeForEach, updateRow, updateStep, type Flow } from '$lib/components/workflowEditor/flow';
	import { applyPlan, forgetGone, fromServer, markSaved, planSave, SaveFailed, storedJournal, type Ids, type Saved, type SaveJournal } from '$lib/components/workflowEditor/serverFlow';

	/**
	 * The new workflow editor (IMM-3184), built from scratch a step at a time:
	 * the workflow's title at the top and the graph below it, filling the rest
	 * of the page at full width. It sits outside the organization's tab layout
	 * so nothing else takes the space.
	 *
	 * IMM-3189: it loads the workflow's steps and links and saves edits as they
	 * happen (600ms after the last one, or at once when the window loses focus
	 * or the page is left), with what is happening in the title bar. A workflow
	 * that is not a plain sequence of steps is shown read-only, pointing to the
	 * classic editor. Groups save as server step groups, a parallel one with a
	 * hidden join step (IMM-3190); for-each is not saved yet (IMM-3191).
	 * Named outcomes save as the step's answers, each with its fields (IMM-3197).
	 * A step half way through the two writes that takes is finished from the
	 * save journal when the page is reloaded.
	 */
	type View =
		| { kind: 'loading' }
		| { kind: 'error'; message: string }
		| { kind: 'missing' }
		| { kind: 'ready'; workflow: Workflow; orgRef: string; editable: boolean; groupsFailed?: boolean };

	type SaveStatus = { kind: 'idle' } | { kind: 'saving' } | { kind: 'saved' } | { kind: 'paused'; message: string } | { kind: 'error'; message: string };

	const SAVE_AFTER_MS = 600;

	let view = $state<View>({ kind: 'loading' });
	/** The graph being edited. */
	let flow = $state<Flow>(emptyFlow());
	let status = $state<SaveStatus>({ kind: 'idle' });

	// What the server holds and how editor ids map onto it: plain values, not drawn.
	let saved: Saved = { steps: [], links: [], groups: [] };
	let ids: Ids = { steps: new Map(), fields: new Map(), answers: new Map(), groups: new Map() };
	let api: { steps: WorkflowStepsRegistry; links: WorkflowLinksRegistry; groups: WorkflowGroupsRegistry; journal: SaveJournal } | null = null;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let dirty = false;
	let running = false;
	let again = false;

	async function load(orgRef: string, workflowID: string) {
		view = { kind: 'loading' };
		api = null;
		try {
			const org = (await listOrganizations()).find((o) => o.slug === orgRef || o.id === orgRef);
			if (!org) {
				view = { kind: 'missing' };
				return;
			}
			const stepsApi = workflowStepsRegistry(org.id, workflowID);
			const linksApi = workflowLinksRegistry(org.id, workflowID);
			const groupsApi = workflowGroupsRegistry(org.id, workflowID);
			// IMM-3190: a failed groups read loads read-only, not an error: without the groups a save cannot tell them apart.
			const [workflow, steps, graph, groups] = await Promise.all([
				workflowsRegistry(org.id).get(workflowID),
				stepsApi.list(),
				linksApi.list(),
				groupsApi.list().catch(() => null)
			]);
			const journal = storedJournal(workflowID);
			const loaded = fromServer(steps, graph.links, journal.read());
			// IMM-3197: only entries for steps loaded half way stay; their second write is still to do.
			journal.keep(loaded.resumed);
			const editable = loaded.editable && groups !== null;
			saved = { steps, links: graph.links, groups: groups ?? [] };
			ids = loaded.ids;
			// No steps yet: the placeholder first step, saved once it is edited.
			flow = steps.length === 0 ? emptyFlow() : loaded.flow;
			dirty = false;
			status = { kind: 'idle' };
			if (editable) api = { steps: stepsApi, links: linksApi, groups: groupsApi, journal };
			view = { kind: 'ready', workflow, orgRef, editable, ...(groups === null ? { groupsFailed: true } : {}) };
			if (api && loaded.resumed.length > 0) {
				dirty = true;
				timer = setTimeout(save, SAVE_AFTER_MS);
			}
		} catch (e) {
			view = { kind: 'error', message: workflowErrorText(e, 'read') };
		}
	}

	$effect(() => {
		load(page.params.org ?? '', page.params.workflowID ?? '');
	});

	/** An edit: shown at once, saved a moment later. A read-only flow takes none. */
	function edit(next: Flow) {
		if (!api) return;
		flow = next;
		forgetGone(next, ids);
		dirty = true;
		clearTimeout(timer);
		timer = setTimeout(save, SAVE_AFTER_MS);
	}

	/** Writes what changed since the last save. One save at a time: an edit during it saves again after. */
	async function save() {
		clearTimeout(timer);
		timer = undefined;
		if (!api || !dirty) return;
		if (running) {
			again = true;
			return;
		}
		const plan = planSave($state.snapshot(flow), saved, ids);
		if ('problem' in plan) {
			status = { kind: 'paused', message: plan.problem };
			return;
		}
		dirty = false;
		if (plan.ops.length === 0) {
			if (status.kind !== 'idle') status = { kind: 'saved' };
			return;
		}
		running = true;
		status = { kind: 'saving' };
		try {
			await applyPlan(plan.ops, saved, ids, api.steps, api.links, api.journal, api.groups);
			status = { kind: 'saved' };
		} catch (e) {
			dirty = true;
			status = { kind: 'error', message: e instanceof SaveFailed ? e.message : 'Something went wrong. Please try again.' };
		} finally {
			running = false;
			// Outcomes now saved as answers stay named whatever they are called (IMM-3197).
			flow = markSaved(flow, ids);
		}
		if (again) {
			again = false;
			save();
		}
	}

	/** Leaving the window or the page saves what is waiting at once. */
	function flush() {
		if (timer !== undefined) save();
	}

	function hidden() {
		if (document.visibilityState === 'hidden') flush();
	}

	onDestroy(flush);

	/** Edits not yet on the server: waiting, paused, failed or being written (IMM-3189). */
	function unsaved(): boolean {
		return api !== null && (dirty || running || timer !== undefined);
	}

	/** Leaving with unsaved edits asks first (IMM-3189). */
	function beforeunload(e: BeforeUnloadEvent) {
		if (!unsaved()) return;
		flush();
		e.preventDefault();
		e.returnValue = '';
	}

	const title = $derived(view.kind === 'ready' ? view.workflow.name : 'Workflow');
</script>

<svelte:window onblur={flush} onpagehide={flush} onbeforeunload={beforeunload} />
<svelte:document onvisibilitychange={hidden} />

<svelte:head><title>{title} - Workflow editor</title></svelte:head>

<div class="editor" data-testid="workflow-editor-page">
	<header class="title-bar">
		<h1>{title}</h1>
		{#if view.kind === 'ready' && view.editable}
			<p class="save-status" class:error={status.kind === 'error'} role="status" data-testid="save-status">
				{#if status.kind === 'saving'}Saving…{:else if status.kind === 'saved'}Saved{:else if status.kind === 'paused' || status.kind === 'error'}{status.message}{/if}
				{#if status.kind === 'error'}<button type="button" class="retry" onclick={() => save()}>Retry</button>{/if}
			</p>
		{/if}
	</header>
	{#if view.kind === 'ready' && !view.editable}
		<p class="notice" role="note">
			{#if view.groupsFailed}The workflow's step groups couldn't be read, so it's shown read-only: without them a save can't tell its groups apart. Reload to try again, or
				<a href="/orgs/{view.orgRef}/workflows/{view.workflow.id}">open it in the classic editor.</a>
			{:else}This workflow has parts the new editor can't show yet. <a href="/orgs/{view.orgRef}/workflows/{view.workflow.id}">Open it in the classic editor.</a>{/if}
		</p>
	{/if}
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
				readonly={!view.editable}
				onchange={(id, change) => edit(updateStep(flow, id, change))}
				ondelete={(id) => edit(deleteStep(flow, id))}
				onmove={(id, target) => edit(moveStep(flow, id, target))}
				onadd={() => edit(addStep(flow))}
				onrowchange={(id, change) => edit(updateRow(flow, id, change))}
				onforeach={(stepId, fieldId) => edit(addForEach(flow, stepId, fieldId))}
				onremoveforeach={(id) => edit(removeForEach(flow, id))}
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
		display: flex;
		align-items: baseline;
		gap: 1rem;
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

	.save-status {
		margin: 0 0 0 auto;
		font-size: 0.875rem;
		color: var(--ink-dim);
		white-space: nowrap;
	}

	.retry {
		margin-left: 0.5rem;
	}

	.notice {
		flex: none;
		margin: 0;
		padding: 0.5rem 1rem;
		border-bottom: 1px solid var(--divider);
		background: var(--page);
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
