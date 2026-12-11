<script lang="ts">
	import { flip } from 'svelte/animate';
	import StepCard from './StepCard.svelte';
	import { modeOf, moveStep, UNTITLED, WAIT_FOR, waitForOf, type DropTarget, type Flow, type RowChange, type StepChange, type StepNode } from './flow';

	/**
	 * The new editor's graph (IMM-3184). Nodes place themselves: Start, then
	 * rows in a centred column joined by connectors; a row of several steps is
	 * a group, side by side inside a container. A group runs in parallel (fork
	 * lines from its top edge, join lines to its bottom edge, and a rule on the
	 * bottom edge for when the flow carries on) or in sequence (arrows from step
	 * to step); its top label switches between the two.
	 *
	 * Grouping is a drag. Dragging a step near another previews it beside that
	 * step (the others shift to make room); dragging it into the gap between
	 * rows previews it as a row of its own, which also ungroups or reorders.
	 * Releasing commits, Escape or releasing anywhere else puts it back. A mouse
	 * drags the card itself; a touch screen drags from the grip in the card's
	 * actions, so a swipe over a card still scrolls.
	 */
	let {
		flow,
		onchange,
		ondelete,
		onmove,
		onadd,
		onrowchange
	}: {
		flow: Flow;
		onchange: (id: string, change: StepChange) => void;
		ondelete: (id: string) => void;
		onmove: (id: string, target: DropTarget) => void;
		onadd: () => void;
		onrowchange: (rowId: string, change: RowChange) => void;
	} = $props();

	type Drag = { id: string; step: StepNode; x: number; y: number; dx: number; dy: number; w: number; h: number; target: DropTarget | null };
	let drag = $state<Drag | null>(null);
	let list: HTMLOListElement | undefined = $state();

	/** What is drawn: the flow, or during a drag with a target, the flow as it would be after the drop. */
	const shown = $derived(drag?.target ? moveStep(flow, drag.id, drag.target) : flow);

	// Near a step means level with it and within this much of its sides; the gaps between rows belong to "own row".
	const NEAR_X = 56;
	// Over the slot (and this much either side of it) the target that made it holds, so the preview does not flicker.
	const SLOT_KEEP = 24;
	const DRAG_AFTER = 4;

	function inside(r: DOMRect, x: number, y: number, mx = 0, my = 0) {
		return x >= r.left - mx && x <= r.right + mx && y >= r.top - my && y <= r.bottom + my;
	}

	/** The drop target under the pointer, read from what is on screen now. */
	function targetAt(x: number, y: number, d: Drag): DropTarget | null {
		if (!list) return null;
		// Over the preview's slot: keep the target that made it, so the layout does not flicker.
		const slot = list.querySelector('[data-slot]');
		if (slot && d.target && inside(slot.getBoundingClientRect(), x, y, SLOT_KEEP, 0)) return d.target;
		for (const cell of list.querySelectorAll<HTMLElement>('[data-step-id]')) {
			if (cell.dataset.stepId === d.id) continue;
			const r = cell.getBoundingClientRect();
			if (inside(r, x, y, NEAR_X, 0)) return { kind: 'beside', stepId: cell.dataset.stepId!, side: x < r.left + r.width / 2 ? 'before' : 'after' };
		}
		// The gaps between rows (Start counts as the top edge). A row holding only the dragged step is not a boundary.
		const start = list.querySelector('[data-start]')!.getBoundingClientRect();
		const rows = [...list.querySelectorAll<HTMLElement>('[data-row-id]')].filter((r) => !r.querySelectorAll('[data-step-id]').length || [...r.querySelectorAll<HTMLElement>('[data-step-id]')].some((c) => c.dataset.stepId !== d.id));
		const flowBox = list.getBoundingClientRect();
		const mid = flowBox.left + flowBox.width / 2;
		const reach = Math.max(d.w, 320);
		if (Math.abs(x - mid) > reach) return null;
		let top = start.bottom;
		for (let i = 0; i <= rows.length; i++) {
			const r = rows[i]?.getBoundingClientRect();
			const bottom = r ? r.top : top + 96;
			if (y >= top && y <= bottom) return { kind: 'row', before: rows[i]?.dataset.rowId ?? null };
			if (r) top = r.bottom;
		}
		return null;
	}

	// A press, before it becomes a drag (a mouse must move a few pixels first, so a click still edits).
	let press: { id: string; x: number; y: number; el: HTMLElement } | null = null;
	let swallowClick = false;

	function begin(e: PointerEvent, id: string, el: HTMLElement) {
		const step = flow.rows.flatMap((r) => r.steps).find((s) => s.id === id);
		if (!step) return;
		const r = el.getBoundingClientRect();
		drag = { id, step, x: e.clientX, y: e.clientY, dx: e.clientX - r.left, dy: e.clientY - r.top, w: r.width, h: r.height, target: null };
		press = null;
	}

	function cellDown(e: PointerEvent, id: string) {
		if (e.pointerType !== 'mouse' || e.button !== 0 || drag) return;
		const t = e.target as HTMLElement;
		if (t.closest('input, textarea, .actions')) return;
		press = { id, x: e.clientX, y: e.clientY, el: e.currentTarget as HTMLElement };
	}

	function gripDown(e: PointerEvent, id: string) {
		e.preventDefault();
		e.stopPropagation();
		const cell = (e.currentTarget as HTMLElement).closest<HTMLElement>('[data-step-id]');
		if (cell) begin(e, id, cell);
	}

	function move(e: PointerEvent) {
		if (press && !drag) {
			if (Math.hypot(e.clientX - press.x, e.clientY - press.y) < DRAG_AFTER) return;
			begin(e, press.id, press.el);
		}
		if (!drag) return;
		e.preventDefault();
		drag.x = e.clientX;
		drag.y = e.clientY;
		drag.target = targetAt(e.clientX, e.clientY, drag);
	}

	function end(commit: boolean) {
		press = null;
		if (!drag) return;
		const d = drag;
		drag = null;
		swallowClick = true;
		setTimeout(() => (swallowClick = false), 0);
		if (commit && d.target) onmove(d.id, d.target);
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Escape' && drag) {
			e.preventDefault();
			end(false);
		}
	}

	/** The click that ends a mouse drag must not also start editing what it was over. */
	function click(e: MouseEvent) {
		if (swallowClick) {
			e.preventDefault();
			e.stopPropagation();
			swallowClick = false;
		}
	}
</script>

<svelte:window onpointermove={move} onpointerup={() => end(true)} onpointercancel={() => end(false)} onkeydown={key} onclickcapture={click} />

<ol class="flow" class:dragging={drag !== null} aria-label="Workflow steps" bind:this={list}>
	<li class="start-item" data-testid="flow-node" data-kind="start" data-start>
		<div class="start">Start</div>
	</li>
	{#each shown.rows as row (row.id)}
		{@const group = row.steps.length > 1}
		{@const mode = modeOf(row)}
		<li
			class="row"
			class:group
			class:parallel={group && mode === 'parallel'}
			class:sequential={group && mode === 'sequential'}
			data-row-id={row.id}
			data-mode={group ? mode : undefined}
			aria-label={group ? `${mode === 'parallel' ? 'Parallel' : 'Sequential'} group of ${row.steps.length} steps` : undefined}
			animate:flip={{ duration: 160 }}
		>
			{#if group}
				<div class="group-label" role="group" aria-label="How this group runs">
					<button type="button" class="mode" aria-pressed={mode === 'parallel'} aria-label="Parallel" title="Parallel: run these steps at the same time" onclick={() => onrowchange(row.id, { mode: 'parallel' })}>⇉</button>
					<button type="button" class="mode" aria-pressed={mode === 'sequential'} aria-label="Sequential" title="Sequential: run these steps one after another, left to right" onclick={() => onrowchange(row.id, { mode: 'sequential' })}>→</button>
					<span class="count">{row.steps.length} steps</span>
				</div>
				{#if mode === 'parallel'}
					<label class="join-label">
						<span>Continue when</span>
						<select value={waitForOf(row)} onchange={(e) => onrowchange(row.id, { waitFor: e.currentTarget.value as RowChange['waitFor'] })}>
							{#each WAIT_FOR as w (w.value)}<option value={w.value}>{w.label}</option>{/each}
						</select>
					</label>
				{/if}
			{/if}
			{#each row.steps as step (step.id)}
				{@const lifted = drag?.id === step.id}
				<!-- svelte-ignore a11y_no_static_element_interactions -->
				<div class="cell" data-testid="flow-node" data-kind="step" data-step-id={step.id} onpointerdown={(e) => cellDown(e, step.id)} animate:flip={{ duration: 160 }}>
					{#if group && mode === 'parallel'}<span class="fork" aria-hidden="true"></span>{/if}
					{#if lifted && drag?.target}
						<div class="slot" data-slot style:width="{drag.w}px" style:height="{drag.h}px" aria-hidden="true"></div>
					{:else}
						<div class="card-wrap" class:lifted>
							<StepCard {step} onchange={(c) => onchange(step.id, c)} ondelete={() => ondelete(step.id)} ondragstart={(e) => gripDown(e, step.id)} />
						</div>
					{/if}
					{#if group && mode === 'parallel'}<span class="join" aria-hidden="true"></span>{/if}
				</div>
			{/each}
		</li>
	{/each}
	<li class="add-item">
		<button type="button" class="add" onclick={onadd}>+ Add step</button>
	</li>
</ol>

{#if drag}
	<div class="ghost" aria-hidden="true" style:left="{drag.x - drag.dx}px" style:top="{drag.y - drag.dy}px" style:width="{drag.w}px">
		<strong>{drag.step.title || UNTITLED}</strong>
		{#if drag.step.prompt.trim()}<span class="ghost-prompt">{drag.step.prompt}</span>{/if}
	</div>
{/if}

<style>
	/* The editor's colours, from the app's tokens so night mode follows: Start is green, steps are blue, outputs amber, a
	   group is purple. Tweak them here. */
	.flow {
		--wf-start: var(--tone-green);
		--wf-step: var(--tone-blue);
		--wf-group: var(--tone-purple);
		--wf-output: var(--tone-amber);
		--line: var(--border);
		--node-min: 11rem;
		--node-max: 24rem;
		--gap: 2.5rem;
		--col-gap: 1rem;
		--group-pad: 1rem;
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: var(--gap);
		margin: 0;
		padding: 2.5rem 1rem;
		list-style: none;
	}

	.flow.dragging {
		cursor: grabbing;
		user-select: none;
	}

	.start-item,
	.row,
	.add-item {
		position: relative;
		display: flex;
		justify-content: center;
	}

	.row {
		align-items: flex-start;
		gap: var(--col-gap);
	}

	/* A group: its steps side by side inside one container. */
	.row.group {
		padding: calc(var(--group-pad) + 0.5rem) var(--group-pad) var(--group-pad);
		border: 1.5px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: var(--radius-m);
		background: color-mix(in srgb, var(--wf-group) 7%, var(--page));
	}

	/* The top label: the group's mode, as a two-way switch, and its size. */
	.group-label {
		position: absolute;
		top: 0;
		left: var(--group-pad);
		z-index: 1;
		display: flex;
		align-items: center;
		gap: 0.125rem;
		transform: translateY(-50%);
		padding: 0.125rem;
		border: 1px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: 999px;
		background: var(--page);
		color: var(--wf-group);
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		white-space: nowrap;
	}

	.mode {
		min-width: 1.75rem;
		padding: 0.05rem 0.375rem;
		font-size: 1.05em;
		line-height: 1.2;
		border: 0;
		border-radius: 999px;
		background: transparent;
		color: inherit;
		font-family: inherit;
		font-weight: inherit;
		opacity: 0.6;
		cursor: pointer;
	}

	.mode:hover,
	.mode:focus-visible {
		opacity: 1;
	}

	.mode[aria-pressed='true'] {
		background: color-mix(in srgb, var(--wf-group) 16%, transparent);
		opacity: 1;
	}

	.count {
		padding-right: 0.375rem;
		color: var(--ink-dim);
		font-weight: normal;
	}

	/* A parallel group's fan-in: the rule on its bottom edge, where the line leaves it. */
	.join-label {
		position: absolute;
		bottom: 0;
		left: 50%;
		z-index: 1;
		display: flex;
		align-items: center;
		gap: 0.25rem;
		transform: translate(-50%, 50%);
		padding: 0.125rem 0.125rem 0.125rem 0.625rem;
		border: 1px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: 999px;
		background: var(--page);
		color: var(--wf-group);
		font-size: var(--text-s);
		white-space: nowrap;
	}

	.join-label select {
		padding: 0.05rem 0.25rem;
		border: 0;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-group) 16%, transparent);
		color: inherit;
		font: inherit;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	/* Parallel: every step hangs from the top edge (fork) and drops to the bottom edge (join). */
	.row.parallel {
		align-items: stretch;
		padding-bottom: calc(var(--group-pad) + 0.75rem);
	}

	.row.parallel .cell {
		display: flex;
		flex-direction: column;
		align-items: center;
	}

	.fork,
	.join {
		border-left: 2px solid color-mix(in srgb, var(--wf-group) 55%, transparent);
	}

	.fork {
		position: absolute;
		top: calc(-1 * (var(--group-pad) + 0.5rem));
		left: 50%;
		height: calc(var(--group-pad) + 0.5rem);
		transform: translateX(-1px);
	}

	/* The join line fills the cell below a shorter step, then carries on through the bottom padding to the edge. */
	.join {
		position: relative;
		flex: 1 1 auto;
		min-height: 0;
	}

	.join::after {
		content: '';
		position: absolute;
		top: 100%;
		left: -2px;
		height: calc(var(--group-pad) + 0.75rem);
		border-left: 2px solid color-mix(in srgb, var(--wf-group) 55%, transparent);
	}

	/* Sequential: arrows from each step to the next, left to right, at title height. */
	.row.sequential {
		--col-gap: 2rem;
	}

	.row.sequential .cell + .cell::before {
		content: '';
		position: absolute;
		top: 1.5rem;
		right: 100%;
		width: var(--col-gap);
		border-top: 2px solid color-mix(in srgb, var(--wf-group) 55%, transparent);
	}

	.row.sequential .cell + .cell::after {
		content: '';
		position: absolute;
		top: calc(1.5rem - 4px);
		right: 100%;
		border: 5px solid transparent;
		border-left-color: color-mix(in srgb, var(--wf-group) 55%, transparent);
	}

	.cell {
		position: relative;
	}

	/* The line into a row (or the add button), from the centre of whatever is above, with an arrowhead. */
	.row::before,
	.add-item::before {
		content: '';
		position: absolute;
		left: 50%;
		top: calc(-1 * var(--gap));
		height: var(--gap);
		border-left: 2px solid var(--line);
		transform: translateX(-1px);
	}

	.row::after {
		content: '';
		position: absolute;
		left: 50%;
		top: -6px;
		border: 5px solid transparent;
		border-top-color: var(--line);
		transform: translateX(-5px);
	}

	.row.group::before {
		top: calc(-1 * var(--gap) - 1.5px);
	}

	.row.group::after {
		top: -7.5px;
	}

	.start {
		box-sizing: border-box;
		min-width: 6rem;
		padding: 0.5rem 1.25rem;
		border: 1.5px solid color-mix(in srgb, var(--wf-start) 55%, transparent);
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-start) 12%, var(--page));
		color: var(--wf-start);
		font-weight: var(--font-semibold);
		text-align: center;
	}

	/* Where the dragged step will land. */
	.slot {
		box-sizing: border-box;
		border: 2px dashed var(--wf-step);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-step) 8%, transparent);
	}

	/* The dragged step's own place while no target is chosen: faded, so the flow does not jump. */
	.card-wrap.lifted {
		opacity: 0.35;
	}

	.ghost {
		position: fixed;
		z-index: 50;
		box-sizing: border-box;
		display: grid;
		gap: 0.35rem;
		padding: 0.75rem 1.125rem;
		border: 1px solid var(--wf-step);
		border-left: 4px solid var(--wf-step);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 10px 28px var(--shadow);
		pointer-events: none;
		transform: rotate(1.5deg);
	}

	.ghost-prompt {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 2;
		line-clamp: 2;
		overflow: hidden;
		font-size: var(--text-s);
		white-space: pre-wrap;
	}

	.add {
		min-height: var(--touch, 44px);
		padding: 0.25rem 1rem;
		border: 1.5px dashed color-mix(in srgb, var(--wf-step) 55%, transparent);
		border-radius: 999px;
		background: var(--page);
		color: var(--wf-step);
		font: inherit;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.add:hover,
	.add:focus-visible {
		border-style: solid;
		background: color-mix(in srgb, var(--wf-step) 8%, var(--page));
	}
</style>
