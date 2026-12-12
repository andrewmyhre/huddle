<script lang="ts" module>
	import type { Snippet } from 'svelte';
	import type { CardRun, RunGraph } from './runGraph';
	import type { StepNode as Step } from './flow';

	/**
	 * IMM-3213: a run shown on the graph: each card's and container's state, the time now, a step's hover menu, and the
	 * link to a run (a for-each item's child run that needs an answer). IMM-3214: `streaming`, the step whose agent stream
	 * is open in the popout, whose card is highlighted. `menu` gets a `close` that closes the card's menu.
	 */
	export type GraphRun = { graph: RunGraph; now: number; menu: Snippet<[Step, CardRun, () => void]>; runHref?: (runID: string) => string; streaming?: string };
</script>

<script lang="ts">
	import { flushSync, getContext } from 'svelte';
	import { itemsProgress } from '$lib/workflowRunState';
	import { flip } from 'svelte/animate';
	import StepCard from './StepCard.svelte';
	import ForEachBody, { type ForEachCalls } from './ForEachBody.svelte';
	import { targetAt, type Box, type Snapshot } from './dropZones';
	import { NAMING, type Naming, type Unnamed } from './history';
	import {
		canRepeat,
		forEachSource,
		forEachWarning,
		giveRepeatOutcomes,
		MAX_CONCURRENCY,
		MAX_REPEATS,
		modeOf,
		moveStep,
		repeatLast,
		UNTITLED,
		unrepeat,
		untilChoices,
		untilOf,
		WAIT_FOR,
		waitForOf,
		type DropTarget,
		type Flow,
		type Row,
		type RowChange,
		type StepChange,
		type StepNode,
		type WaitFor
	} from './flow';

	/**
	 * The new editor's graph (IMM-3184). Nodes place themselves: Start, then
	 * rows in a centred column joined by connectors; a row of several steps is
	 * a group, side by side inside a container. A group runs in parallel (fork
	 * lines from its top edge, join lines to its bottom edge, and a picker on the
	 * bottom edge for when the flow carries on: all succeed, all finish or first
	 * to finish, IMM-3193) or in sequence (arrows from step to step); its top
	 * label switches between the two.
	 *
	 * Grouping is a drag. Dragging a step level with the middle of another
	 * previews it beside that step (the others shift to make room); anywhere
	 * else previews it as a row of its own at the nearest place, which also
	 * ungroups or reorders. The zones come from a snapshot taken when the drag
	 * starts (dropZones.ts), so the preview moving things does not move them.
	 *
	 * A for-each container runs a picked workflow once per item of a step's list
	 * output (made from that output's toolbar): its top label names the list and
	 * how many items run at once, its bottom edge when the flow carries on (all
	 * must succeed: the engine's only rule), and its body picks the workflow and
	 * shows it as nested (ForEachBody, IMM-3191). Steps are not dragged into it.
	 * A Repeat container (IMM-3194, made from a step's ⋯ menu) runs its steps in
	 * sequence (arrows from step to step) and back to the first (the return
	 * arrow along its bottom) until its last step picks the outcome in its top
	 * label; a step joins or leaves it by dragging, as with a group.
	 * Releasing commits, Escape or releasing anywhere else puts it back. A mouse
	 * drags the card itself; a touch screen drags from the grip in the card's
	 * actions, so a swipe over a card still scrolls.
	 *
	 * IMM-3213: with `run` (run mode, read-only) each card shows its step's state in the run and a hover menu, and a
	 * container a pill on its top-right edge: a parallel group's branches done with its join's state, a for-each's
	 * items done (and a link to an item's child run that needs an answer), a Repeat's round in its latest step's state.
	 */
	let {
		flow,
		onchange,
		ondelete,
		onmove,
		onadd,
		onaddapproval,
		onrowchange,
		onforeach,
		onremoveforeach,
		onrepeat,
		ongiveoutcomes,
		calls,
		readonly = false,
		run
	}: {
		flow: Flow;
		/** IMM-3201: `unnamed` as StepCard's. */
		onchange: (id: string, change: StepChange, unnamed?: Unnamed) => void;
		ondelete: (id: string) => void;
		onmove: (id: string, target: DropTarget) => void;
		onadd: () => void;
		/** IMM-3230: add an approval gate at the end; no button when unset. */
		onaddapproval?: () => void;
		onrowchange: (rowId: string, change: RowChange) => void;
		/** Fan out over a step's list output. */
		onforeach: (stepId: string, fieldId: string) => void;
		onremoveforeach: (rowId: string) => void;
		/** Wrap a step in a new Repeat container (IMM-3194). */
		onrepeat?: (stepId: string) => void;
		/** Give a Repeat's last step the outcomes Done and Try again and pick Done, as one edit (IMM-3194, giveRepeatOutcomes). */
		ongiveoutcomes: (rowId: string) => void;
		/** What a for-each body needs from the page (IMM-3191): workflows to pick, previews, and leaving to edit one. */
		calls?: ForEachCalls;
		/** Shown for reading only (IMM-3189): no editing, dragging or adding. */
		readonly?: boolean;
		/** IMM-3213: the run shown on the graph (run mode); the page sets `readonly` with it. */
		run?: GraphRun;
	} = $props();

	type Drag = { id: string; step: StepNode; x: number; y: number; dx: number; dy: number; w: number; h: number; target: DropTarget | null; zones: Snapshot };
	let drag = $state<Drag | null>(null);
	let list: HTMLOListElement | undefined = $state();

	/** What is drawn: the flow, or during a drag with a target, the flow as it would be after the drop. */
	const shown = $derived(drag?.target ? moveStep(flow, drag.id, drag.target) : flow);

	const DRAG_AFTER = 4;

	/** What each fan-in rule does (IMM-3193), shown as its tooltip. */
	const WAIT_FOR_HINT: Record<WaitFor, string> = {
		all_succeed: 'Wait for every step; fail if any step failed',
		all_finish: 'Wait for every step; carry on even if some failed (fails only if every step failed)',
		first: 'Carry on with the first step to succeed; cancel the rest'
	};

	/** Where everything is now, relative to the graph, for the drag about to start. */
	function snapshot(id: string): Snapshot {
		const base = list!.getBoundingClientRect();
		const box = (el: Element): Box => {
			const r = el.getBoundingClientRect();
			return { left: r.left - base.left, right: r.right - base.left, top: r.top - base.top, bottom: r.bottom - base.top };
		};
		const cards = [...list!.querySelectorAll<HTMLElement>('[data-step-id]')].filter((c) => c.dataset.stepId !== id).map((c) => ({ stepId: c.dataset.stepId!, box: box(c) }));
		const rows = [...list!.querySelectorAll<HTMLElement>('[data-row-id]')]
			.filter((r) => r.dataset.foreach !== undefined || [...r.querySelectorAll<HTMLElement>('[data-step-id]')].some((c) => c.dataset.stepId !== id))
			.map((r) => {
				const b = box(r);
				return { rowId: r.dataset.rowId!, centre: (b.top + b.bottom) / 2 };
			});
		return { cards, rows, width: base.width };
	}

	// A press, before it becomes a drag (a mouse must move a few pixels first, so a click still edits).
	let press: { id: string; x: number; y: number; el: HTMLElement } | null = null;
	let swallowClick = false;

	/** IMM-3201: the page's registry of a name in progress (an added outcome, field or input). */
	const naming = getContext<Naming | undefined>(NAMING);

	function begin(e: PointerEvent, id: string, el: HTMLElement) {
		// IMM-3201: the grip keeps focus, so a name being given to an added item is finished first (its own undo entry,
		// before the drop's), and drawn before the drag measures where everything is.
		if (naming) {
			naming.finish();
			flushSync();
		}
		const step = flow.rows.flatMap((r) => r.steps).find((s) => s.id === id);
		if (!step) return;
		const r = el.getBoundingClientRect();
		drag = { id, step, x: e.clientX, y: e.clientY, dx: e.clientX - r.left, dy: e.clientY - r.top, w: r.width, h: r.height, target: null, zones: snapshot(id) };
		press = null;
	}

	function cellDown(e: PointerEvent, id: string) {
		if (readonly || e.pointerType !== 'mouse' || e.button !== 0 || drag) return;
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
		const base = list!.getBoundingClientRect();
		const next = targetAt(drag.zones, e.clientX - base.left, e.clientY - base.top);
		if (JSON.stringify(next) !== JSON.stringify(drag.target)) drag.target = next;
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

	/** IMM-3194: give a Repeat's last step the outcomes Done and Try again, and pick Done, as one flow edit. */
	function giveOutcomes(row: Row) {
		// One edit, so a future undo is one step.
		ongiveoutcomes(row.id);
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
		{@const fe = row.forEach}
		{@const rp = fe ? undefined : row.repeat}
		{@const group = !fe && !rp && row.steps.length > 1}
		{@const until = rp ? untilOf(row) : null}
		{@const choices = rp ? untilChoices(row) : []}
		{@const lastTitle = (rp && repeatLast(row)?.title) || UNTITLED}
		{@const mode = modeOf(row)}
		{@const source = fe ? forEachSource(shown, row) : null}
		{@const listName = source?.field.label || 'a missing list'}
		{@const warning = fe ? forEachWarning(shown, row) : null}
		{@const rowRun = run?.graph.rows[row.id]}
		<li
			class="row"
			class:group={group || !!fe || !!rp}
			class:foreach={!!fe}
			class:repeat={!!rp}
			class:parallel={group && mode === 'parallel'}
			class:sequential={(group && mode === 'sequential') || !!rp}
			data-row-id={row.id}
			data-foreach={fe ? '' : undefined}
			data-repeat={rp ? '' : undefined}
			data-mode={group ? mode : undefined}
			aria-label={fe
				? `For each item of ${listName}`
				: rp
					? `Repeat of ${row.steps.length} ${row.steps.length === 1 ? 'step' : 'steps'} until ${until?.label || 'an outcome is picked'}, then back to ${row.steps[0]?.title || UNTITLED}`
					: group
						? `${mode === 'parallel' ? 'Parallel' : 'Sequential'} group of ${row.steps.length} steps`
						: undefined}
			animate:flip={{ duration: 160 }}
		>
			{#if rowRun}
				<!-- IMM-3213: the container's progress in the run. -->
				{#if rowRun.kind === 'parallel'}
					<span class="frame-run" data-run-state={rowRun.join?.state ?? (rowRun.done === rowRun.total ? 'finished' : 'running')} data-testid="frame-run">
						{rowRun.done} of {rowRun.total} done{#if rowRun.join}<span class="frame-sep" aria-hidden="true">·</span>join {rowRun.join.label.toLowerCase()}{/if}
					</span>
				{:else if rowRun.kind === 'foreach' && rowRun.card}
					<span class="frame-run" data-run-state={rowRun.card.state} data-testid="frame-run" title={rowRun.items ? itemsProgress(rowRun.items) : undefined}>
						{#if rowRun.items && rowRun.items.total > 0}{rowRun.items.finished} of {rowRun.items.total} items done{#if rowRun.items.failed > 0}<span class="frame-sep" aria-hidden="true">·</span>{rowRun.items.failed} failed{/if}{:else}{rowRun.card.label}{/if}{#if rowRun.waiting}<span class="frame-sep" aria-hidden="true">·</span>{#if run?.runHref}<a class="frame-link" href={run.runHref(rowRun.waiting.runID)} data-testid="frame-run-waiting">Item {rowRun.waiting.index + 1} needs an answer</a>{:else}<span data-testid="frame-run-waiting">Item {rowRun.waiting.index + 1} needs an answer</span>{/if}{/if}
					</span>
				{:else if rowRun.kind === 'repeat' && rowRun.rounds > 0}
					<span class="frame-run" data-run-state={rowRun.state ?? 'running'} data-testid="frame-run">Round {rowRun.rounds} of at most {MAX_REPEATS}</span>
				{/if}
			{/if}
			{#if fe}
				<div class="group-label foreach-label" class:missing={!source} role="group" aria-label="For each settings">
					<span class="fe-glyph" aria-hidden="true">⟳</span>
					<span>For each</span>
					<span class="fe-list" title={source ? `${source.field.label}, from ${source.step.title || UNTITLED}` : 'The list this ran over is gone, or is no longer a list'}>{source?.field.label || 'missing list'}</span>
					<select aria-label="Items at a time" value={fe.concurrency} disabled={readonly} onchange={(e) => onrowchange(row.id, { forEach: { ...fe, concurrency: Number(e.currentTarget.value) } })}>
						{#each Array.from({ length: MAX_CONCURRENCY }, (_, i) => i + 1) as n (n)}<option value={n}>{n} at a time</option>{/each}
					</select>
					<!-- IMM-3213: no removing while read-only (run mode locks the graph). -->
					{#if !readonly}
						<button type="button" class="fe-remove" aria-label="Remove for each over {listName}" onclick={() => onremoveforeach(row.id)}>
							<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
						</button>
					{/if}
				</div>
				<!-- IMM-3191: the engine's only fan-in for a for-each (ADR 0005 D7), so no picker. -->
				<span class="join-label" title="After an item fails no more start, and the for-each fails">Continue when all succeed</span>
				<ForEachBody rowId={row.id} forEach={fe} {warning} {calls} {readonly} onpick={(next) => onrowchange(row.id, { forEach: next })} />
			{/if}
			{#if rp}
				<!-- IMM-3194: what the loop stops on, one of its last step's outcomes; the engine's cap is fixed. -->
				<div class="group-label repeat-label" class:missing={!until} role="group" aria-label="Repeat settings">
					<span class="rp-glyph" aria-hidden="true">↻</span>
					<span>Repeat until</span>
					{#if choices.length > 0}
						<select aria-label="Repeat until" value={until?.id ?? ''} disabled={readonly} onchange={(e) => onrowchange(row.id, { repeat: { untilOutcomeId: e.currentTarget.value || null } })}>
							{#if !until}<option value="" disabled>pick an outcome</option>{/if}
							{#each choices as o (o.id)}<option value={o.id}>{o.label?.trim() || 'Unnamed outcome'}</option>{/each}
						</select>
					{:else}
						<span class="rp-need">give {lastTitle} outcomes</span>
						{#if !readonly}
							<button type="button" class="rp-give" aria-label="Give {lastTitle} the outcomes Done and Try again" onclick={() => giveOutcomes(row)}>Add outcomes</button>
						{/if}
					{/if}
					<span class="rp-cap" title="A step runs at most {MAX_REPEATS} times in one run: a fourth time fails the run">· at most {MAX_REPEATS} times</span>
					{#if !readonly}
						<button type="button" class="fe-remove" aria-label={row.steps.length > 1 ? `Stop repeating these ${row.steps.length} steps` : `Stop repeating ${lastTitle}`} onclick={() => onrowchange(row.id, unrepeat(row))}>
							<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
						</button>
					{/if}
				</div>
				<!-- The way back: from the last step to the first, along the bottom (IMM-3194). -->
				<span class="return" aria-hidden="true"></span>
				<p class="join-label rp-note">A fourth time fails the run</p>
			{/if}
			{#if group}
				<div class="group-label" role="group" aria-label="How this group runs">
					<button type="button" class="mode" aria-pressed={mode === 'parallel'} aria-label="Parallel" disabled={readonly} title="Parallel: run these steps at the same time" onclick={() => onrowchange(row.id, { mode: 'parallel' })}>⇉</button>
					<!-- IMM-3193: a sequential group has no fan-in, so it drops the rule. -->
					<button type="button" class="mode" aria-pressed={mode === 'sequential'} aria-label="Sequential" disabled={readonly} title="Sequential: run these steps one after another, left to right" onclick={() => onrowchange(row.id, { mode: 'sequential', waitFor: undefined })}>→</button>
				</div>
				{#if mode === 'parallel'}
					{@const rule = waitForOf(row)}
					<!-- IMM-3193: the fan-in rule, saved as the group's hidden join's join_rule. -->
					<label class="join-label wait-for">
						<span>Continue when:</span>
						<select aria-label="Continue when" value={rule} disabled={readonly} title={WAIT_FOR_HINT[rule]} aria-describedby="wait-for-hint-{row.id}" onchange={(e) => onrowchange(row.id, { waitFor: e.currentTarget.value as WaitFor })}>
							{#each WAIT_FOR as w (w.value)}<option value={w.value} title={WAIT_FOR_HINT[w.value]}>{w.label}</option>{/each}
						</select>
						<!-- IMM-3193: the title is out of reach of a keyboard and a screen reader, so the picked rule's hint is also read as the select's description. -->
						<span class="visually-hidden" id="wait-for-hint-{row.id}">{WAIT_FOR_HINT[rule]}</span>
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
							<StepCard {step} {readonly} run={run?.graph.cards[step.id]} now={run?.now} runMenu={run?.menu} streaming={run?.streaming !== undefined && run.streaming === step.id} onchange={(c, unnamed) => onchange(step.id, c, unnamed)} ondelete={() => ondelete(step.id)} ondragstart={(e) => gripDown(e, step.id)} onforeach={(fieldId) => onforeach(step.id, fieldId)} onrepeat={onrepeat && canRepeat(flow, step.id) ? () => onrepeat(step.id) : undefined} repeats={rp !== undefined && repeatLast(row)?.id === step.id} />
						</div>
					{/if}
					{#if group && mode === 'parallel'}<span class="join" aria-hidden="true"></span>{/if}
				</div>
			{/each}
		</li>
	{/each}
	{#if !readonly}
	<li class="add-item">
		<button type="button" class="add" onclick={onadd}>+ Add step</button>
		{#if onaddapproval}
			<!-- IMM-3230: a step that waits for a person's answer. -->
			<button type="button" class="add gate" title="Add a step that waits for a person to answer" onclick={onaddapproval}>+ Approval</button>
		{/if}
	</li>
	{/if}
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
		--wf-foreach: var(--tone-teal);
		/* IMM-3194: a Repeat container. */
		--wf-repeat: var(--tone-pink);
		/* IMM-3230: an approval gate. */
		--wf-gate: var(--tone-orange);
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
		/* IMM-3209: the page may push the first row down, clear of its floating panel. */
		padding: var(--flow-pad-top, 2.5rem) 1rem 2.5rem;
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
		gap: 0.5rem;
	}

	/* IMM-3230: adding an approval gate, in the gate colour. */
	.add.gate {
		border-color: color-mix(in srgb, var(--wf-gate) 55%, transparent);
		color: var(--wf-gate);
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

	/* A for-each: a group-like container in the for-each colour, dashed, whose labels are its own. */
	.row.foreach {
		--wf-group: var(--wf-foreach);
		min-width: 14rem;
		padding-bottom: calc(var(--group-pad) + 0.75rem);
		border-style: dashed;
	}

	/* A Repeat (IMM-3194): a group-like container in the repeat colour, with room under its steps for the way back. */
	.row.repeat {
		--wf-group: var(--wf-repeat);
		min-width: 14rem;
		padding-bottom: calc(var(--group-pad) + 2rem);
	}

	.repeat-label {
		gap: 0.25rem;
		padding: 0.125rem 0.125rem 0.125rem 0.5rem;
	}

	.repeat-label select {
		padding: 0.05rem 0.25rem;
		border: 0;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-output) 14%, transparent);
		color: var(--wf-output);
		font: inherit;
		cursor: pointer;
	}

	.repeat-label.missing .rp-need,
	.repeat-label.missing select {
		color: var(--red);
	}

	.rp-glyph {
		font-size: 1.05em;
	}

	.rp-cap {
		font-weight: normal;
		cursor: help;
	}

	.rp-give {
		padding: 0.05rem 0.5rem;
		border: 1px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: 999px;
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.rp-give:hover,
	.rp-give:focus-visible {
		background: color-mix(in srgb, var(--wf-group) 12%, transparent);
	}

	.rp-note {
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	/* The way back: down from under the last step, along the bottom, and up into the first, with an arrowhead. */
	.return {
		position: absolute;
		left: calc(var(--group-pad) + 2rem);
		right: calc(var(--group-pad) + 2rem);
		bottom: 1rem;
		height: calc(var(--group-pad) + 0.5rem);
		border: 2px solid color-mix(in srgb, var(--wf-group) 55%, transparent);
		border-top: 0;
		border-radius: 0 0 var(--radius-xs) var(--radius-xs);
		pointer-events: none;
	}

	.return::after {
		content: '';
		position: absolute;
		top: -10px;
		left: -6px;
		border: 5px solid transparent;
		border-bottom-color: color-mix(in srgb, var(--wf-group) 55%, transparent);
	}

	.foreach-label {
		gap: 0.25rem;
		padding: 0.125rem 0.125rem 0.125rem 0.5rem;
	}

	.foreach-label.missing .fe-list {
		color: var(--red);
	}

	.fe-glyph {
		font-size: 1.05em;
	}

	.fe-list {
		padding: 0 0.375rem;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-output) 14%, transparent);
		color: var(--wf-output);
		font-weight: var(--font-semibold);
	}

	.foreach-label select {
		padding: 0.05rem 0.25rem;
		border: 0;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-group) 16%, transparent);
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	/* IMM-3193: the fan-in picker inside the bottom-edge pill. */
	.wait-for select {
		padding: 0.05rem 0.25rem;
		border: 0;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-group) 16%, transparent);
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.fe-remove {
		display: grid;
		place-items: center;
		width: 1.4rem;
		height: 1.4rem;
		padding: 0;
		border: 0;
		border-radius: 999px;
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.fe-remove:hover,
	.fe-remove:focus-visible {
		background: var(--hover);
		color: var(--red);
	}

	/* The top label: the group's mode, as a two-way switch. */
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


	/* IMM-3213: a container's progress in the run, a pill on its top-right edge in the state's tone. */
	.frame-run {
		--run-tone: var(--wf-group);
		position: absolute;
		top: 0;
		right: var(--group-pad);
		z-index: 1;
		display: flex;
		align-items: center;
		gap: 0.25rem;
		transform: translateY(-50%);
		padding: 0.125rem 0.625rem;
		border: 1px solid color-mix(in srgb, var(--run-tone) 45%, transparent);
		border-radius: 999px;
		background: color-mix(in srgb, var(--run-tone) 10%, var(--page));
		color: var(--run-tone);
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		font-variant-numeric: tabular-nums;
		white-space: nowrap;
	}

	.frame-run[data-run-state='finished'] {
		--run-tone: var(--tone-green);
	}

	.frame-run[data-run-state='failed'] {
		--run-tone: var(--red);
	}

	.frame-run[data-run-state='waiting'] {
		--run-tone: var(--tone-amber);
	}

	.frame-run[data-run-state='cancelled'],
	.frame-run[data-run-state='pending'],
	.frame-run[data-run-state='skipped'] {
		--run-tone: var(--ink-dim);
	}

	.frame-sep {
		opacity: 0.6;
	}

	/* A for-each item's child run waiting for an answer: a link to it, in the waiting tone. */
	.frame-link {
		color: var(--tone-amber);
		text-decoration: underline;
	}

	.frame-link:hover,
	.frame-link:focus-visible {
		text-decoration-thickness: 2px;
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
		margin: 0;
		padding: 0.125rem 0.625rem;
		border: 1px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: 999px;
		background: var(--page);
		color: var(--wf-group);
		font-size: var(--text-s);
		white-space: nowrap;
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
