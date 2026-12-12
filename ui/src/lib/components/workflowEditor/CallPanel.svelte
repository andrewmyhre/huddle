<script lang="ts">
	import type { ValueOption } from '$lib/workflowValues';
	import type { CalledWorkflow, ForEachCalls } from './calls';
	import { startMap } from './flow';
	import { keepMap, mappingWarnings } from './inputMap';
	import WorkflowPicker from './WorkflowPicker.svelte';
	import CalleePreview from './CalleePreview.svelte';
	import InputMapping from './InputMapping.svelte';

	/**
	 * IMM-3227: what a call shows, on a Workflow step's card and on a call-form for-each's: with none picked, the picker
	 * and New workflow…; once picked, the workflow's name with Open and Change, its steps as a read-only nested preview
	 * (a link to its editor), its inputs mapped to templates, and the server's warnings about that mapping (a required
	 * input unmapped, a key it does not declare). Leaving for another editor goes through the page, which saves first.
	 */
	let {
		idPrefix,
		calls,
		workflowId,
		inputMap,
		inBody,
		values,
		stepName,
		pickLabel,
		listLabel,
		readonly = false,
		onchange,
		oncreate
	}: {
		idPrefix: string;
		calls?: ForEachCalls;
		workflowId: string | null;
		inputMap: Record<string, string>;
		/** In a for-each body (or a call-form for-each): a newly picked workflow with one input takes the item. */
		inBody: boolean;
		/** What the mapping may use (stepValues). */
		values: ValueOption[];
		/** The step's name as the server's warnings give it. */
		stepName: string;
		pickLabel: string;
		/** The picker's list, as a screen reader names it. */
		listLabel: string;
		readonly?: boolean;
		onchange: (call: { workflowId: string | null; inputMap: Record<string, string> }) => void;
		/** Saves, makes a workflow for this call, then opens it; why not when it can't. */
		oncreate: () => Promise<string | null>;
	} = $props();

	let workflows = $state<CalledWorkflow[] | null>(null);
	let listError = $state('');
	let busy = $state(false);
	let error = $state('');

	$effect(() => {
		if (!calls) return;
		let live = true;
		calls.workflows().then(
			(ws) => live && (workflows = ws),
			() => live && (listError = "Couldn't load the workflows.")
		);
		return () => (live = false);
	});

	const called = $derived(workflowId ? (workflows?.find((w) => w.id === workflowId) ?? null) : null);
	const calledName = $derived(called?.name ?? (workflows || listError ? 'A workflow not in the list' : 'Loading…'));
	const warnings = $derived(called ? mappingWarnings(stepName, called.name, inputMap, called.inputs) : []);

	/** Leaves for another page through the page's save first; a modified click opens a tab as a link does. */
	async function go(e: MouseEvent, run: () => Promise<string | null>) {
		if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
		e.preventDefault();
		if (busy) return;
		busy = true;
		error = '';
		try {
			error = (await run()) ?? '';
		} finally {
			busy = false;
		}
	}
</script>

<div class="call" data-testid="call-panel">
	{#if workflowId}
		<div class="called">
			<span class="dim">Runs</span>
			<strong class="called-name">{calledName}</strong>
			{#if calls}
				<a class="action" href={calls.href(workflowId)} onclick={(e) => go(e, () => calls.open(workflowId))}>Open</a>
			{/if}
			{#if !readonly}
				<button type="button" class="action" onclick={() => onchange({ workflowId: null, inputMap })}>Change</button>
			{/if}
		</div>
		{#if calls}
			<CalleePreview {calls} {workflowId} name={calledName} onopen={(e) => go(e, () => calls.open(workflowId))} />
		{/if}
		<InputMapping {idPrefix} map={inputMap} inputs={called ? (called.inputs ?? []) : null} {values} {readonly} onchange={(m) => onchange({ workflowId, inputMap: m })} />
		{#if warnings.length > 0}
			<ul class="warnings" aria-label="Warnings" data-testid="call-warnings">
				{#each warnings as w (w)}<li>{w}</li>{/each}
			</ul>
		{/if}
	{:else if !readonly && calls}
		<WorkflowPicker label={pickLabel} {listLabel} {workflows} {listError} {busy} onpick={(w) => onchange({ workflowId: w.id, inputMap: keepMap(startMap(w, inBody), inputMap) })} oncreate={(e) => go(e, oncreate)} />
	{:else}
		<p class="dim">No workflow picked</p>
	{/if}
	{#if busy}<p class="dim" role="status">Saving…</p>{/if}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</div>

<style>
	.call {
		display: grid;
		gap: 0.375rem;
	}

	.called {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xxs);
	}

	.called-name {
		overflow-wrap: anywhere;
	}

	.dim {
		margin: 0;
		color: var(--ink-dim);
	}

	.action {
		padding: 0 var(--space-xxs);
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--call-accent, var(--wf-foreach));
		font: inherit;
		font-weight: var(--font-semibold);
		text-decoration: none;
		cursor: pointer;
	}

	.action:hover,
	.action:focus-visible {
		background: var(--hover);
	}

	@media (pointer: coarse) {
		.action {
			display: inline-flex;
			align-items: center;
			min-height: var(--touch, 44px);
		}
	}

	.warnings {
		display: grid;
		gap: 0.125rem;
		margin: 0;
		padding: 0 0 0 0.75rem;
		color: var(--tone-amber);
	}

	.error {
		margin: 0;
		color: var(--red);
	}
</style>
