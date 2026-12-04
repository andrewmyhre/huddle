<script lang="ts">
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { workflowRunErrorText, workflowRunsRegistry, type WorkflowRunDetail } from '$lib/api/workflowRuns';
	import type { Workflow } from '$lib/api/workflows';

	/**
	 * The form that starts a run (IMM-3036): a field for each input the workflow declares, required ones marked.
	 * Start calls the API; a refusal (422: a missing input, or the warning that stops the workflow) stays in the
	 * form in the server's words so the person can fix it or give up.
	 */
	let {
		projectID,
		workflow,
		onstarted,
		oncancel
	}: { projectID: string; workflow: Workflow; onstarted: (run: WorkflowRunDetail) => void; oncancel: () => void } = $props();

	const declared = $derived(workflow.inputs ?? []);
	let values: Record<string, string> = $state({});
	let busy = $state(false);
	let error: string | null = $state(null);

	async function start() {
		busy = true;
		error = null;
		try {
			// A blank optional input is left out, as a person who skipped it.
			const given: Record<string, string> = {};
			for (const i of declared) if ((values[i.name] ?? '') !== '') given[i.name] = values[i.name];
			onstarted(await workflowRunsRegistry(projectID).start(workflow.id, given));
		} catch (e) {
			error = workflowRunErrorText(e, 'start');
		} finally {
			busy = false;
		}
	}
</script>

<ConfirmDialog title="Run {workflow.name}" confirmLabel="Start run" busyLabel="Starting…" danger={false} {busy} {oncancel} onconfirm={start}>
	{#if declared.length === 0}<p>This workflow takes no inputs.</p>{/if}
	{#each declared as i (i.name)}
		<label class="field">
			<span>{i.label}{#if i.required}<span class="req"> (required)</span>{/if}</span>
			<input type="text" bind:value={values[i.name]} required={i.required} aria-required={i.required} aria-describedby={i.description ? `run-input-${i.name}` : undefined} />
			{#if i.description}<small id="run-input-{i.name}">{i.description}</small>{/if}
		</label>
	{/each}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</ConfirmDialog>

<style>
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		margin-bottom: var(--space-s, 0.5rem);
	}
	.field input {
		min-height: 44px;
		min-width: 0;
	}
	.req,
	small {
		color: var(--ink-dim);
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
</style>
