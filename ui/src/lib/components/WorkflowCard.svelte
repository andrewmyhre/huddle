<script lang="ts">
	import type { Snippet } from 'svelte';
	import { Handle, Position } from '@xyflow/svelte';
	import { ANY_ANSWER } from '$lib/api/workflowSteps';
	import { ANY_HANDLE, BODY_H, HEAD_H, IN_HANDLE, INPUT_Y, OUT_H } from '$lib/workflowCanvas';
	import { getCanvasContext, type StepNodeData } from './workflowCanvasContext';
	import { stateLabel } from '$lib/workflowRunState';
	import WorkflowRunChildSummary from './WorkflowRunChildSummary.svelte';
	import { sessionHref } from '$lib/sessions';
	import { kindLabel, kindOf, takesAnswers } from '$lib/workflowKinds';

	/**
	 * The frame every step card shares (IMM-3168, IMM-3169): an input handle on the left; a head with the drag handle,
	 * the name (edited inline), the kind and the delete glyph; a body the kind fills in (`body`, the editor's view; a
	 * run's state replaces it); an output handle on the right for every declared answer, a `+` row and Any last (a join
	 * and a for-each have Any only); the server's warnings. Fixed row heights (see `workflowCanvas.ts`) keep every
	 * handle where the layout expects it. A reader gets the same card with inert handles, and no controls.
	 */
	let { data, body }: { data: StepNodeData; body: Snippet } = $props();
	const ctx = getCanvasContext();
	const s = $derived(data.step);
	const kind = $derived(kindOf(s));
	const answers = $derived(takesAnswers(kind));
	const key = (answerID: string) => `${s.id}:${answerID}`;
	const run = $derived(data.run);
	const chosen = (handle: string) => !!run?.chosen.includes(handle);
</script>


<div class="card" data-card={s.id} data-kind={kind} data-run-state={run?.state} class:run-live={run?.state === 'running'}>
	<Handle type="target" position={Position.Left} id={IN_HANDLE} isConnectable={ctx.canManage} class="wf-handle" style="top: {INPUT_Y}px" data-node="in" data-step={s.id} />
	{#if ctx.canManage}<button type="button" class="corner nodrag nopan" aria-label="Delete {s.name}" title="Delete {s.name}" onclick={() => ctx.askDelete(s)}>×</button>{/if}
	<div class="head" style="height: {HEAD_H}px">
		{#if ctx.canManage}
			<span class="handle" role="button" tabindex="-1" aria-label="Move {s.name}" data-handle={s.id}>⠿</span>
			<input class="title nodrag nopan" aria-label="Name of step {data.index + 1}" value={s.name} maxlength="200" onchange={(e) => ctx.rename(s, e.currentTarget)} />
		{:else}
			<span class="title text">{s.name}</span>
		{/if}
		{#if kind !== 'prompt'}<span class="kind" data-kind-label={kind}>{kindLabel(kind)}</span>{/if}
		{#if run?.branch}<span class="branch" data-branch>{run.branch}</span>{/if}
		{#if run}<span class="badge" data-badge={run.state}><span class="sr-only">State of {s.name}: </span>{stateLabel[run.state]}{run.count > 1 ? ` ×${run.count}` : ''}</span>{/if}
	</div>
	<div class="body" style="height: {BODY_H}px">
		{#if run}
			{#if run.state === 'failed' && run.error}<p class="prompt run-error" title={run.error}>{run.error}</p>
			{:else if run.child || run.items || run.waiting}<WorkflowRunChildSummary {run} runHref={data.runHref} name={s.name} />
			{:else if run.state === 'finished'}<p class="prompt" title={run.answer}>Answer: {run.answer || 'Any'}</p>
			{:else}<p class="prompt">{run.state === 'waiting' ? 'Waiting for a person to answer.' : run.state === 'skipped' ? 'The run never got here.' : run.state === 'pending' ? 'Waiting for its turn.' : run.state === 'running' ? 'Working on it.' : 'Stopped.'}</p>{/if}
			{#if run.sessionID}<a class="session nodrag nopan" href={sessionHref(run.sessionID)}>Open session<span class="sr-only"> of {s.name}</span></a>{/if}
		{:else}
			{@render body()}
		{/if}
	</div>
	{#each answers ? (s.answers ?? []) : [] as a, k (a.id)}
		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div class="out" class:revealed={ctx.revealed === key(a.id)} style="height: {OUT_H}px" onpointerenter={(e) => e.pointerType === 'mouse' && ctx.reveal(key(a.id))} onpointerleave={(e) => e.pointerType === 'mouse' && ctx.revealed === key(a.id) && ctx.reveal(null)}>
			{#if ctx.canManage}
				<button type="button" class="remove nodrag nopan" aria-label="Remove answer {a.label} of {s.name}" title="Remove answer {a.label}" disabled={ctx.busy} onclick={(e) => ctx.tapRemove(e, s, a.id)}>×</button>
			{/if}
			<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
			<span class="label" class:chosen={chosen(a.id)} title={a.condition || undefined} onclick={() => ctx.reveal(ctx.revealed === key(a.id) ? null : key(a.id))}>{a.label}</span>
			<Handle type="source" position={Position.Right} id={a.id} isConnectable={ctx.canManage} class={['wf-handle', { fresh: ctx.freshAnswer === a.id }]} aria-label={ctx.canManage ? `Output ${a.label} of ${s.name}` : undefined} data-node="out" data-step={s.id} data-answer={a.id} data-row={k} onclick={() => ctx.canManage && ctx.tapOutput(s, a.id)} onkeydown={(e: KeyboardEvent) => (e.key === 'Enter' || e.key === ' ') && ctx.canManage && (e.preventDefault(), ctx.openOutput(s, a.id))} tabindex={ctx.canManage ? 0 : -1} />
			{#if ctx.endsRun(s.id, a.id)}<span class="end-mark" class:lit={ctx.endedThrough?.(s.id, a.id)} role="img" aria-label="Ends the run" title="Ends the run"></span>{/if}
		</div>
	{/each}
	{#if answers}
	<div class="out plus" style="height: {OUT_H}px">
		{#if ctx.canManage}<button type="button" class="add nodrag nopan" aria-label="Add an answer to {s.name}" title="Add an answer" onclick={() => ctx.openNewAnswer(s)}>+</button>{/if}
	</div>
	{/if}
	<div class="out any" style="height: {OUT_H}px">
		<span class="label implicit" class:chosen={chosen(ANY_HANDLE)} title="Every step has this output: the fall-through when no answer above is chosen.">{ANY_ANSWER}{ctx.anyLinked(s.id) ? '' : ' · ends run'}</span>
		<Handle type="source" position={Position.Right} id={ANY_HANDLE} isConnectable={ctx.canManage} class="wf-handle" aria-label={ctx.canManage ? `Output Any of ${s.name}` : undefined} data-node="out" data-step={s.id} data-answer="any" data-row={answers ? (s.answers?.length ?? 0) + 1 : 0} onclick={() => ctx.canManage && ctx.tapOutput(s, null)} onkeydown={(e: KeyboardEvent) => (e.key === 'Enter' || e.key === ' ') && ctx.canManage && (e.preventDefault(), ctx.openOutput(s, null))} tabindex={ctx.canManage ? 0 : -1} />
		{#if ctx.endsRun(s.id, null)}<span class="end-mark" class:lit={ctx.endedThrough?.(s.id, null)} role="img" aria-label="Ends the run" title="Ends the run"></span>{/if}
	</div>
	{#each data.warnings as w, k (k)}<p class="card-warning" title={w}>{w}</p>{/each}
</div>

<style>
	.kind,
	.branch {
		flex: none;
		font-size: 0.7rem;
		padding: 0 0.35rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		color: var(--ink-dim);
		white-space: nowrap;
	}
	.card {
		position: relative;
		width: 100%;
		height: 100%;
		box-sizing: border-box;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		cursor: default;
	}
	.head {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		padding: 0 22px 0 var(--space-xs, 0.25rem);
		box-sizing: border-box;
	}
	/* The delete glyph in the card's corner; the 44px target is the ::after. */
	.corner {
		position: absolute;
		top: 2px;
		right: 2px;
		z-index: 1;
		width: 18px;
		height: 18px;
		padding: 0;
		display: grid;
		place-items: center;
		font: inherit;
		font-size: 1rem;
		line-height: 1;
		color: var(--ink-dim);
		background: transparent;
		border: 0;
		border-radius: 50%;
		cursor: pointer;
	}
	.corner:hover,
	.corner:focus-visible {
		color: var(--tone-red);
	}
	/* Only the handle starts a move (the node's dragHandle), so the rest of the card stays selectable. */
	.handle {
		display: grid;
		place-items: center;
		min-width: 44px;
		min-height: 44px;
		cursor: grab;
		touch-action: none;
		user-select: none;
	}
	.title {
		flex: 1;
		min-width: 0;
		min-height: 44px;
		box-sizing: border-box;
		font: inherit;
		font-weight: var(--font-semibold);
	}
	.title.text {
		display: flex;
		align-items: center;
		padding-left: var(--space-s, 0.5rem);
		overflow-wrap: anywhere;
	}
	.body {
		padding: 0 var(--space-s, 0.5rem);
		box-sizing: border-box;
		overflow: hidden;
	}
	/* user-select: none on the canvas would stop iOS focusing a field, so the fields opt back in. */
	.card :global(input),
	.card :global(textarea) {
		user-select: text;
		-webkit-user-select: text;
		cursor: text;
	}
	.body :global(.prompt) {
		margin: 0;
		height: 2.6em;
		overflow: hidden;
		font-size: 0.85rem;
		color: var(--ink-dim);
		user-select: text;
	}
	.body :global(.actions) {
		display: flex;
		gap: 2px;
	}
	.body :global(.chip) {
		font: inherit;
		font-size: 0.8rem;
		padding: 0 0.5rem;
		min-height: 44px;
		min-width: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
	.out {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: flex-end;
		padding: 0 var(--space-s, 0.5rem) 0 var(--space-s, 0.5rem);
		box-sizing: border-box;
	}
	.label {
		margin-right: 1.4rem;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.label.implicit {
		color: var(--ink-dim);
	}
	/* The remove control of an answer: shown on hover or focus, or after a tap on the label (touch has no hover). */
	.remove {
		position: relative;
		margin-right: var(--space-xs, 0.25rem);
		width: 18px;
		height: 18px;
		padding: 0;
		display: grid;
		place-items: center;
		font: inherit;
		line-height: 1;
		color: var(--tone-red);
		background: transparent;
		border: 0;
		border-radius: 50%;
		cursor: pointer;
		opacity: 0;
		pointer-events: none;
	}
	.out:focus-within .remove,
	.out.revealed .remove {
		opacity: 1;
		pointer-events: auto;
	}
	/* The + that adds an output: the same dot, on the same line as the output handles. */
	.add {
		position: absolute;
		right: -9px;
		top: 50%;
		transform: translateY(-50%);
		width: 18px;
		height: 18px;
		box-sizing: border-box;
		padding: 0;
		display: grid;
		place-items: center;
		font: inherit;
		font-size: 0.8rem;
		line-height: 1;
		color: var(--ink-dim);
		background: var(--surface);
		border: 2px solid var(--ink-dim);
		border-radius: 50%;
		cursor: pointer;
	}
	/* The marker for an explicit "Ends the run": a short bar across the output's line. */
	.end-mark {
		position: absolute;
		right: -24px;
		top: 50%;
		width: 8px;
		height: 8px;
		transform: translateY(-50%);
		border-right: 3px solid var(--ink-dim);
	}
	.end-mark.lit {
		border-right-color: var(--accent);
	}
	.end-mark.lit::before {
		border-top-color: var(--accent);
	}
	.end-mark::before {
		content: '';
		position: absolute;
		right: 0;
		top: 50%;
		width: 8px;
		border-top: 2px solid var(--ink-dim);
		transform: translate(0, -50%);
	}
	/* The 44px touch target around each small control, invisible. */
	.add::after,
	.corner::after,
	.remove::after {
		content: '';
		position: absolute;
		inset: -13px;
	}
	.card-warning {
		margin: 0;
		height: 24px;
		line-height: 24px;
		padding: 0 var(--space-s, 0.5rem);
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 0.8rem;
		color: var(--tone-amber);
	}
	.badge {
		flex: none;
		font-size: 0.75rem;
		padding: 0 0.4rem;
		border: 1px solid currentColor;
		border-radius: var(--radius-xs);
		color: var(--ink-dim);
	}
	.badge[data-badge='running'] {
		color: var(--accent);
	}
	.badge[data-badge='waiting'] {
		color: var(--accent);
		font-weight: 600;
	}
	.badge[data-badge='finished'] {
		color: var(--tone-green, var(--ink));
	}
	.badge[data-badge='failed'] {
		color: var(--tone-red);
	}
	.card[data-run-state='finished'] {
		border-color: var(--tone-green, var(--ink));
	}
	.card[data-run-state='failed'] {
		border-color: var(--tone-red);
		border-width: 2px;
	}
	.card[data-run-state='waiting'] {
		border-color: var(--accent);
		border-width: 2px;
	}
	.card[data-run-state='running'] {
		border-color: var(--accent);
		border-width: 2px;
	}
	.card[data-run-state='pending'],
	.card[data-run-state='skipped'],
	.card[data-run-state='cancelled'] {
		border-style: dashed;
		opacity: 0.7;
	}
	.run-error {
		color: var(--tone-red);
	}
	.chosen {
		font-weight: var(--font-semibold);
	}
	.session {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		font-size: 0.85rem;
	}
	@media (prefers-reduced-motion: no-preference) {
		.card.run-live {
			animation: run-pulse 1.6s ease-in-out infinite;
		}
	}
	@keyframes run-pulse {
		50% {
			box-shadow: 0 0 0 6px color-mix(in srgb, var(--accent) 30%, transparent);
		}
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
