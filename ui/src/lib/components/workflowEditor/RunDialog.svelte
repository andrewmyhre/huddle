<script lang="ts">
	import { untrack } from 'svelte';
	import type { ProjectWorkflow, WorkflowRunDetail } from '$lib/api/workflowRuns';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import WorkflowRunForm from '$lib/components/WorkflowRunForm.svelte';
	import type { RunnableProject } from '$lib/components/RunWorkflowDialog.svelte';

	/**
	 * IMM-3212: the editor's Run: the project to run in (asked only when more than one may be used, else that one),
	 * then the run form with the workflow's inputs, required ones filled before Start. Start flushes the editor's save
	 * queue first (`flush`: null once saved, else why not), so the run uses the saved workflow.
	 */
	let {
		projects,
		workflow,
		flush,
		onstarted,
		oncancel
	}: {
		projects: readonly RunnableProject[];
		workflow: ProjectWorkflow;
		flush: () => Promise<string | null>;
		onstarted: (project: RunnableProject, run: WorkflowRunDetail) => void;
		oncancel: () => void;
	} = $props();

	const uid = $props.id();
	// The list is fixed while the dialog is open: read once.
	let chosen = $state(untrack(() => projects[0]?.id ?? ''));
	/** The project picked: at once when there is only one. */
	let picked = $state<RunnableProject | null>(untrack(() => (projects.length === 1 ? projects[0] : null)));
</script>

{#if picked}
	{@const project = picked}
	<WorkflowRunForm projectID={project.id} {workflow} canReadMode={project.canReadMode} canChooseMode={project.canChooseMode} requireInputs beforeStart={flush} onstarted={(r) => onstarted(project, r)} {oncancel} />
{:else}
	<ConfirmDialog title="Run {workflow.name}" confirmLabel="Next" busyLabel="Next" danger={false} confirmDisabled={chosen === ''} {oncancel} onconfirm={() => (picked = projects.find((p) => p.id === chosen) ?? null)}>
		<label class="field" for="{uid}-project">
			<span>Project to run it in</span>
			<select id="{uid}-project" value={chosen} onchange={(e) => (chosen = e.currentTarget.value)}>
				{#each projects as p (p.id)}<option value={p.id}>{p.name}</option>{/each}
			</select>
		</label>
	</ConfirmDialog>
{/if}

<style>
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	select {
		min-height: 44px;
		min-width: 0;
	}
</style>
