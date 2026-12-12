<script lang="ts" module>
	/**
	 * A project the viewer may run workflows in: what the dialog and the run's page link need. IMM-3236: `canReadMode`
	 * (PermissionRules: Read) and `canChooseMode` (PermissionRules: Create) feed the run form's Permission mode choice.
	 */
	export type RunnableProject = { id: string; name: string; slug: string; organization_slug?: string; canReadMode?: boolean; canChooseMode?: boolean };
</script>

<script lang="ts">
	import { ApiError } from '$lib/api';
	import { workflowRunErrorText, workflowRunsRegistry, type ProjectWorkflow } from '$lib/api/workflowRuns';
	import ModalDialog from '$lib/components/sessions/ModalDialog.svelte';

	/**
	 * Run workflow from the sessions page (IMM-3172): a project (asked only when the viewer may run workflows in
	 * more than one; the page's project filter is the default), then that project's workflows. Picking one hands it to
	 * the page, which opens the same run form the project's Workflows tab uses. The API decides every refusal.
	 */
	let {
		open = $bindable(false),
		opener,
		projects,
		initialProject = '',
		onpick
	}: {
		open: boolean;
		opener?: HTMLElement | null;
		projects: readonly RunnableProject[];
		/** The project id to start on (the page's project filter), when it is one of `projects`. */
		initialProject?: string;
		onpick: (project: RunnableProject, workflow: ProjectWorkflow) => void;
	} = $props();

	const uid = $props.id();
	let chosen = $state('');
	const project = $derived(projects.find((p) => p.id === chosen) ?? projects.find((p) => p.id === initialProject) ?? projects[0]);

	let workflows: ProjectWorkflow[] = $state([]);
	let error: string | null = $state(null);
	let loading = $state(false);

	// Each opening starts on the page's current project filter, not on an earlier pick.
	$effect(() => {
		if (open) chosen = '';
	});

	// Read the workflows each time the dialog opens or the project changes.
	$effect(() => {
		const id = open ? project?.id : undefined;
		if (!id) return;
		let live = true;
		loading = true;
		error = null;
		workflowRunsRegistry(id)
			.workflows()
			.then((w) => live && (workflows = w))
			.catch((e) => {
				if (!live) return;
				workflows = [];
				error = e instanceof ApiError && e.status === 403 ? 'You cannot list this project’s workflows.' : workflowRunErrorText(e, 'see');
			})
			.finally(() => live && (loading = false));
		return () => (live = false);
	});
</script>

<ModalDialog bind:open {opener} title="Run workflow" titleID="{uid}-title" testid="run-workflow-backdrop">
	{#if projects.length > 1}
		<label class="field">
			<span>Project</span>
			<select value={project?.id} onchange={(e) => (chosen = e.currentTarget.value)}>
				{#each projects as p (p.id)}<option value={p.id}>{p.name}</option>{/each}
			</select>
		</label>
	{/if}
	{#if error}
		<p class="error" role="alert">{error}</p>
	{:else if loading}
		<p role="status">Loading workflows…</p>
	{:else if workflows.length === 0}
		<p>No workflows for this project.</p>
	{:else}
		<ul aria-label="Workflows">
			{#each workflows as w (w.id)}
				<li>
					<button type="button" class="button" onclick={() => project && onpick(project, w)}>{w.name}</button>
				</li>
			{/each}
		</ul>
	{/if}
</ModalDialog>

<style>
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		margin-bottom: var(--space-s, 0.5rem);
	}
	select,
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	.button {
		width: 100%;
		text-align: left;
		overflow-wrap: anywhere;
	}
	p {
		margin: 0;
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
</style>
