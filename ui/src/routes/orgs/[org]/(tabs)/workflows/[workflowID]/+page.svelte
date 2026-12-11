<script lang="ts">
	import { onMount } from 'svelte';
	import { page } from '$app/state';
	import { ApiError, organizationAccess } from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import { organizationHref } from '$lib/routing';
	import { saveFile, workflowErrorText, workflowsRegistry, workflowStepOptions, type Workflow, type WorkflowDeclaredInput } from '$lib/api/workflows';
	import { skillsRegistry } from '$lib/api/skills';
	import { profilesRegistry } from '$lib/api/profiles';
	import WorkflowInputs from '$lib/components/WorkflowInputs.svelte';
	import WorkflowOutputs from '$lib/components/WorkflowOutputs.svelte';
	import WorkflowEditor from '$lib/components/WorkflowEditor.svelte';

	/**
	 * One workflow (IMM-2028, epic IMM-1997). Today it shows the name and the
	 * description and the step editor (IMM-2029) in the "Steps" section below.
	 * The links between steps (IMM-2030) mount in the same section.
	 */
	const ctx = getOrgContext();
	const org = $derived(ctx.org);
	const canRead = $derived(organizationAccess(ctx.me).canReadWorkflows(ctx.org.id));
	const canManage = $derived(organizationAccess(ctx.me).canManageWorkflows(ctx.org.id));
	const globalAdmin = $derived((ctx.me?.roles ?? []).some((r) => r.role === 'Admin' && r.domain === 'global'));
	/**
	 * The names a step's skill picker offers: the organization's skills (for a
	 * person who may read them) and the install's (for the global Admin). A
	 * Workflow Manager holds neither right, so it reads the names-only step
	 * options (IMM-3107), the organization's and the install's together;
	 * a project's own skills resolve at run time.
	 */
	async function loadSkills(): Promise<{ names: string[]; complete: boolean } | null> {
		const tiers = [
			...(organizationAccess(ctx.me).canManageSkills(ctx.org.id) ? [skillsRegistry({ tier: 'organization', id: ctx.org.id })] : []),
			...(globalAdmin ? [skillsRegistry({ tier: 'install' })] : [])
		];
		if (tiers.length === 0 && canManage) return { names: (await workflowStepOptions(ctx.org.id)).skills, complete: true };
		return namesOf(await Promise.allSettled(tiers.map((r) => r.list())), tiers.length === 2);
	}
	/**
	 * The names from the tiers that answered. No tier to ask (a Workflow Manager
	 * may write workflows but not read the lists) is null, "unknown", not empty.
	 * Complete means both the organization and install tiers were asked and
	 * answered; install names apply in every organization, so a partial list
	 * cannot say a name is missing. Every tier failing throws, so the field falls back to text.
	 */
	function namesOf(results: PromiseSettledResult<{ name: string }[]>[], both: boolean): { names: string[]; complete: boolean } | null {
		if (results.length === 0) return null;
		const ok = results.filter((r): r is PromiseFulfilledResult<{ name: string }[]> => r.status === 'fulfilled');
		if (ok.length === 0) throw new Error('lists unavailable');
		return { names: ok.flatMap((r) => r.value.map((x) => x.name)), complete: both && ok.length === results.length };
	}
	/** The names a step's profile picker offers, by the same rule as the skills. */
	async function loadProfiles(): Promise<{ names: string[]; complete: boolean } | null> {
		const tiers = [
			...(organizationAccess(ctx.me).canManageProfiles(ctx.org.id) ? [profilesRegistry({ tier: 'organization', id: ctx.org.id })] : []),
			...(globalAdmin ? [profilesRegistry({ tier: 'install' })] : [])
		];
		if (tiers.length === 0 && canManage) return { names: (await workflowStepOptions(ctx.org.id)).profiles, complete: true };
		return namesOf(await Promise.allSettled(tiers.map((r) => r.list())), tiers.length === 2);
	}
	const back = $derived(`${organizationHref(org)}/workflows`);

	/** Export (IMM-3083): the workflow as YAML, saved under the filename the server gives. Readers may export. */
	let exporting = $state(false);
	let exportError: string | null = $state(null);
	async function exportYaml() {
		if (view.kind !== 'ready') return;
		const workflow = view.workflow;
		exporting = true;
		exportError = null;
		try {
			const { filename, file } = await workflowsRegistry(org.id).exportYaml(workflow.id);
			saveFile(file, filename);
		} catch (e) {
			exportError = workflowErrorText(e, 'read');
		} finally {
			exporting = false;
		}
	}

	type View = { kind: 'loading' } | { kind: 'missing' } | { kind: 'error'; message: string } | { kind: 'ready'; workflow: Workflow };
	let view: View = $state({ kind: 'loading' });
	/** The inputs as last saved on this page, so the prompt suggestions follow an edit without a reload. */
	let savedInputs: WorkflowDeclaredInput[] | null = $state(null);

	onMount(async () => {
		if (!canRead) return;
		try {
			view = { kind: 'ready', workflow: await workflowsRegistry(org.id).get(page.params.workflowID ?? '') };
		} catch (e) {
			view =
				e instanceof ApiError && (e.status === 404 || e.status === 422)
					? { kind: 'missing' }
					: { kind: 'error', message: 'Could not load the workflow. Please try again.' };
		}
	});
</script>

{#if !canRead}
	<p role="alert">Seeing an organization’s workflows needs a Workflow Manager, Organization Manager, Organization Admin or Owner.</p>
{:else if view.kind === 'loading'}
	<p role="status">Loading workflow…</p>
{:else if view.kind === 'error'}
	<p class="error" role="alert">{view.message}</p>
{:else if view.kind === 'missing'}
	<div class="stack">
		<h2>Not found</h2>
		<p>There is no such workflow in this organization.</p>
		<p><a class="back" href={back}>Back to workflows</a></p>
	</div>
{:else}
	<div class="stack">
		<p><a class="back" href={back}>Back to workflows</a></p>
		<h2>{view.workflow.name}</h2>
		{#if view.workflow.description}<p class="description">{view.workflow.description}</p>{/if}
		<div class="toolbar">
			<button type="button" class="button" disabled={exporting} onclick={exportYaml}>
				{exporting ? 'Exporting…' : 'Export YAML'}
			</button>
			<!-- The new editor (IMM-3184), a preview: it does not load or save the steps yet. -->
			<a class="button" href="{organizationHref(org)}/workflows/{view.workflow.id}/editor" data-testid="open-new-editor">Try the new editor (preview)</a>
		</div>
		{#if exportError}<p class="error" role="alert">{exportError}</p>{/if}

		<WorkflowInputs orgID={org.id} workflowID={view.workflow.id} inputs={view.workflow.inputs ?? []} {canManage} onsaved={(saved) => (savedInputs = saved)} />

		<WorkflowOutputs orgID={org.id} workflowID={view.workflow.id} outputs={view.workflow.outputs ?? []} {canManage} />

		<section class="steps" aria-labelledby="workflow-steps-heading" data-slot="workflow-steps">
			<h3 id="workflow-steps-heading">Steps</h3>
			<WorkflowEditor orgID={org.id} workflowID={view.workflow.id} {canManage} inputs={savedInputs ?? view.workflow.inputs ?? []} {loadSkills} {loadProfiles} />
		</section>
	</div>
{/if}

<style>
	.stack {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	h2,
	h3,
	p {
		margin: 0;
	}

	.description {
		overflow-wrap: anywhere;
	}

	.error {
		color: var(--tone-red);
	}

	.toolbar {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
	}

	.toolbar :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.back {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}

	/* The editor fills the section: it takes the page's height below the heading, not a fixed box. */
	.steps {
		display: flex;
		flex-direction: column;
		min-height: max(480px, calc(100dvh - 14rem));
		gap: var(--space-xs, 0.25rem);
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) dashed var(--border);
		border-radius: var(--radius-xs);
	}
</style>
