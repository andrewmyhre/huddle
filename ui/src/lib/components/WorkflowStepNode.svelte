<script lang="ts">
	import { Handle, Position, type NodeProps } from '@xyflow/svelte';
	import { ANY_ANSWER } from '$lib/api/workflowSteps';
	import { ANY_HANDLE, BODY_H, HEAD_H, IN_HANDLE, INPUT_Y, OUT_H } from '$lib/workflowCanvas';
	import { getCanvasContext, type StepFlowNode } from './workflowCanvasContext';

	/**
	 * A step's card on the canvas (IMM-3168): an input handle on the left; a head with the drag handle, the name
	 * (edited inline) and the delete glyph; the prompt preview; an output handle on the right for every declared
	 * answer, a `+` row and Any last; the server's warnings. Fixed row heights (see `workflowCanvas.ts`) keep every
	 * handle where the layout expects it. A reader gets the same card with inert handles, and no controls.
	 */
	let { data }: NodeProps<StepFlowNode> = $props();
	const ctx = getCanvasContext();
	const s = $derived(data.step);
	const preview = $derived((s.prompt ?? '').trim());
	const key = (answerID: string) => `${s.id}:${answerID}`;
</script>

<div class="card" data-card={s.id}>
	<Handle type="target" position={Position.Left} id={IN_HANDLE} isConnectable={ctx.canManage} class="wf-handle" style="top: {INPUT_Y}px" data-node="in" data-step={s.id} />
	{#if ctx.canManage}<button type="button" class="corner nodrag nopan" aria-label="Delete {s.name}" title="Delete {s.name}" onclick={() => ctx.askDelete(s)}>×</button>{/if}
	<div class="head" style="height: {HEAD_H}px">
		{#if ctx.canManage}
			<span class="handle" role="button" tabindex="-1" aria-label="Move {s.name}" data-handle={s.id}>⠿</span>
			<input class="title nodrag nopan" aria-label="Name of step {data.index + 1}" value={s.name} maxlength="200" onchange={(e) => ctx.rename(s, e.currentTarget)} />
		{:else}
			<span class="title text">{s.name}</span>
		{/if}
	</div>
	<div class="body" style="height: {BODY_H}px">
		<p class="prompt" title={preview}>{preview || 'No prompt yet.'}</p>
		{#if ctx.canManage}
			<div class="actions">
				<button type="button" class="chip nodrag nopan" onclick={() => ctx.openPrompt(s)}>Edit prompt<span class="sr-only"> of {s.name}</span></button>
			</div>
		{/if}
	</div>
	{#each s.answers ?? [] as a, k (a.id)}
		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div class="out" class:revealed={ctx.revealed === key(a.id)} style="height: {OUT_H}px" onpointerenter={(e) => e.pointerType === 'mouse' && ctx.reveal(key(a.id))} onpointerleave={(e) => e.pointerType === 'mouse' && ctx.revealed === key(a.id) && ctx.reveal(null)}>
			{#if ctx.canManage}
				<button type="button" class="remove nodrag nopan" aria-label="Remove answer {a.label} of {s.name}" title="Remove answer {a.label}" disabled={ctx.busy} onclick={(e) => ctx.tapRemove(e, s, a.id)}>×</button>
			{/if}
			<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
			<span class="label" title={a.condition || undefined} onclick={() => ctx.reveal(ctx.revealed === key(a.id) ? null : key(a.id))}>{a.label}</span>
			<Handle type="source" position={Position.Right} id={a.id} isConnectable={ctx.canManage} class={['wf-handle', { fresh: ctx.freshAnswer === a.id }]} aria-label={ctx.canManage ? `Output ${a.label} of ${s.name}` : undefined} data-node="out" data-step={s.id} data-answer={a.id} data-row={k} onclick={() => ctx.canManage && ctx.tapOutput(s, a.id)} onkeydown={(e: KeyboardEvent) => (e.key === 'Enter' || e.key === ' ') && ctx.canManage && (e.preventDefault(), ctx.openOutput(s, a.id))} tabindex={ctx.canManage ? 0 : -1} />
			{#if ctx.endsRun(s.id, a.id)}<span class="end-mark" role="img" aria-label="Ends the run" title="Ends the run"></span>{/if}
		</div>
	{/each}
	<div class="out plus" style="height: {OUT_H}px">
		{#if ctx.canManage}<button type="button" class="add nodrag nopan" aria-label="Add an answer to {s.name}" title="Add an answer" onclick={() => ctx.openNewAnswer(s)}>+</button>{/if}
	</div>
	<div class="out any" style="height: {OUT_H}px">
		<span class="label implicit" title="Every step has this output: the fall-through when no answer above is chosen.">{ANY_ANSWER}{ctx.anyLinked(s.id) ? '' : ' · ends run'}</span>
		<Handle type="source" position={Position.Right} id={ANY_HANDLE} isConnectable={ctx.canManage} class="wf-handle" aria-label={ctx.canManage ? `Output Any of ${s.name}` : undefined} data-node="out" data-step={s.id} data-answer="any" data-row={(s.answers?.length ?? 0) + 1} onclick={() => ctx.canManage && ctx.tapOutput(s, null)} onkeydown={(e: KeyboardEvent) => (e.key === 'Enter' || e.key === ' ') && ctx.canManage && (e.preventDefault(), ctx.openOutput(s, null))} tabindex={ctx.canManage ? 0 : -1} />
		{#if ctx.endsRun(s.id, null)}<span class="end-mark" role="img" aria-label="Ends the run" title="Ends the run"></span>{/if}
	</div>
	{#each data.warnings as w, k (k)}<p class="card-warning" title={w}>{w}</p>{/each}
</div>

<style>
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
	.prompt {
		margin: 0;
		height: 2.6em;
		overflow: hidden;
		font-size: 0.85rem;
		color: var(--ink-dim);
		user-select: text;
	}
	.actions {
		display: flex;
		gap: 2px;
	}
	.chip {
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
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
