<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { ApiError } from '$lib/api';
	import { workflowRunErrorText, workflowRunsRegistry, type ProjectWorkflow, type WorkflowRunDetail } from '$lib/api/workflowRuns';
	import { projectWorkflowsHref } from '$lib/routing';
	import WorkflowRunForm from '$lib/components/WorkflowRunForm.svelte';
	import WorkflowRunsList from '$lib/components/WorkflowRunsList.svelte';
	import WorkflowRunView from '$lib/components/WorkflowRunView.svelte';

	/**
	 * A project's Workflows tab (IMM-3036): the organization's workflows with a Run button (for a caller who may run
	 * them), the project's runs, and one run's view when `run` names it. Every refusal is the server's to make.
	 * IMM-3236: `canReadMode` and `canChooseMode` go to the run form's Permission mode choice.
	 */
	let {
		project,
		run = '',
		canRun = false,
		canRead = false,
		canReadMode = false,
		canChooseMode = false
	}: {
		project: { id: string; organization_id: string; slug: string; organization_slug?: string };
		run?: string;
		canRun?: boolean;
		canRead?: boolean;
		canReadMode?: boolean;
		canChooseMode?: boolean;
	} = $props();

	let workflows: ProjectWorkflow[] = $state([]);
	let loadError: string | null = $state(null);
	let loaded = $state(false);
	let running: ProjectWorkflow | null = $state(null);
	let reload = $state(0);

	onMount(async () => {
		if (!canRun) return;
		try {
			workflows = await workflowRunsRegistry(project.id).workflows();
		} catch (e) {
			loadError = e instanceof ApiError && e.status === 403 ? 'You cannot list this project’s workflows.' : workflowRunErrorText(e, 'see');
		} finally {
			loaded = true;
		}
	});

	function started(r: WorkflowRunDetail) {
		running = null;
		reload++;
		void goto(projectWorkflowsHref(project, { run: r.id }));
	}
</script>

<div class="stack">
	{#if !canRead && !canRun}
		<p role="alert">Workflow runs need a Contributor role or above in this project.</p>
	{:else if run}
		<WorkflowRunView projectID={project.id} runID={run} {canRun} back={projectWorkflowsHref(project)} runHref={(id) => projectWorkflowsHref(project, { run: id })} />
	{:else}
		{#if canRun}
			<section class="available" aria-labelledby="run-a-workflow-heading">
				<h2 id="run-a-workflow-heading">Run a workflow</h2>
				{#if loadError}
					<p class="error" role="alert">{loadError}</p>
				{:else if !loaded}
					<p role="status">Loading workflows…</p>
				{:else if workflows.length === 0}
					<p>The organization has no workflows yet.</p>
				{:else}
					<ul aria-label="Workflows">
						{#each workflows as w (w.id)}
							<li>
								<span class="name">{w.name}</span>
								<button type="button" class="button" onclick={() => (running = w)}>Run<span class="sr-only"> {w.name}</span></button>
							</li>
						{/each}
					</ul>
				{/if}
			</section>
		{/if}
		{#if canRead}
			<WorkflowRunsList projectID={project.id} {project} {reload} />
		{/if}
	{/if}
</div>

{#if running}
	<WorkflowRunForm projectID={project.id} workflow={running} {canReadMode} {canChooseMode} onstarted={started} oncancel={() => (running = null)} />
{/if}

<style>
	.stack,
	.available {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	h2,
	p {
		margin: 0;
	}
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	li {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	.name {
		overflow-wrap: anywhere;
		min-width: 0;
	}
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
