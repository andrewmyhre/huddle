<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { workflowErrorText, workflowsRegistry, type WorkflowDeclaredOutput, type WorkflowDeclaredOutputIn } from '$lib/api/workflows';
	import { workflowStepsRegistry, type WorkflowStep } from '$lib/api/workflowSteps';
	import { outputName, outputSources, TYPE_WORDS, type OutputSource } from '$lib/api/workflowOutputs';

	/**
	 * A workflow's declared outputs (IMM-3177, ADR 0005 D12/D13): the values a run hands to whoever started it,
	 * and to a workflow that calls this one as a step. Each is chosen from a menu of the fields the steps declare
	 * (and their answers), never typed as a path; its type is the chosen field's. A Workflow Manager adds, edits
	 * and removes them and saves the whole list through the workflow PATCH; the server's words are shown for a
	 * refusal. Everyone else who can read the workflow sees the list.
	 */
	let {
		orgID,
		workflowID,
		outputs,
		canManage = false,
		onsaved
	}: { orgID: string; workflowID: string; outputs: WorkflowDeclaredOutput[]; canManage?: boolean; onsaved?: (outputs: WorkflowDeclaredOutput[]) => void } = $props();

	type Row = { key: number; name: string; saved: boolean; label: string; description: string; from: string; type: string };
	let seq = 0;
	const toRows = (list: WorkflowDeclaredOutput[]): Row[] =>
		list.map((o) => ({ key: seq++, name: o.name, saved: true, label: o.label, description: o.description ?? '', from: o.from, type: o.type }));
	let rows: Row[] = $state(untrack(() => toRows(outputs ?? [])));
	let sources: OutputSource[] = $state([]);
	let loadError: string | null = $state(null);
	let busy = $state(false);
	let error: string | null = $state(null);
	let saved = $state(false);

	// The steps (and the outputs of the workflows they call) are read once the form is shown to a manager.
	onMount(async () => {
		if (!canManage) return;
		try {
			const steps: WorkflowStep[] = await workflowStepsRegistry(orgID, workflowID).list();
			const callee: Record<string, WorkflowDeclaredOutput[]> = {};
			for (const id of new Set(steps.filter((s) => s.kind === 'sub_workflow' && s.call_workflow_id).map((s) => s.call_workflow_id as string))) {
				try {
					callee[id] = (await workflowsRegistry(orgID).get(id)).outputs ?? [];
				} catch {
					callee[id] = [];
				}
			}
			sources = outputSources(steps, callee);
		} catch (err) {
			loadError = workflowErrorText(err, 'read');
		}
	});

	const sourceOf = (from: string) => sources.find((s) => s.from === from);
	const known = (r: Row) => r.from === '' || sourceOf(r.from) !== undefined;
	/** Sources grouped by step, in step order, for the menu. */
	const groups = $derived.by(() => {
		const out: { step: string; items: OutputSource[] }[] = [];
		for (const s of sources) {
			const g = out.find((x) => x.step === s.step);
			if (g) g.items.push(s);
			else out.push({ step: s.step, items: [s] });
		}
		return out;
	});

	function add() {
		saved = false;
		rows = [...rows, { key: seq++, name: '', saved: false, label: '', description: '', from: '', type: '' }];
	}
	function remove(key: number) {
		saved = false;
		rows = rows.filter((r) => r.key !== key);
	}
	function choose(r: Row, from: string) {
		saved = false;
		r.from = from;
		r.type = sourceOf(from)?.type ?? '';
	}
	async function save(e: Event) {
		e.preventDefault();
		busy = true;
		error = null;
		saved = false;
		try {
			const taken = new Set(rows.filter((r) => r.saved).map((r) => r.name));
			const body: WorkflowDeclaredOutputIn[] = rows.map((r) => {
				let name = r.name;
				if (!r.saved) {
					name = outputName(r.label.trim() || 'output', taken);
					taken.add(name);
				}
				return { name, label: r.label.trim(), description: r.description.trim(), from: r.from, ...(r.type ? { type: r.type } : {}) };
			});
			const w = await workflowsRegistry(orgID).patch(workflowID, { outputs: body });
			rows = toRows(w.outputs ?? []);
			saved = true;
			onsaved?.(w.outputs ?? []);
		} catch (err) {
			error = workflowErrorText(err, 'change');
		} finally {
			busy = false;
		}
	}
	const words = (t: string) => TYPE_WORDS[t] ?? t;
</script>

<section class="outputs" aria-labelledby="workflow-outputs-heading" data-slot="workflow-outputs">
	<h3 id="workflow-outputs-heading">Outputs</h3>
	<p class="note">The values a run hands back. A workflow that calls this one as a step reads each by its name. Each is taken from a step’s output field or answer.</p>
	{#if !canManage}
		{#if rows.length === 0}
			<p>This workflow declares no outputs.</p>
		{:else}
			<ul class="read">
				{#each rows as r (r.key)}
					<li><strong>{r.label}</strong> <code>{r.name}</code> ({words(r.type)}){r.description ? ` - ${r.description}` : ''}</li>
				{/each}
			</ul>
		{/if}
	{:else}
		<form onsubmit={save}>
			{#if loadError}<p class="error" role="alert">{loadError}</p>{/if}
			{#if rows.length === 0}<p>No outputs yet. Without any, a run’s output is that of its last step.</p>{/if}
			{#each rows as r, i (r.key)}
				<fieldset class="row">
					<legend>Output {i + 1}</legend>
					<label class="field">Label<input type="text" bind:value={r.label} maxlength="100" oninput={() => (saved = false)} /></label>
					<label class="field">
						Taken from
						<select value={r.from} onchange={(e) => choose(r, e.currentTarget.value)}>
							<option value="">Choose a step field…</option>
							{#if !known(r) && sources.length > 0}<option value={r.from}>(no longer available) {r.from}</option>{/if}
							{#each groups as g (g.step)}
								<optgroup label={g.step}>
									{#each g.items as s (s.from)}<option value={s.from}>{s.label} ({words(s.type)})</option>{/each}
								</optgroup>
							{/each}
						</select>
					</label>
					{#if r.type}<p class="note">Type: {words(r.type)}{r.saved ? `. A caller reads it as ${r.name}.` : '.'}</p>{/if}
					<label class="field">Description (optional)<input type="text" bind:value={r.description} maxlength="500" oninput={() => (saved = false)} /></label>
					<button type="button" class="button" onclick={() => remove(r.key)}>Remove output<span class="sr-only"> {i + 1}</span></button>
				</fieldset>
			{/each}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
			{#if saved}<p role="status">Outputs saved.</p>{/if}
			<div class="actions">
				<button type="button" class="button" onclick={add} disabled={busy}>Add output</button>
				<button type="submit" class="button" disabled={busy}>{busy ? 'Saving…' : 'Save outputs'}</button>
			</div>
		</form>
	{/if}
</section>

<style>
	.outputs,
	form {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	.outputs {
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
	.field input,
	.field select {
		min-height: 44px;
		min-width: 0;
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
