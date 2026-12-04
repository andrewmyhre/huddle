<script lang="ts">
	import { untrack } from 'svelte';
	import { workflowErrorText, workflowsRegistry, type WorkflowDeclaredInput, type WorkflowDeclaredInputIn } from '$lib/api/workflows';

	/**
	 * A workflow's declared inputs (IMM-3036, owner decision 2026-12-04): the values the person starting a run
	 * fills in, which a step's prompt writes as `{{name}}`. A Workflow Manager adds, edits and removes them and
	 * saves the whole list through the workflow PATCH; the server's words are shown for a refusal. Everyone else
	 * who can read the workflow sees the list.
	 */
	let {
		orgID,
		workflowID,
		inputs,
		canManage = false,
		onsaved
	}: { orgID: string; workflowID: string; inputs: WorkflowDeclaredInput[]; canManage?: boolean; onsaved?: (inputs: WorkflowDeclaredInput[]) => void } = $props();

	type Row = { key: number; name: string; label: string; required: boolean; description: string };
	let seq = 0;
	const toRows = (list: WorkflowDeclaredInput[]): Row[] => list.map((i) => ({ key: seq++, name: i.name, label: i.label, required: i.required, description: i.description ?? '' }));
	let rows: Row[] = $state(untrack(() => toRows(inputs ?? [])));
	let busy = $state(false);
	let error: string | null = $state(null);
	let saved = $state(false);

	function add() {
		saved = false;
		rows = [...rows, { key: seq++, name: '', label: '', required: false, description: '' }];
	}
	function remove(key: number) {
		saved = false;
		rows = rows.filter((r) => r.key !== key);
	}
	async function save(e: Event) {
		e.preventDefault();
		busy = true;
		error = null;
		saved = false;
		try {
			const body: WorkflowDeclaredInputIn[] = rows.map((r) => ({ name: r.name.trim(), label: r.label.trim(), required: r.required, description: r.description.trim() }));
			const w = await workflowsRegistry(orgID).patch(workflowID, { inputs: body });
			rows = toRows(w.inputs ?? []);
			saved = true;
			onsaved?.(w.inputs ?? []);
		} catch (err) {
			error = workflowErrorText(err, 'change');
		} finally {
			busy = false;
		}
	}
</script>

<section class="inputs" aria-labelledby="workflow-inputs-heading" data-slot="workflow-inputs">
	<h3 id="workflow-inputs-heading">Inputs</h3>
	<p class="note">The values whoever starts a run fills in. A step’s prompt uses <code>{'{{name}}'}</code> for each.</p>
	{#if !canManage}
		{#if rows.length === 0}
			<p>This workflow takes no inputs.</p>
		{:else}
			<ul class="read">
				{#each rows as r (r.key)}
					<li><strong>{r.label}</strong> <code>{r.name}</code>{r.required ? ' (required)' : ''}{r.description ? ` - ${r.description}` : ''}</li>
				{/each}
			</ul>
		{/if}
	{:else}
		<form onsubmit={save}>
			{#if rows.length === 0}<p>No inputs yet.</p>{/if}
			{#each rows as r, i (r.key)}
				<fieldset class="row">
					<legend>Input {i + 1}</legend>
					<label class="field">Name<input type="text" bind:value={r.name} maxlength="40" autocapitalize="none" autocomplete="off" spellcheck="false" /></label>
					<label class="field">Label<input type="text" bind:value={r.label} maxlength="100" /></label>
					<label class="field">Description (optional)<input type="text" bind:value={r.description} maxlength="500" /></label>
					<label class="check"><input type="checkbox" bind:checked={r.required} /> Required</label>
					<button type="button" class="button" onclick={() => remove(r.key)}>Remove input<span class="sr-only"> {i + 1}</span></button>
				</fieldset>
			{/each}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
			{#if saved}<p role="status">Inputs saved.</p>{/if}
			<div class="actions">
				<button type="button" class="button" onclick={add} disabled={busy}>Add input</button>
				<button type="submit" class="button" disabled={busy}>{busy ? 'Saving…' : 'Save inputs'}</button>
			</div>
		</form>
	{/if}
</section>

<style>
	.inputs,
	form {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	.inputs {
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) dashed var(--border);
		border-radius: var(--radius-xs);
	}
	h3,
	p {
		margin: 0;
	}
	.note {
		color: var(--ink-dim);
	}
	.row {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
	}
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	.field input {
		min-height: 44px;
		min-width: 0;
	}
	.check {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
	}
	.check input {
		min-width: 24px;
		min-height: 24px;
	}
	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
	}
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
	.read {
		margin: 0;
		padding-left: var(--space-m, 1rem);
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
