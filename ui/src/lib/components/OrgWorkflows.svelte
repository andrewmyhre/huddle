<script lang="ts">
	import { onMount, tick } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { workflowsRegistry, workflowErrorText, WORKFLOW_YAML_MAX_BYTES, type Workflow } from '$lib/api/workflows';
	import { ApiError, problemText, type Problem } from '$lib/api';
	import { goto } from '$app/navigation';

	/**
	 * An organization's workflows (IMM-2028, epic IMM-1997): the list, and for
	 * whoever may write, add, rename, re-describe and delete. A workflow is a
	 * name and a description here; its steps and links are edited on the
	 * workflow's own page (IMM-2029, IMM-2030), which each name links to.
	 *
	 * Reading is Workflows: Read and the controls show only with `canManage`
	 * (Workflows: Create, Patch and Delete). /me only decides what to show: the
	 * API decides, so a 403, a 409 (name taken) and a 422 are shown as it words
	 * them.
	 *
	 * Import (IMM-3083) picks a .yaml or .yml file and creates a new workflow
	 * from it, then opens that workflow. A file over 1 MiB is refused in the
	 * browser before it is sent; a 400 lists each problem with its path.
	 */
	let {
		orgID,
		hrefFor,
		canManage = false
	}: {
		orgID: string;
		/** The UI path of one workflow's own page. */
		hrefFor: (workflowID: string) => string;
		canManage?: boolean;
	} = $props();

	const reg = $derived(workflowsRegistry(orgID));

	let workflows: Workflow[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);
	let confirm: Workflow | null = $state(null);

	// Import (IMM-3083): the file input is hidden behind the Import button.
	let fileEl: HTMLInputElement | undefined = $state();
	let importing = $state(false);
	let importError: string | null = $state(null);
	let importProblems: { location: string; message: string }[] = $state([]);

	// null: the form is closed; id null: a new workflow.
	let form: { id: string | null } | null = $state(null);
	let name = $state('');
	let description = $state('');
	let formError: string | null = $state(null);
	let formEl: HTMLFormElement | undefined = $state();

	async function load() {
		loading = true;
		listError = null;
		try {
			workflows = await reg.list();
		} catch (e) {
			workflows = [];
			listError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this organization’s workflows.'
					: 'Could not load the workflows. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	function clearMessages() {
		actionError = null;
		notice = null;
	}

	async function open(w: Workflow | null) {
		clearMessages();
		formError = null;
		name = w?.name ?? '';
		description = w?.description ?? '';
		form = { id: w?.id ?? null };
		await tick();
		formEl?.scrollIntoView?.({ block: 'nearest' });
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!form) return;
		clearMessages();
		formError = null;
		if (name.trim() === '') {
			formError = 'Give the workflow a name.';
			return;
		}
		const id = form.id;
		busy = true;
		try {
			const saved = id === null ? await reg.create({ name: name.trim(), description }) : await reg.patch(id, { name: name.trim(), description });
			form = null;
			notice = id === null ? `${saved.name} added.` : `${saved.name} saved.`;
			await load();
		} catch (e) {
			formError = workflowErrorText(e, id === null ? 'add' : 'change');
			if (e instanceof ApiError && e.status === 404) {
				form = null;
				await load();
			}
		} finally {
			busy = false;
		}
	}

	/** The per-field problems of a 400 (ErrorModel.errors), as location and message. */
	function problemsOf(problem: Problem | undefined): { location: string; message: string }[] {
		return ((problem?.errors ?? []) as { location?: string; message?: string }[]).map((x) => ({
			location: x.location ?? 'body',
			message: x.message ?? 'is not valid'
		}));
	}

	async function importFile(event: Event) {
		const input = event.currentTarget as HTMLInputElement;
		const file = input.files?.[0];
		// Clear the choice, so picking the same file again still fires a change.
		input.value = '';
		clearMessages();
		importProblems = [];
		if (!file) return;
		if (!/\.ya?ml$/i.test(file.name)) {
			importError = 'Choose a .yaml or .yml file.';
			return;
		}
		if (file.size > WORKFLOW_YAML_MAX_BYTES) {
			importError = `${file.name} is over 1 MiB, so it was not sent. A workflow file is at most 1 MiB.`;
			return;
		}
		importing = true;
		try {
			const saved = await reg.importYaml(await file.text());
			await goto(hrefFor(saved.id));
		} catch (e) {
			if (e instanceof ApiError && e.status === 400) {
				importProblems = problemsOf(e.problem);
				const n = importProblems.length;
				importError =
					n > 0
						? `${file.name} was not imported: ${n} ${n === 1 ? 'problem' : 'problems'} found. Nothing was written.`
						: problemText(e.problem) || `${file.name} was not imported. Nothing was written.`;
			} else {
				importError = workflowErrorText(e, 'add');
			}
		} finally {
			importing = false;
		}
	}

	async function remove(w: Workflow) {
		busy = true;
		clearMessages();
		try {
			await reg.remove(w.id);
			confirm = null;
			if (form?.id === w.id) form = null;
			notice = `${w.name} deleted.`;
			await load();
		} catch (e) {
			confirm = null;
			actionError = workflowErrorText(e, 'delete');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}
</script>

<section class="workflows" aria-labelledby="workflows-heading">
	<h2 id="workflows-heading">Workflows</h2>
	<p class="lede">
		A workflow is a graph of steps that sends one prompt each and branches on the answers. Workflows belong to the organization; its
		projects run them. Open a workflow to build its steps.
	</p>

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading workflows…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if workflows.length === 0}
		<p class="empty">No workflows yet.</p>
	{:else}
		<ul class="list" aria-label="Workflows">
			{#each workflows as w (w.id)}
				<li class="row">
					<div class="row-head">
						<a class="name" href={hrefFor(w.id)}>{w.name}</a>
					</div>
					{#if w.description}<p class="description">{w.description}</p>{/if}
					{#if canManage}
						<div class="row-actions">
							<button type="button" class="button" disabled={busy} onclick={() => open(w)}>
								Edit<span class="sr-only"> {w.name}</span>
							</button>
							<button type="button" class="button danger" disabled={busy} onclick={() => ((confirm = w), clearMessages())}>
								Delete<span class="sr-only"> {w.name}</span>
							</button>
						</div>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if confirm}
		<!-- A fixed dialog over the page, so it is on screen wherever the button that opened it sits (IMM-2803). -->
		<ConfirmDialog
			title="Delete {confirm.name}?"
			confirmLabel="Delete"
			busyLabel="Deleting…"
			{busy}
			oncancel={() => (confirm = null)}
			onconfirm={() => confirm && remove(confirm)}
		>
			<p>The workflow is removed, with its steps and links once they exist.</p>
		</ConfirmDialog>
	{/if}

	{#if canManage}
		{#if form === null}
			<div class="form-actions">
				<button type="button" class="button primary" disabled={busy || importing} onclick={() => open(null)}>Add a workflow</button>
				<button type="button" class="button" disabled={busy || importing} onclick={() => fileEl?.click()}>
					{importing ? 'Importing…' : 'Import a workflow'}
				</button>
				<input
					bind:this={fileEl}
					type="file"
					accept=".yaml,.yml,application/yaml"
					hidden
					aria-label="Workflow YAML file"
					onchange={importFile}
				/>
			</div>
			{#if importError}
				<p class="error" role="alert">{importError}</p>
			{/if}
			{#if importProblems.length > 0}
				<ul class="problems" aria-label="Problems in the file">
					{#each importProblems as p, i (i)}
						<li><code>{p.location}</code>: {p.message}</li>
					{/each}
				</ul>
			{/if}
		{:else}
			<form class="set" bind:this={formEl} onsubmit={save} aria-label={form.id === null ? 'Add a workflow' : 'Edit a workflow'} novalidate>
				<h3>{form.id === null ? 'Add a workflow' : `Edit ${name}`}</h3>

				<div class="field">
					<label for="workflow-name">Name</label>
					<input id="workflow-name" type="text" bind:value={name} disabled={busy} maxlength="100" autocomplete="off" aria-describedby="workflow-name-note" />
					<p class="field-note" id="workflow-name-note">Up to 100 characters. Unique in the organization, ignoring case.</p>
				</div>

				<div class="field">
					<label for="workflow-description">Description</label>
					<textarea id="workflow-description" rows="3" bind:value={description} disabled={busy} maxlength="2000"></textarea>
				</div>

				{#if formError}<p class="field-error" role="alert">{formError}</p>{/if}
				<div class="form-actions">
					<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : form.id === null ? 'Add workflow' : 'Save workflow'}</button>
					<button type="button" class="button" disabled={busy} onclick={() => ((form = null), (formError = null))}>Cancel</button>
				</div>
			</form>
		{/if}
	{/if}
</section>

<style>
	.workflows {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	.lede,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.error,
	.field-error {
		margin: 0;
		color: var(--tone-red);
	}

	.field-error {
		font-size: 0.85rem;
	}

	.problems {
		margin: 0;
		padding-left: 1.25rem;
		display: grid;
		gap: var(--space-xs, 0.25rem);
		overflow-wrap: anywhere;
	}

	.notice {
		margin: 0;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.row {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-xs);
	}

	.row-head {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.row-actions,
	.form-actions {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}

	.name {
		overflow-wrap: anywhere;
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		font-weight: var(--font-semibold);
	}

	.description {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.field-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.set {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.set h3 {
		margin: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.field input[type='text'],
	.field textarea {
		font: inherit;
		min-height: 44px;
		max-width: 40rem;
		width: 100%;
		box-sizing: border-box;
	}

	.field textarea {
		resize: vertical;
	}

	.workflows :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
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
