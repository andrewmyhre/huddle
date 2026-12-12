<script lang="ts">
	import { getContext } from 'svelte';
	import { addOutcome, UNTITLED, type CardKind, type StepChange, type RepeatRoute, type StepNode, type Then, type ThenChoice } from './flow';
	import type { ForEachCalls } from './calls';
	import type { Unnamed } from './history';
	import { PROMPT_HELP, type PromptHelp } from './prompts';
	import CallPanel from './CallPanel.svelte';
	import OutputNode from './OutputNode.svelte';
	import YieldMark from './YieldMark.svelte';
	import YieldToggle from './YieldToggle.svelte';
	import { routeKey } from './branches';
	import Outcomes from './Outcomes.svelte';
	import StepKindMenu from './StepKindMenu.svelte';

	/**
	 * A Workflow step (the server's sub_workflow), IMM-3224's card made usable anywhere by IMM-3227: in the same frame as
	 * a prompt step, a workflow glyph and the label Workflow, its title, and CallPanel: the picker (searchable, with New
	 * workflow…) while none is picked, then the called workflow with Open, a read-only nested preview of its steps, and
	 * its inputs mapped to templates with the warnings the server gives. Below the card, as a prompt step's outcomes, its
	 * answers: the engine matches the called workflow's final answer to them by label (D9), and Any takes the rest.
	 * IMM-3250: each answer ends in an output node; with none, the card has one unlabelled node on its bottom edge (Any).
	 * Yields when it yields to its for-each (ADR 0006 3.5). IMM-3228: in a body, a Yield toggle in its hover actions;
	 * a call form's step (`callForm`) that stops yielding is a body step, and its hint says it will save as one.
	 */
	let {
		step,
		calls,
		inBody = false,
		readonly = false,
		onchange,
		ondelete,
		ondragstart,
		onyield,
		callForm = false,
		thens,
		ownThens,
		repeatRoute,
		onthen,
		onkind
	}: {
		step: StepNode;
		calls?: ForEachCalls;
		/** In a for-each body: a newly picked workflow with one input takes the item. */
		inBody?: boolean;
		readonly?: boolean;
		/** IMM-3227: `unnamed` as StepCard's. */
		onchange: (change: StepChange, unnamed?: Unnamed) => void;
		ondelete: () => void;
		ondragstart?: (e: PointerEvent) => void;
		/** IMM-3228: mark it yield or not; unset (no toggle) outside a for-each body. */
		onyield?: (on: boolean) => void;
		/** IMM-3228 (ADR 0006 3.6): the step a call-form for-each was loaded as, alone in its body. */
		callForm?: boolean;
		/** IMM-3237: where each answer may lead, and an answer's target picked (see Outcomes); null the step's own. */
		thens?: ThenChoice[];
		/** IMM-3237: where the step's own (Any) output may lead (empty where it may not); IMM-3250: drawn as a node. */
		ownThens?: ThenChoice[];
		/** IMM-3250: on a Repeat's last step, the Repeat's routing (see StepCard). */
		repeatRoute?: RepeatRoute;
		onthen?: (outcomeId: string | null, then: Then) => void;
		/** IMM-3252: switch the step to another kind (the type selector, as StepCard's); unset when read-only or in run mode. */
		onkind?: (kind: CardKind) => void;
	} = $props();

	const help = getContext<PromptHelp | undefined>(PROMPT_HELP);
	const values = $derived(help ? help.values(step.id) : []);
	const answers = $derived(step.outcomes.filter((o) => o.label !== null));
	const showOutcomes = $derived(step.outcomes.length > 0);
</script>

<!-- The outcomes' ghosts show with the card's hover, as a prompt step's (Outcomes styles them under .step). -->
<div class="step">
<div class="card" class:empty={!step.callWorkflowId} class:joined={showOutcomes} data-kind="workflow" data-testid="workflow-step-card">
	{#if !readonly}
		<div class="actions">
			{#if ondragstart}
				<button type="button" class="icon grip" aria-label="Drag {step.title} to group or move it" onpointerdown={ondragstart}>
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="6" cy="4" r="1.3" /><circle cx="10" cy="4" r="1.3" /><circle cx="6" cy="8" r="1.3" /><circle cx="10" cy="8" r="1.3" /><circle cx="6" cy="12" r="1.3" /><circle cx="10" cy="12" r="1.3" /></svg>
				</button>
			{/if}
			{#if onyield}
				<!-- IMM-3228: in a for-each body, whether its output joins the for-each's yields. -->
				<YieldToggle on={step.yield === true} name={step.title || UNTITLED} ontoggle={onyield} />
			{/if}
			<button type="button" class="icon delete" aria-label="Delete {step.title}" onclick={ondelete}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
			</button>
		</div>
	{/if}
	{#if onkind && !readonly}
		<!-- IMM-3252: the type selector, in place of the kind label. -->
		<div class="kind kind-row">
			<StepKindMenu kind="workflow" name={step.title || UNTITLED} stepId={step.id} onpick={onkind} />
			{#if step.yield}<YieldMark />{/if}
		</div>
	{:else}
	<p class="kind">
		<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><rect x="2" y="2.5" width="8" height="7" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.6" /><rect x="6" y="6.5" width="8" height="7" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.6" /></svg>
		Workflow
		{#if step.yield}<YieldMark />{/if}
	</p>
	{/if}
	{#if callForm && !step.yield}
		<!-- IMM-3228 (ADR 0006 3.6): the call form always collects its callee's output, so without yield it is a body. -->
		<p class="dim call-note" data-testid="call-form-note">Not yielding, so this saves as a body step, not the for-each's call. Undo or turn Yield back on to keep the call.</p>
	{/if}
	<p class="title">{step.title || UNTITLED}</p>
	<div class="body">
		<CallPanel
			idPrefix="wf-{step.id}"
			{calls}
			workflowId={step.callWorkflowId ?? null}
			inputMap={step.inputMap ?? {}}
			{inBody}
			{values}
			stepName={step.title.trim()}
			pickLabel="Pick a workflow to run"
			listLabel="Workflows to run"
			{readonly}
			onchange={(c) => onchange({ callWorkflowId: c.workflowId, inputMap: c.inputMap })}
			oncreate={() => calls?.create(step.id) ?? Promise.resolve(null)} />
	</div>
	{#if answers.length > 0}
		<p class="dim answers-note">Goes by the answer it finishes with; any other answer follows Any.</p>
	{:else if !readonly}
		<!-- As a prompt step's first outcome (StepCard): added unnamed, then named in the outcomes below. -->
		<button type="button" class="add-answer" aria-label="Add an answer to {step.title}" title="Branch on the answer the called workflow finishes with" onclick={() => onchange({ outcomes: addOutcome(step.outcomes) }, 'add')}>+ Answer</button>
	{/if}
	{#if !showOutcomes}
		<!-- IMM-3250: the implicit output: the step's own (Any) route, unlabelled, on the card's bottom edge. -->
		<div class="own-port" data-testid="output-port">
			<OutputNode name="Output of {step.title || UNTITLED}" value={step.then} choices={ownThens} {readonly} route={routeKey(step.id, null)} repeat={repeatRoute ? { back: repeatRoute.first, name: repeatRoute.name } : undefined} onthen={onthen ? (t) => onthen(null, t) : undefined} />
		</div>
	{/if}
</div>
{#if showOutcomes}
	<!-- IMM-3237, IMM-3250: the step's own (Any) route beside the answers: a called workflow finishing with no answer, Any or one not listed. -->
	<Outcomes {readonly} mode="answers" keepOne={false} stepTitle={step.title} outcomes={step.outcomes} onchange={(outcomes, unnamed) => onchange({ outcomes }, unnamed)} {thens} stepId={step.id} {onthen} own ownThen={step.then} {ownThens} {repeatRoute} />
{/if}
</div>

<style>
	.card {
		position: relative;
		display: grid;
		gap: var(--space-xxs);
		box-sizing: border-box;
		min-width: var(--node-min, 11rem);
		max-width: var(--node-max, 24rem);
		padding: 0.5625rem 0.5625rem 0.5625rem 0.625rem;
		border: 1px solid var(--divider);
		border-left: 3px solid var(--wf-workflow, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 1px 2px var(--shadow);
		font-size: var(--text-s);
	}

	.step {
		display: grid;
		min-width: var(--node-min, 11rem);
		max-width: var(--node-max, 24rem);
		--call-accent: var(--wf-workflow, var(--tone-blue));
	}

	.card.joined {
		border-bottom-left-radius: 0;
		border-bottom-right-radius: 0;
	}

	.body {
		padding: 0 var(--space-xxs);
	}

	/* IMM-3250: the implicit output's node, centred on the card's bottom edge, where the connector below starts. */
	.own-port {
		position: absolute;
		left: 50%;
		bottom: 0;
		z-index: 2;
		display: flex;
		transform: translate(-50%, 50%);
	}

	.answers-note {
		font-size: 0.85em;
	}

	.add-answer {
		justify-self: start;
		margin: 0 var(--space-xxs);
		padding: 0 0.375rem;
		border: 1px dashed var(--border);
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		cursor: pointer;
	}

	.add-answer:hover,
	.add-answer:focus-visible {
		background: var(--hover);
	}

	@media (pointer: coarse) {
		.add-answer {
			min-height: var(--touch, 44px);
		}

		/* IMM-3228: clear of the toolbar, whose Yield toggle grows to the touch size: grip and delete (1.75rem each), the toggle, the gaps and the inset. */
		.kind {
			padding-right: calc(3.5rem + var(--touch, 44px) + 0.75rem);
		}
	}

	.card.empty {
		border-left-color: color-mix(in srgb, var(--wf-workflow, var(--tone-blue)) 35%, transparent);
	}

	.actions {
		position: absolute;
		top: 0.375rem;
		right: 0.375rem;
		display: flex;
		gap: 0.125rem;
	}

	.icon {
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		cursor: pointer;
		fill: currentColor;
	}

	.icon:hover,
	.icon:focus-visible {
		background: var(--hover);
	}

	.icon.delete:hover,
	.icon.delete:focus-visible {
		color: var(--red);
	}

	/* The grip takes the whole touch gesture, so dragging it does not scroll the page. */
	.grip {
		touch-action: none;
		cursor: grab;
	}

	.kind {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		margin: 0;
		padding: 0 6rem 0 var(--space-xxs);
		color: var(--wf-workflow, var(--tone-blue));
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
	}

	/* IMM-3252: the selector brings its own inset. */
	.kind-row {
		padding-left: 0;
	}

	.title {
		margin: 0;
		padding: 0 var(--space-xxs);
		font-size: 0.8125rem;
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	/* IMM-3228: a call form's step that stopped yielding. */
	.call-note {
		font-size: var(--text-s);
	}

	.dim {
		margin: 0;
		padding: 0 var(--space-xxs);
		color: var(--ink-dim);
	}
</style>
