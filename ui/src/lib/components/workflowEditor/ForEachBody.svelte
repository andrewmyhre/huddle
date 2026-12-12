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
	import { ITEM_WORDS } from './ItemStrip.svelte';
	import YieldMark from './YieldMark.svelte';
	import YieldToggle from './YieldToggle.svelte';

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
		readonly = false,
		onunyield,
		run
	}: {
		rowId: string;
		forEach: ForEach;
		/** Why it cannot run as it is (IMM-3191: a list of a named outcome), shown above the rest. */
		warning?: string | null;
		calls?: ForEachCalls;
		onpick: (next: ForEach) => void;
		readonly?: boolean;
		/**
		 * IMM-3228 (ADR 0006 3.6): turn yield off on the call: the call form always yields, so its call becomes a body's
		 * Workflow step that does not, saved as a body. No toggle when unset.
		 */
		onunyield?: () => void;
		/** IMM-3229 (run mode): the selected item's child run, the called workflow's run for it, and its page. */
		run?: { index: number; status: string; href?: string };
	} = $props();

	const help = getContext<PromptHelp | undefined>(PROMPT_HELP);
	const values = $derived(help?.bodyValues ? help.bodyValues(rowId) : []);
</script>

<div class="fe-body" data-testid="foreach-body">
	{#if warning}<p class="fe-warning" role="alert">{warning} A for-each runs whatever output is chosen, so it needs a list every output has.</p>{/if}
	<!-- IMM-3224 (ADR 0006 3.6): once picked, the call form reads as the body's one Workflow step, which yields. IMM-3227: one
	     CallPanel throughout, so New workflow…'s message outlives the pick it makes. -->
	<div class:call-card={fe.workflowId !== null} data-testid={fe.workflowId ? 'call-card' : undefined}>
		{#if fe.workflowId}
			<p class="call-kind">
				Workflow <YieldMark hint="As the for-each's call, each item's answer and output join its items. Turn Yield off to make it a body step." />
				{#if onunyield}
					<!-- IMM-3228: the call form always yields; turning it off makes the call a body step (undo puts it back). -->
					<span class="call-toggle"><YieldToggle on name="Workflow step" ontoggle={(on) => !on && onunyield()} /></span>
				{/if}
			</p>
		{/if}
		{#if run}
			<!-- IMM-3229: the selected item's run of the called workflow. -->
			<p class="call-run" data-testid="call-run" data-run-state={run.status}>
				<span>Item {run.index + 1}: {ITEM_WORDS[run.status] ?? run.status}</span>
				{#if run.href}<a href={run.href} aria-label="Open run of item {run.index + 1}">Open run</a>{/if}
			</p>
		{/if}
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
		gap: 0.375rem;
		box-sizing: border-box;
		min-width: 14rem;
		max-width: var(--node-max, 24rem);
		font-size: var(--text-s);
	}

	/* IMM-3224: the call form as a Workflow card, as WorkflowStepCard draws one. */
	.call-card {
		display: grid;
		gap: 0.375rem;
		padding: var(--space-s) 0.5625rem;
		border: 1px solid var(--divider);
		border-left: 3px solid var(--wf-workflow, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 1px 2px var(--shadow);
	}

	.call-kind {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		margin: 0;
		color: var(--wf-workflow, var(--tone-blue));
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
	}

	.call-toggle {
		margin-left: auto;
		color: var(--ink);
		text-transform: none;
	}

	/* IMM-3229: the selected item's child run, in its state's tone. */
	.call-run {
		--run-tone: var(--ink-dim);
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.375rem;
		margin: 0;
		color: var(--run-tone);
		font-weight: var(--font-semibold);
	}

	.call-run[data-run-state='running'] {
		--run-tone: var(--tone-blue);
	}

	.call-run[data-run-state='finished'] {
		--run-tone: var(--tone-green);
	}

	.call-run[data-run-state='failed'] {
		--run-tone: var(--red);
	}

	.call-run[data-run-state='waiting'] {
		--run-tone: var(--tone-amber);
	}

	.call-run a {
		display: inline-flex;
		align-items: center;
		min-height: var(--touch, 44px);
		color: var(--tone-blue);
		font-weight: normal;
	}

	.fe-warning {
		margin: 0;
		color: var(--tone-amber);
	}
</style>
