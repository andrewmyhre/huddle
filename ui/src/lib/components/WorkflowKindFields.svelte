<script lang="ts">
	import PromptField from './PromptField.svelte';
	import type { Workflow } from '$lib/api/workflows';
	import type { StepKind } from '$lib/api/workflowSteps';
	import type { PromptSuggestion } from '$lib/promptPlaceholders';
	import { CONCURRENCY_MAX, CONCURRENCY_MIN } from '$lib/workflowKinds';

	/**
	 * The fields of a sub-workflow or for-each step (IMM-3169): the workflow to run (a picker over the organization's
	 * workflows), one mapping field per input of that workflow, and for a for-each the list and how many items run at
	 * once (1 to 4). The mapping and list fields are text fields with suggestions for now (the workflow's inputs and
	 * earlier steps, see `referenceSuggestions`); the typed pickers of IMM-3178 replace the two fields marked SEAM and
	 * nothing around them. The parent owns the values and sends them.
	 */
	let {
		idPrefix,
		kind,
		workflows,
		callID = $bindable(''),
		inputMap = $bindable({}),
		listPath = $bindable(''),
		concurrency = $bindable(1),
		suggestions = [],
		listOptions = [],
		disabled = false
	}: {
		idPrefix: string;
		kind: StepKind;
		workflows: Workflow[];
		callID?: string;
		inputMap?: Record<string, string>;
		listPath?: string;
		concurrency?: number;
		suggestions?: PromptSuggestion[];
		listOptions?: string[];
		disabled?: boolean;
	} = $props();

	const callee = $derived(workflows.find((w) => w.id === callID));
	/** The called workflow's inputs, then any mapped name it no longer declares (shown so it can be cleared). */
	const rows = $derived.by(() => {
		const declared = (callee?.inputs ?? []).map((i) => ({ name: i.name, label: i.label, required: i.required, stale: false }));
		const known = new Set(declared.map((d) => d.name));
		const stale = Object.keys(inputMap)
			.filter((n) => !known.has(n))
			.map((name) => ({ name, label: name, required: false, stale: true }));
		return [...declared, ...stale];
	});
	const withItem = $derived<PromptSuggestion[]>(kind === 'for_each' ? [...suggestions, { name: 'item', label: 'The current item', kind: 'item' }, { name: 'item_index', label: 'The current item’s place, from 0', kind: 'item' }] : suggestions);
	const set = (name: string, value: string) => (inputMap = { ...inputMap, [name]: value });
	const MAP_ERR = 'The server checks that every template is well formed when you save.';
</script>

<div class="field">
	<label for="{idPrefix}-callee">{kind === 'for_each' ? 'Workflow to run for each item' : 'Workflow to run'}</label>
	<select id="{idPrefix}-callee" value={callID} onchange={(e) => (callID = e.currentTarget.value)} {disabled}>
		<option value="">None chosen</option>
		{#each workflows as w (w.id)}<option value={w.id}>{w.name}</option>{/each}
		{#if callID !== '' && !callee}<option value={callID}>A workflow that is not listed</option>{/if}
	</select>
	{#if callID === ''}<p class="field-note">Without a workflow the step blocks a run.</p>{/if}
</div>

{#if kind === 'for_each'}
	<div class="field">
		<label for="{idPrefix}-list">List to go over</label>
		<!-- SEAM (IMM-3178): a picker over the list fields of earlier steps replaces this text field. -->
		<input id="{idPrefix}-list" type="text" list="{idPrefix}-list-options" bind:value={listPath} {disabled} maxlength="500" autocomplete="off" aria-describedby="{idPrefix}-list-note" />
		<datalist id="{idPrefix}-list-options">{#each listOptions as o (o)}<option value={o}></option>{/each}</datalist>
		<p class="field-note" id="{idPrefix}-list-note">A path to a list an earlier step produced, such as steps.assess_size.output. Suggestions are the steps of this workflow.</p>
	</div>
	<div class="field">
		<label for="{idPrefix}-concurrency">Items at once</label>
		<select id="{idPrefix}-concurrency" value={String(concurrency)} onchange={(e) => (concurrency = Number(e.currentTarget.value))} {disabled}>
			{#each Array.from({ length: CONCURRENCY_MAX - CONCURRENCY_MIN + 1 }, (_, i) => CONCURRENCY_MIN + i) as n (n)}<option value={String(n)}>{n}{n === 1 ? ' (one after another, in list order)' : ''}</option>{/each}
		</select>
	</div>
{/if}

<fieldset class="field">
	<legend>Inputs of the workflow it runs</legend>
	{#if callID === ''}
		<p class="field-note">Choose a workflow to map its inputs.</p>
	{:else if rows.length === 0}
		<p class="field-note">That workflow takes no inputs.</p>
	{:else}
		<p class="field-note">Type {'{{'} to pick a value from this workflow’s inputs or an earlier step. {MAP_ERR}</p>
		{#each rows as r (r.name)}
			<div class="map-row">
				<label for="{idPrefix}-map-{r.name}">{r.label}{r.required ? ' (required)' : ''}{r.stale ? ' (no longer an input)' : ''}</label>
				<!-- SEAM (IMM-3178): a typed picker per input replaces this text field. -->
				<PromptField id="{idPrefix}-map-{r.name}" rows={2} maxlength={2000} bind:value={() => inputMap[r.name] ?? '', (v) => set(r.name, v)} suggestions={withItem} {disabled} />
			</div>
		{/each}
	{/if}
</fieldset>

<style>
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		border: 0;
		padding: 0;
		margin: 0;
	}
	.field select,
	.field input {
		font: inherit;
		min-height: 44px;
		box-sizing: border-box;
		width: 100%;
	}
	.field-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
	}
	.map-row {
		display: grid;
		gap: 2px;
	}
</style>
