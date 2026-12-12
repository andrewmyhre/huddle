<script module lang="ts">
	// IMM-3227: the types moved to calls.ts, shared with the Workflow step card.
	export type { CalledWorkflow, ForEachCalls } from './calls';
</script>

<script lang="ts">
	import { getContext } from 'svelte';
	import type { ForEachCalls } from './calls';
	import type { ForEach } from './flow';
	import { PROMPT_HELP, type PromptHelp } from './prompts';
	import CallPanel from './CallPanel.svelte';

	/**
	 * The body of a for-each container in the call form (IMM-3191, owner decision 2026-12-11): it picks a workflow, and
	 * draws the picked one as a compact, read-only list of its steps so it reads as nested. Clicking the preview or Open
	 * goes to that workflow's own editor, which knows it came from here. With none picked it is a picker over the
	 * organization's workflows (searchable when long) and New workflow…, which makes one for this for-each and opens it.
	 * IMM-3227: the picker, the preview and the input mapping are CallPanel's, shared with the Workflow step card; the
	 * mapping reads what the body reads (the item, the inputs, outer steps before the for-each).
	 */
	let {
		rowId,
		forEach: fe,
		calls,
		onpick,
		warning = null,
		readonly = false
	}: {
		rowId: string;
		forEach: ForEach;
		/** Why it cannot run as it is (IMM-3191: a list of a named outcome), shown above the rest. */
		warning?: string | null;
		calls?: ForEachCalls;
		onpick: (next: ForEach) => void;
		readonly?: boolean;
	} = $props();

	const help = getContext<PromptHelp | undefined>(PROMPT_HELP);
	const values = $derived(help?.bodyValues ? help.bodyValues(rowId) : []);
</script>

<div class="fe-body" data-testid="foreach-body">
	{#if warning}<p class="fe-warning" role="alert">{warning} A for-each runs whatever outcome is chosen, so it needs a list every outcome has.</p>{/if}
	<!-- IMM-3224 (ADR 0006 3.6): once picked, the call form reads as the body's one Workflow step, which yields. IMM-3227: one
	     CallPanel throughout, so New workflow…'s message outlives the pick it makes. -->
	<div class:call-card={fe.workflowId !== null} data-testid={fe.workflowId ? 'call-card' : undefined}>
		{#if fe.workflowId}<p class="call-kind">Workflow <span class="yields" title="Each item's answer and output join the for-each's items">Yields</span></p>{/if}
		<CallPanel
			idPrefix="call-{rowId}"
			{calls}
			workflowId={fe.workflowId}
			inputMap={fe.inputMap}
			inBody
			{values}
			stepName={fe.name}
			pickLabel="Pick a workflow to run for each item"
			listLabel="Workflows to run for each item"
			{readonly}
			onchange={(c) => onpick({ ...fe, workflowId: c.workflowId, inputMap: c.inputMap })}
			oncreate={() => calls?.create(rowId) ?? Promise.resolve(null)} />
	</div>
</div>

<style>
	.fe-body {
		display: grid;
		gap: 0.5rem;
		box-sizing: border-box;
		min-width: 14rem;
		max-width: var(--node-max, 24rem);
		font-size: var(--text-s);
	}

	/* IMM-3224: the call form as a Workflow card, as WorkflowStepCard draws one. */
	.call-card {
		display: grid;
		gap: 0.5rem;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--divider);
		border-left: 4px solid var(--wf-workflow, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 1px 2px var(--shadow);
	}

	.call-kind {
		display: flex;
		align-items: center;
		gap: 0.3rem;
		margin: 0;
		color: var(--wf-workflow, var(--tone-blue));
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
	}

	.yields {
		padding: 0 0.375rem;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 14%, transparent);
		color: var(--wf-output, var(--tone-amber));
		letter-spacing: normal;
		text-transform: none;
	}

	.fe-warning {
		margin: 0;
		color: var(--tone-amber);
	}
</style>
