<script lang="ts">
	import { flip } from 'svelte/animate';
	import StepCard from './StepCard.svelte';
	import { moveStep, UNTITLED, type DropTarget, type Flow, type StepNode } from './flow';

	/**
	 * The new editor's graph (IMM-3184). Nodes place themselves: Start, then
	 * rows in a centred column joined by connectors; a row of several steps is
	 * a group, side by side, joined by a bar above and below.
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
		onadd
	}: {
		flow: Flow;
		onchange: (id: string, change: { title?: string; prompt?: string }) => void;
		ondelete: (id: string) => void;
		onmove: (id: string, target: DropTarget) => void;
		onadd: () => void;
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
	{#each shown.rows as row, i (row.id)}
		<li class="row" class:group={row.steps.length > 1} class:after-group={i > 0 && shown.rows[i - 1].steps.length > 1} class:last={i === shown.rows.length - 1} data-row-id={row.id} animate:flip={{ duration: 160 }}>
			{#if row.steps.length > 1}
				<span class="bar top" aria-hidden="true"></span>
				<span class="bar bottom" aria-hidden="true"></span>
			{/if}
			{#each row.steps as step (step.id)}
				{@const lifted = drag?.id === step.id}
				<!-- svelte-ignore a11y_no_static_element_interactions -->
				<div class="cell" data-testid="flow-node" data-kind="step" data-step-id={step.id} onpointerdown={(e) => cellDown(e, step.id)} animate:flip={{ duration: 160 }}>
					{#if row.steps.length > 1}
						<span class="stub top" aria-hidden="true"></span>
						<span class="stub bottom" aria-hidden="true"></span>
					{/if}
					{#if lifted && drag?.target}
						<div class="slot" data-slot style:height="{drag.h}px" aria-hidden="true"></div>
					{:else}
						<div class="card-wrap" class:lifted>
							<StepCard {step} onchange={(c) => onchange(step.id, c)} ondelete={() => ondelete(step.id)} ondragstart={(e) => gripDown(e, step.id)} />
						</div>
					{/if}
				</div>
			{/each}
		</li>
	{/each}
	<li class="add-item" class:after-group={(shown.rows.at(-1)?.steps.length ?? 0) > 1}>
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
	.flow {
		--node-w: 18rem;
		--gap: 2.5rem;
		--col-gap: 1.5rem;
		--line: var(--border);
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

	.cell {
		position: relative;
		width: var(--node-w);
	}

	/* The line into a row, from the centre of whatever is above. Around a group it stops (or starts) at the bar. */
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

	.row.after-group::before,
	.add-item.after-group::before {
		top: calc(-0.5 * var(--gap));
		height: calc(0.5 * var(--gap));
	}

	.row.group::before {
		height: calc(0.5 * var(--gap));
	}

	.row.group.after-group::before {
		display: none;
	}

	/* The arrowhead into a single step. A group's steps each get their own, on their stubs. */
	.row:not(.group)::after {
		content: '';
		position: absolute;
		left: 50%;
		top: -6px;
		border: 5px solid transparent;
		border-top-color: var(--line);
		transform: translateX(-5px);
	}

	/* A group's bars run from the centre of its first step to the centre of its last. */
	.bar {
		position: absolute;
		left: calc(var(--node-w) / 2);
		right: calc(var(--node-w) / 2);
		border-top: 2px solid var(--line);
	}

	.bar.top {
		top: calc(-0.5 * var(--gap) - 1px);
	}

	.bar.bottom {
		bottom: calc(-0.5 * var(--gap) - 1px);
	}

	.stub {
		position: absolute;
		left: 50%;
		height: calc(0.5 * var(--gap));
		border-left: 2px solid var(--line);
		transform: translateX(-1px);
	}

	.stub.top {
		top: calc(-0.5 * var(--gap));
	}

	.stub.top::after {
		content: '';
		position: absolute;
		bottom: -1px;
		left: -6px;
		border: 5px solid transparent;
		border-top-color: var(--line);
	}

	.stub.bottom {
		bottom: calc(-0.5 * var(--gap));
	}

	.start {
		box-sizing: border-box;
		min-width: 6rem;
		padding: 0.5rem 1.25rem;
		border: 1px solid var(--divider);
		border-radius: 999px;
		background: var(--surface);
		color: var(--ink);
		font-weight: var(--font-semibold);
		text-align: center;
	}

	/* Where the dragged step will land. */
	.slot {
		box-sizing: border-box;
		width: 100%;
		border: 2px dashed var(--accent);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--accent) 8%, transparent);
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
		border: 1px solid var(--accent);
		border-radius: var(--radius-xs);
		background: var(--surface);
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
		border: 1px dashed var(--border);
		border-radius: 999px;
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.add:hover,
	.add:focus-visible {
		border-style: solid;
		background: var(--surface);
	}
</style>
