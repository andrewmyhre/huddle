<script lang="ts" module>
	import type { Snippet } from 'svelte';
	import type { CardRun, RunGraph } from './runGraph';
	import type { CardKind, StepNode as Step } from './flow';

	/**
	 * IMM-3213: a run shown on the graph: each card's and container's state, the time now, a step's hover menu, and the
	 * link to a run (a for-each item's child run that needs an answer). IMM-3214: `streaming`, the step whose agent stream
	 * is open in the popout, whose card is highlighted. `menu` gets a `close` that closes the card's menu. IMM-3238:
	 * `answerOf`, a named outcome's server answer id, so the route a run took is found by the execution's `answer_id`.
	 */
	export type GraphRun = {
		graph: RunGraph;
		now: number;
		menu: Snippet<[Step, CardRun, () => void]>;
		runHref?: (runID: string) => string;
		streaming?: string;
		/** IMM-3229: the run the open stream's execution is of (CardRun `runID`): a body card is highlighted only on that item. */
		streamingRun?: string;
		answerOf?: (outcomeId: string) => string | undefined;
		/** IMM-3229: a for-each's item picked in its item strip, by the row's selection key (RowRun `key`); no strip when unset. */
		onitem?: (key: string, index: number) => void;
		/** IMM-3229: why a child run could not be read, by run id (EditorRunState `childErrors`), noted on its for-each. */
		childErrors?: Readonly<Record<string, string>>;
	};
</script>

<script lang="ts">
	import { flushSync, getContext, onMount, setContext, tick, untrack } from 'svelte';
	import { itemsProgress } from '$lib/workflowRunState';
	import { flip } from 'svelte/animate';
	import StepCard from './StepCard.svelte';
	import WorkflowStepCard from './WorkflowStepCard.svelte';
	import ForEachBody, { type ForEachCalls } from './ForEachBody.svelte';
	import ItemStrip from './ItemStrip.svelte';
	import YieldMark from './YieldMark.svelte';
	import YieldToggle from './YieldToggle.svelte';
	import { clampLabelBottom, targetAt, type Box, type Snapshot } from './dropZones';
	import { callFormView, callKey } from './serverFlow';
	import { NAMING, type Naming, type Unnamed } from './history';
	import SectionLabel from './SectionLabel.svelte';
	import { bandAt, bandsOf, INITIAL_KEY, MAX_SECTIONS, placedRow, settleMove, shownBands, type SectionDraft, type SectionOps } from './sections';
	import { branches as branchesOf, fallsThrough, parseRoute, takenRoutes, type Branch } from './branches';
	import { BRANCHES, BranchView, type ConnectSource } from './branchView.svelte';
	import { edgeSpeed, scrollParent, visibleSpan } from './autoscroll';
	import { connectKey, connectThen, goesTo, type ConnectResult, type ConnectTarget } from './connect';
	import { rowKey, sectionKey, stepKey } from './search';
	import {
		allRows,
		bodyOf,
		canAddForEach,
		canRepeat,
		canRouteAny,
		thenChoices,
		thenValue,
		type Then,
		isWorkflowStep,
		moveProblem,
		moveRow,
		steps as flowSteps,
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
		yieldNames,
		type DropTarget,
		type Flow,
		type Row,
		type RowChange,
		type Scope,
		scopeOfStep,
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
	 * shows it as nested (ForEachBody, IMM-3191).
	 * IMM-3224: a for-each's body is a nested flow of its own (Start, its rows, its add buttons), built and dragged into
	 * like the top level, at any depth; an empty body is a drop target. A container moves by the grip in its top label,
	 * as a row only, into any body but its own, while bodies nest no deeper than MAX_BODY_DEPTH (the hint says why not).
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
	 *
	 * IMM-3238: each outcome, answer or step's own route that leads somewhere other than next is drawn over the graph
	 * (branches.ts): a forward jump runs down a lane on the right of its scope into the target row's right edge, a loop
	 * back up a lane on the left into its left edge, and End is a short stub with a bar beside the card. IMM-3250: each
	 * starts at its output node (OutputNode, one of a row along the card's bottom edge, under its label and fields),
	 * drops below the card and runs out sideways past its edge. Lanes sit outside the widest row of the scope, one per
	 * connector where spans touch, so they never cross a card; a source in the middle of a sequential group leaves through the gap under its row. A for-each body's
	 * lanes run inside its frame, which widens for them, and its outer scope's lanes outside it. Each is labelled with
	 * its outcome's name. On a phone, or when the lanes do not fit beside the cards, nothing is drawn: each node says its
	 * target as text ("→ Plan", BranchView `textTargets`). Hovering a connector or a node highlights the target card; in
	 * run mode the route taken is highlighted. Nothing is drawn without `onthen` (a flow the editor can't build is
	 * read-only and its routes unknown).
	 *
	 * IMM-3251: each scope (the top level, each for-each body) ends in an End node, drawn like Start, under its add
	 * buttons. A connector to End runs down a lane to it like a jump, every End of a scope sharing one lane (branches.ts).
	 * Labels sit just past their row's edge over their own run, and a scope's lanes run outside its labels, so no label
	 * meets a line. An output node can be dragged to a target: a live connector follows the pointer, the targets the
	 * output may take are highlighted, one it may not says why, and dropping sets it (one undo entry); Escape or a drop
	 * elsewhere cancels. On a touch screen its menu's "Choose on the graph" lets the next tap pick the target instead,
	 * with a banner to cancel. A reconnect is announced in a live region.
	 *
	 * IMM-3256: with `search` (a query with text), each card and container label it matches is marked, the current one
	 * with a focus ring and scrolled into view, and every other card dimmed (not hidden). In run mode only a dimmed card's
	 * content fades: its run tone and run badge stay.
	 */
	let {
		flow,
		onchange,
		ondelete,
		onmove,
		onmoverow,
		onadd,
		onkind,
		onrowchange,
		onforeach,
		onremoveforeach,
		onrepeat,
		ongiveoutcomes,
		onthen,
		onyield,
		onrowyield,
		onunyieldcall,
		calls,
		readonly = false,
		run,
		phone = false,
		search,
		sections = [],
		sectionOps,
		sectionFocus
	}: {
		flow: Flow;
		/** IMM-3201: `unnamed` as StepCard's. */
		onchange: (id: string, change: StepChange, unnamed?: Unnamed) => void;
		ondelete: (id: string) => void;
		onmove: (id: string, target: DropTarget) => void;
		/** IMM-3224: move a whole row (a container) to a row target; containers have no grip when unset. */
		onmoverow?: (rowId: string, target: DropTarget) => void;
		/**
		 * Add a step at the end of a scope (IMM-3224: null the top level, else a for-each body by its row id). IMM-3252: the
		 * one '+'; it adds a regular step, which its type selector (`onkind`) makes a gate or a Workflow step.
		 */
		onadd: (scope: Scope) => void;
		/** IMM-3252: switch a step to another kind from its type selector; no selector when unset. */
		onkind?: (id: string, kind: CardKind) => void;
		onrowchange: (rowId: string, change: RowChange) => void;
		/** Fan out over a step's list output. */
		onforeach: (stepId: string, fieldId: string) => void;
		onremoveforeach: (rowId: string) => void;
		/** Wrap a step in a new Repeat container (IMM-3194). */
		onrepeat?: (stepId: string) => void;
		/** Give a Repeat's last step the outcomes Done and Try again and pick Done, as one edit (IMM-3194, giveRepeatOutcomes). */
		ongiveoutcomes: (rowId: string) => void;
		/**
		 * IMM-3237: a target picked for a step's named outcome, or (null) its own output. IMM-3250: with it each output
		 * node says where it goes and (unless `readonly`) has a target menu; unset (a flow the editor can't build), its
		 * nodes say nothing of targets: they would say Next untruly.
		 */
		onthen?: (stepId: string, outcomeId: string | null, then: Then) => void;
		/**
		 * IMM-3228 (ADR 0006 3.5): mark a body step yield or not. With it each card in a body shows a Yield toggle; none at
		 * the top level, where nothing may yield.
		 */
		onyield?: (stepId: string, on: boolean) => void;
		/** IMM-3228: mark a nested for-each (by row id) or a parallel group's join in a body yield or not (setRowYield). */
		onrowyield?: (rowId: string, on: boolean) => void;
		/** IMM-3228 (ADR 0006 3.6): stop a call-form for-each's call yielding, so it saves as a body (unyieldCall). */
		onunyieldcall?: (rowId: string) => void;
		/** What a for-each body needs from the page (IMM-3191): workflows to pick, previews, and leaving to edit one. */
		calls?: ForEachCalls;
		/** Shown for reading only (IMM-3189): no editing, dragging or adding. */
		readonly?: boolean;
		/** IMM-3213: the run shown on the graph (run mode); the page sets `readonly` with it. */
		run?: GraphRun;
		/** IMM-3238: phone width: no lanes drawn; IMM-3250: each output node says its target as text. */
		phone?: boolean;
		/** IMM-3256: the search's matches (search.ts keys) and the current one; unset, or no query, marks nothing. */
		search?: { hits: ReadonlySet<string>; current: string | null };
		/**
		 * IMM-3259: the workflow's sections, drawn as bands behind the top-level rows (also in run mode and read-only). With
		 * `sectionOps` they can be renamed, recoloured, added, moved and deleted; `sectionFocus` is a section just added,
		 * whose name opens for editing.
		 */
		sections?: SectionDraft[];
		sectionOps?: SectionOps;
		sectionFocus?: string | null;
	} = $props();

	/** IMM-3256: how the search marks a card or label: the current match, another match, dimmed (a card only), or not at all. */
	function searchMark(key: string, card: boolean): 'current' | 'match' | 'dim' | undefined {
		if (!search) return undefined;
		if (search.current === key) return 'current';
		if (search.hits.has(key)) return 'match';
		return card ? 'dim' : undefined;
	}

	/** IMM-3256: the current match scrolled into view once drawn (smoothly, unless the person asks for reduced motion). */
	const searchCurrent = $derived(search?.current ?? null);
	$effect(() => {
		// A derived, so an edit while searching (a new `search`, the same current match) does not scroll again.
		const key = searchCurrent;
		if (!key || !wrap) return;
		const el = wrap;
		tick().then(() => {
			const target = el.querySelector<HTMLElement>(`[data-search-key="${CSS.escape(key)}"]`);
			const still = typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
			target?.scrollIntoView?.({ block: 'center', inline: 'center', behavior: still ? 'auto' : 'smooth' });
		});
	});

	/** IMM-3238: the hovered target and the routes a run took, shared with each card's output nodes (IMM-3250). */
	const branchView = new BranchView();
	setContext(BRANCHES, branchView);
	let wrap: HTMLDivElement | undefined = $state();

	/** IMM-3238: the branches to draw, none without `onthen`. */
	const branchList = $derived(onthen ? branchesOf(flow) : []);

	$effect(() => {
		branchView.taken = run && onthen ? takenRoutes(flow, run.graph.cards, run.answerOf) : new Set();
	});

	/** IMM-3238: a branch as drawn: its line, its head (an arrow, or End's bar), and its label's place. */
	type Drawn = { b: Branch; line: string; head: string; lx: number; ly: number; anchor: 'start' | 'end' };
	let drawn = $state<Drawn[]>([]);
	/** IMM-3238: the lanes would not fit beside the cards; IMM-3250: the output nodes say where each goes. */
	let cramped = $state(false);

	$effect(() => {
		branchView.textTargets = phone || cramped;
	});

	const LANE = 10;
	const ROOM = 12;
	/** IMM-3276: how far above a for-each exit pip a lane's last run is, clear of the frame border the pip sits on. */
	const EXIT_ABOVE = 8;
	/** IMM-3250: how far below a card (or a row, from the middle of a group) its first exit runs is 2 of these, clear of
	 * the next-step merge one step down. */
	const EXIT = 6;
	/** IMM-3250: how far apart a card's exits run below it, so each label (above its own run) has a slot of its own. */
	const SLOT = 18;
	/** IMM-3250: how far apart connectors entering one side of the same row meet it, so none share its last stretch. */
	const ENTRY = 8;
	/** IMM-3250: the room kept between a row's lowest run (End's bar reaches 5 below it) and the next row. */
	const CLEAR = 13;
	/** IMM-3251: how far under a sequential group's frame its runs start beyond 2 EXIT, so a label over one clears the frame. */
	const GROUP_DROP = 4;
	/** IMM-3238: the longest wait for the cards' move animations (animate:flip, 160ms) before measuring again anyway. */
	const SETTLE_MS = 400;

	/**
	 * IMM-3238: lanes each for-each body needs on each side (by the body's row id), so `.body` reserves room for them
	 * inside the for-each's frame: ROOM, then a LANE per lane. None on a phone, where no lanes are drawn.
	 */
	const bodyLanes = $derived.by(() => {
		const out = new Map<string, { left: number; right: number; leftLabel: number; rightLabel: number }>();
		if (phone) return out;
		for (const b of branchList) {
			if (b.scope === null) continue;
			const n = out.get(b.scope) ?? { left: 0, right: 0, leftLabel: 0, rightLabel: 0 };
			// IMM-3251: End's lane too, and room for the labels, which the lanes run outside of.
			const w = b.label ? labelWidth(b.label) + LABEL_GAP : 0;
			if (b.side === 'right') {
				n.right = Math.max(n.right, b.lane + 1);
				n.rightLabel = Math.max(n.rightLabel, w);
			} else {
				n.left = Math.max(n.left, b.lane + 1);
				n.leftLabel = Math.max(n.leftLabel, w);
			}
			out.set(b.scope, n);
		}
		return out;
	});
	const lanePadPx = (n: number | undefined, label = 0) => (n ? ROOM + n * LANE + label : 0);
	const lanePad = (n: number | undefined, label = 0) => (n ? `${lanePadPx(n, label)}px` : undefined);
	/**
	 * IMM-3276: how far a body's content is off its for-each frame's centre (px, positive: to the right), because `.body`
	 * pads each side by its lanes' room. The for-each's exit pip is moved back by it, onto the frame's centre line.
	 */
	const bodyShift = (scope: string) => {
		const l = bodyLanes.get(scope);
		return (lanePadPx(l?.left, l?.leftLabel) - lanePadPx(l?.right, l?.rightLabel)) / 2;
	};
	/** IMM-3251: a label's width, estimated (a text-s character is under LABEL_CHAR px), so its scope's lanes clear it. */
	const LABEL_CHAR = 7.5;
	/** IMM-3251: the room between a row's edge and its labels, and between a label and the lanes past it. */
	const LABEL_GAP = 6;
	const labelWidth = (label: string) => short(label).length * LABEL_CHAR;

	/**
	 * IMM-3250: the room each row's exits need below it (by row id, in px), as measure lays them out: a card's own runs
	 * one SLOT apart from 2 EXIT under it (a loop's half a SLOT lower), and a middle card's runs in slots under the row.
	 * The item after the row keeps at least that much gap (`--room-above`), so no run or label reaches the next row.
	 */
	const exitRoom = $derived.by(() => {
		const out = new Map<string, number>();
		if (phone) return out;
		for (const row of allRows(flow.rows)) {
			const n = row.steps.length;
			let under = 0;
			let need = -1;
			let any = false;
			row.steps.forEach((s, i) => {
				const mine = branchList.filter((b) => b.stepId === s.id);
				any ||= mine.length > 0;
				const right = mine.filter((b) => b.side === 'right').length;
				const left = mine.length - right;
				if (i < n - 1) under += right;
				else if (right > 0) need = Math.max(need, (right - 1) * SLOT);
				if (i > 0) under += left;
				else if (left > 0) need = Math.max(need, (left - 1) * SLOT + SLOT / 2);
			});
			// The runs under the row come below the cards' own (measured from the card, so this errs on the roomy side).
			if (under > 0) need = (need < 0 ? 0 : need + SLOT) + (under - 1) * SLOT;
			// IMM-3251: a sequential group's runs start GROUP_DROP under its frame, not under its cards.
			if (any) out.set(row.id, 2 * EXIT + Math.max(0, need) + 5 + CLEAR + (n > 1 ? GROUP_DROP : 0));
		}
		return out;
	});
	const roomAbove = (rowId: string | undefined) => {
		const px = rowId === undefined ? undefined : exitRoom.get(rowId);
		return px === undefined ? undefined : `${px}px`;
	};

	/** IMM-3238: measure the cards and route each branch (see the doc above). None during a drag: the flow shown is a preview. */
	function measure(branchesNow: Branch[]) {
		if (!wrap || phone || drag || branchesNow.length === 0) {
			drawn = [];
			cramped = false;
			return;
		}
		const base = wrap.getBoundingClientRect();
		const rel = (el: Element) => {
			const r = el.getBoundingClientRect();
			return { left: r.left - base.left, right: r.right - base.left, top: r.top - base.top, bottom: r.bottom - base.top };
		};
		const rowEls = [...wrap.querySelectorAll<HTMLElement>('[data-row-id]')];
		const routes = [...wrap.querySelectorAll<HTMLElement>('[data-route]')];
		// IMM-3251: each scope's End node, and what else in a scope its lanes must clear (its add buttons, its End).
		const endEls = [...wrap.querySelectorAll<HTMLElement>('[data-end]')];
		const extraEls = [...wrap.querySelectorAll<HTMLElement>('[data-scope-box]')];
		const out: Drawn[] = [];
		let fits = true;
		// IMM-3250: a card's nodes sit side by side along its bottom edge, so each connector drops from its node to below
		// the card before it turns, every run in a slot of its own (SLOT apart) with its label just above it. A card's
		// exits on one side (right: a jump or End, left: a loop) are ranked from that side inwards, and a nearer one turns
		// higher, so a turn never runs under a node whose own line drops further. A card with another beside it on that
		// side (the middle of a sequential group) leaves through the gap under its row instead, below every card's own
		// runs, in the row's slots: the outermost source first, so a run passing under a node is lower than that node's.
		const srcOf = (b: Branch) => routes.find((el) => el.dataset.route === b.key);
		const rightward = (b: Branch) => b.side === 'right';
		type Rect = ReturnType<typeof rel>;
		/** IMM-3251: `group`, the row is a sequential group (several cards): its runs all leave under its frame. */
		type Exit = { b: Branch; s: Rect; c: Rect; r: Rect; cell: string; row: string; under: boolean; group: boolean; y: number };
		const mid = (x: Rect) => (x.left + x.right) / 2;
		const groupBy = (list: Exit[], key: (e: Exit) => string) => {
			const m = new Map<string, Exit[]>();
			for (const e of list) m.set(key(e), [...(m.get(key(e)) ?? []), e]);
			return [...m.values()];
		};
		const exits: Exit[] = [];
		for (const b of branchesNow) {
			const src = srcOf(b);
			const cell = src?.closest<HTMLElement>('[data-step-id]');
			const row = src?.closest<HTMLElement>('[data-row-id]');
			if (!src || !cell || !row) continue;
			const c = rel(cell);
			// The row's own cards: a step with one to its right (left) leaves through the gap under the row. Compared with
			// the outermost card, not the row, whose padding would make its first and last steps look like middle ones.
			const cells = [...row.querySelectorAll<HTMLElement>(':scope > [data-step-id]')].map(rel);
			const under = rightward(b) ? c.right < Math.max(c.right, ...cells.map((x) => x.right)) - 2 : c.left > Math.min(c.left, ...cells.map((x) => x.left)) + 2;
			exits.push({ b, s: rel(src), c, r: rel(row), cell: cell.dataset.stepId ?? '', row: row.dataset.rowId ?? '', under, group: cells.length > 1, y: 0 });
		}
		// A card's own runs, 2 EXIT below it (clear of the lines merging into the next step, Outcomes' MERGE), then a SLOT
		// per rank; a loop's half a SLOT lower, so it never shares a run with a jump from the same card.
		for (const list of groupBy(
			exits.filter((e) => !e.under),
			(e) => `${e.cell} ${rightward(e.b) ? 'r' : 'l'}`
		)) {
			list.sort((p, q) => (rightward(p.b) ? mid(q.s) - mid(p.s) : mid(p.s) - mid(q.s)));
			list.forEach((e, i) => (e.y = Math.max(e.c.bottom, e.s.bottom, e.group ? e.r.bottom + GROUP_DROP : -Infinity) + 2 * EXIT + i * SLOT + (rightward(e.b) ? 0 : SLOT / 2)));
		}
		// A row's runs under it: rightward ones from the rightmost node first, then leftward ones from the leftmost.
		for (const list of groupBy(
			exits.filter((e) => e.under),
			(e) => e.row
		)) {
			const low = Math.max(-Infinity, ...exits.filter((e) => !e.under && e.row === list[0].row).map((e) => e.y));
			const base = Math.max(list[0].r.bottom + GROUP_DROP + 2 * EXIT, low + SLOT);
			const right = list.filter((e) => rightward(e.b)).sort((p, q) => mid(q.s) - mid(p.s));
			const left = list.filter((e) => !rightward(e.b)).sort((p, q) => mid(p.s) - mid(q.s));
			[...right, ...left].forEach((e, i) => (e.y = base + i * SLOT));
		}
		// Connectors into one side of the same row meet it each at its own height: forward ones, coming down, the inner
		// lane highest; loops, coming up, the outer lane highest; so no last stretch is shared and none crosses a lane.
		const entry = new Map<string, number>();
		for (const list of groupBy(
			exits.filter((e) => e.b.kind !== 'end'),
			(e) => `${e.b.targetRow} ${e.b.kind}`
		)) {
			list.sort((p, q) => (p.b.kind === 'forward' ? p.b.lane - q.b.lane : q.b.lane - p.b.lane));
			list.forEach((e, i) => entry.set(e.b.key, i));
		}
		// IMM-3251: each label sits over its own run just past its row's edge; a scope's lanes on a side run past its
		// furthest label there, so no lane crosses a label. Under a sequential group, whose runs all leave under its frame,
		// a label sits just inside the frame's edge instead, when it fits short of the centre line (the line on to the next
		// row), so the group (often the widest row) does not push the lanes out further.
		const inside = (e: Exit) => e.group && labelWidth(e.b.label) + 2 * LABEL_GAP <= (e.r.right - e.r.left) / 2;
		const sideKey = (b: Branch) => `${b.scope ?? ''}|${b.side}`;
		const reach = new Map<string, number>();
		for (const e of exits) {
			const { b, r } = e;
			if (!b.label || inside(e)) continue;
			const w = labelWidth(b.label);
			const k = sideKey(b);
			if (rightward(b)) reach.set(k, Math.max(reach.get(k) ?? -Infinity, r.right + LABEL_GAP + w));
			else reach.set(k, Math.min(reach.get(k) ?? Infinity, r.left - LABEL_GAP - w));
		}
		for (const e of exits) {
			const { b, s, r, y } = e;
			const within = inside(e);
			const sx = mid(s);
			const right = rightward(b);
			const targetEl = b.kind === 'end' ? endEls.find((el) => el.dataset.end === (b.scope ?? '')) : rowEls.find((el) => el.dataset.rowId === b.targetRow);
			if (!targetEl) continue;
			const t = rel(targetEl);
			const boxes = [
				...rowEls.filter((el) => (el.dataset.scope ?? null) === b.scope).map(rel),
				...extraEls
					.filter((el) => el.dataset.scopeBox === (b.scope ?? ''))
					.map(rel)
					.filter((x) => x.right > x.left)
			];
			// A body's lanes stay inside its for-each's frame (`.body` reserves the room, bodyLanes); past it, cramped.
			const frameEl = b.scope === null ? undefined : rowEls.find((el) => el.dataset.rowId === b.scope);
			const frame = frameEl ? rel(frameEl) : undefined;
			// IMM-3251: into End's side at its middle (a scope's Ends meet there on their shared lane), else into the row.
			// IMM-3276: a body's exit pip sits on its frame's border, so a lane does not run along the border to it: its last run
			// is above the pip (EXIT_ABOVE), then it drops into the pip's top, with an arrowhead.
			const exit = b.kind === 'end' && b.scope !== null;
			const ty = exit ? Math.max(y, t.top - EXIT_ABOVE) : b.kind === 'end' ? (t.top + t.bottom) / 2 : Math.min(Math.min(t.top + 20, (t.top + t.bottom) / 2) + (entry.get(b.key) ?? 0) * ENTRY, t.bottom - 4);
			const label = reach.get(sideKey(b));
			if (right) {
				const lane = Math.max(...boxes.map((x) => x.right), label === undefined ? -Infinity : label + LABEL_GAP) + ROOM + b.lane * LANE;
				if (base.width > 0 && lane > base.width - 2) fits = false;
				if (frame && lane > frame.right - 2) fits = false;
				out.push({ b, line: exit ? `M${sx} ${s.bottom}V${y}H${lane}V${ty}H${mid(t)}V${t.top}` : `M${sx} ${s.bottom}V${y}H${lane}V${ty}H${t.right}`, head: exit ? `M${mid(t)} ${t.top}l-4 -7h8z` : `M${t.right} ${ty}l7 -4v8z`, lx: within ? r.right - LABEL_GAP : r.right + LABEL_GAP, ly: y - 3, anchor: within ? 'end' : 'start' });
			} else {
				const lane = Math.min(...boxes.map((x) => x.left), label === undefined ? Infinity : label - LABEL_GAP) - ROOM - b.lane * LANE;
				if (base.width > 0 && lane < 2) fits = false;
				if (frame && lane < frame.left + 2) fits = false;
				out.push({ b, line: exit ? `M${sx} ${s.bottom}V${y}H${lane}V${ty}H${mid(t)}V${t.top}` : `M${sx} ${s.bottom}V${y}H${lane}V${ty}H${t.left}`, head: exit ? `M${mid(t)} ${t.top}l-4 -7h8z` : `M${t.left} ${ty}l-7 -4v8z`, lx: within ? r.left + LABEL_GAP : r.left - LABEL_GAP, ly: y - 3, anchor: within ? 'start' : 'end' });
			}
		}
		cramped = !fits;
		drawn = fits ? out : [];
	}

	/**
	 * IMM-3238: resolves once the cards' move animations end (or SETTLE_MS on). animate:flip moves a card by a transform,
	 * which getBoundingClientRect includes and a ResizeObserver never sees, so a measure during it draws to the old place.
	 */
	function settled(el: Element): Promise<unknown> {
		const anims = typeof el.getAnimations === 'function' ? el.getAnimations({ subtree: true }) : [];
		if (anims.length === 0) return Promise.resolve(false);
		return Promise.race([Promise.all(anims.map((a) => a.finished.catch(() => undefined))), new Promise((r) => setTimeout(r, SETTLE_MS))]).then(() => true);
	}

	$effect(() => {
		const now = drag ? [] : branchList;
		void shown;
		void phone;
		void bodyLanes;
		void exitRoom;
		let live = true;
		tick().then(() => {
			if (!live) return;
			measure(now);
			watchRows();
			if (list) settled(list).then((moved) => moved && live && measure(now));
		});
		return () => {
			live = false;
		};
	});

	let ro: ResizeObserver | undefined;
	const watched = new Set<Element>();
	/** IMM-3238: observe each row too, so a change of width alone (a card's, a group's) measures again. */
	function watchRows() {
		if (!ro || !wrap) return;
		const rows = new Set<Element>(wrap.querySelectorAll('[data-row-id]'));
		for (const el of watched) {
			if (rows.has(el)) continue;
			ro.unobserve(el);
			watched.delete(el);
		}
		for (const el of rows) {
			if (watched.has(el)) continue;
			ro.observe(el);
			watched.add(el);
		}
	}

	onMount(() => {
		if (typeof ResizeObserver === 'undefined' || !wrap) return;
		// IMM-3251: an edit that moves rows resizes the list while the cards' move animations run, so this measure may read
		// them mid-move: measure again once they end, as the effect does (a connector drawn over its own node blocked it).
		ro = new ResizeObserver(() => {
			measure(drag ? [] : branchList);
			measureBands();
			if (list) settled(list).then((moved) => moved && (measure(drag ? [] : branchList), measureBands()));
		});
		ro.observe(wrap);
		if (list) ro.observe(list);
		watchRows();
		return () => {
			cancelAutoScroll();
			ro?.disconnect();
			ro = undefined;
			watched.clear();
		};
	});

	/** IMM-3238: a connector's label, cut to fit its gap. */
	const short = (label: string) => (label.length > 16 ? `${label.slice(0, 15)}…` : label);

	/** IMM-3251: what a connector highlights: its target entry, or its scope's End (by connectKey). */
	const targetOf = (b: Branch) => b.target ?? connectKey({ end: b.scope });

	/** IMM-3238: a connector pointed at highlights its target card. */
	function hoverBranch(b: Branch, on: boolean) {
		if (on) branchView.hover = targetOf(b);
		else if (branchView.hover === targetOf(b)) branchView.hover = null;
	}

	/** IMM-3251 (run mode): whether the latest run took a route to this scope's End. */
	const endTaken = (scope: Scope) => branchList.some((b) => b.kind === 'end' && b.scope === scope && branchView.taken.has(b.key));

	/**
	 * A drag: of a step (`id` the step's), or IMM-3224 of a whole row (`id` the row's). `problem` is why the point is no
	 * target (moveProblem), shown under the ghost.
	 */
	type Drag = { kind: 'step' | 'row'; id: string; title: string; prompt: string; x: number; y: number; dx: number; dy: number; w: number; h: number; target: DropTarget | null; problem: string | null; zones: Snapshot };
	let drag = $state<Drag | null>(null);
	let list: HTMLOListElement | undefined = $state();

	/** What is drawn: the flow, or during a drag with a target, the flow as it would be after the drop. */
	const shown = $derived(!drag?.target ? flow : drag.kind === 'row' ? moveRow(flow, drag.id, drag.target) : moveStep(flow, drag.id, drag.target));

	/** IMM-3277: the sections as a drop would leave them, so the bands (and their labels) show which section it lands in. */
	const shownSections = $derived(
		drag?.target && (shown !== flow || (drag.target.kind === 'row' && drag.target.section !== undefined)) ? settleMove(sections, flow, shown, drag.kind === 'row' ? drag.id : drag.target.kind === 'row' ? placedRow(shown, drag.id) : null, drag.target.kind === 'row' ? drag.target.section : undefined) : sections
	);

	/** IMM-3259: the sections placed on the rows shown, and each band's top and height as measured (from its boundary line). */
	const bands = $derived(bandsOf(shown, shownSections));
	/** IMM-3268: the bands as drawn: with any section, the rows above the first are an initial section with a label. */
	const labelled = $derived(shownBands(shown, shownSections));
	const bandStarts = $derived(new Set(labelled.map((b) => b.rowId)));
	let bandBoxes = $state<Record<string, { top: number; height: number }>>({});

	/**
	 * IMM-3259: each band starts at a line across the gap above its first row (midway between the last row of the section
	 * before and this one) and runs to the next band's line, the last to the graph's end. The code is direction-neutral
	 * in what it reads: a start offset and a length along the flow, so a left-to-right layout would swap the axis.
	 */
	function measureBands() {
		if (!wrap) return;
		const base = wrap.getBoundingClientRect().top;
		const els = [...wrap.querySelectorAll<HTMLElement>('[data-row-id]')];
		const starts = labelled.map((b) => {
			const el = els.find((e) => e.dataset.rowId === b.rowId);
			if (!el) return 0;
			const prev = el.previousElementSibling?.getBoundingClientRect();
			const top = el.getBoundingClientRect().top;
			return (prev ? (prev.bottom + top) / 2 : top) - base;
		});
		const end = wrap.getBoundingClientRect().height;
		const next: Record<string, { top: number; height: number }> = {};
		labelled.forEach((b, i) => (next[b.section.key] = { top: starts[i], height: Math.max(0, (starts[i + 1] ?? end) - starts[i]) }));
		if (JSON.stringify(next) !== JSON.stringify(bandBoxes)) bandBoxes = next;
	}

	$effect(() => {
		void shown;
		void labelled;
		void phone;
		let live = true;
		tick().then(() => {
			if (!live) return;
			measureBands();
			if (list) settled(list).then((moved) => moved && live && measureBands());
		});
		return () => {
			live = false;
		};
	});

	/** IMM-3259: a top-level step's menu items for sections: start one here, or move a neighbouring boundary here. */
	function sectionItemsOf(rowId: string): { label: string; run: () => void }[] | undefined {
		if (!sectionOps || readonly || run) return undefined;
		const index = shown.rows.findIndex((r) => r.id === rowId);
		if (index < 0) return undefined;
		const here = bands.find((b) => b.index === index);
		const above = bandAt(bands, index);
		const below = bands.find((b) => b.index > index);
		const items: { label: string; run: () => void }[] = [];
		if (!here && sections.length < MAX_SECTIONS) items.push({ label: 'New section here', run: () => sectionOps.add(rowId) });
		if (above && !here) items.push({ label: `Start “${above.section.name}” here`, run: () => sectionOps.move(above.section.key, rowId) });
		if (below && !here) items.push({ label: `Start “${below.section.name}” here`, run: () => sectionOps.move(below.section.key, rowId) });
		return items;
	}

	const DRAG_AFTER = 4;

	/** What each fan-in rule does (IMM-3193), shown as its tooltip. */
	const WAIT_FOR_HINT: Record<WaitFor, string> = {
		all_succeed: 'Wait for every step; fail if any step failed',
		all_finish: 'Wait for every step; carry on even if some failed (fails only if every step failed)',
		first: 'Carry on with the first step to succeed; cancel the rest'
	};

	/**
	 * Where everything is now, relative to the graph, for the drag about to start. IMM-3224: rows carry their scope and
	 * bodies their boxes; a dragged row leaves out itself and all it holds, so it never lands in itself.
	 */
	function snapshot(kind: Drag['kind'], id: string): Snapshot {
		const base = list!.getBoundingClientRect();
		const box = (el: Element): Box => {
			const r = el.getBoundingClientRect();
			return { left: r.left - base.left, right: r.right - base.left, top: r.top - base.top, bottom: r.bottom - base.top };
		};
		const own = kind === 'row' ? [...list!.querySelectorAll<HTMLElement>('[data-row-id]')].find((r) => r.dataset.rowId === id) : undefined;
		const outside = (el: Element) => !own?.contains(el);
		const cards = [...list!.querySelectorAll<HTMLElement>('[data-step-id]')].filter((c) => c.dataset.stepId !== id && outside(c)).map((c) => ({ stepId: c.dataset.stepId!, box: box(c) }));
		const all = [...list!.querySelectorAll<HTMLElement>('[data-row-id]')];
		const top = all.filter((r) => !r.dataset.scope);
		// IMM-3277: a top-level row a section starts at: its section, where its label ends, and the section above it.
		const startOf = (r: HTMLElement): Partial<Snapshot['rows'][number]> => {
			const at = r.dataset.scope ? undefined : labelled.find((x) => x.rowId === r.dataset.rowId);
			const label = at ? wrap?.querySelector<HTMLElement>(`[data-band-label="${CSS.escape(at.section.key)}"]`) : null;
			if (!at || !label) return {};
			const prev = top[top.indexOf(r) - 1];
			const prevBox = prev ? box(prev) : undefined;
			const b = box(r);
			const centre = (b.top + b.bottom) / 2;
			const above = at.index > 0 ? bandAt(labelled, at.index - 1)?.section.key : undefined;
			return { section: at.section.key, labelBottom: clampLabelBottom(box(label).bottom, b.top, centre, prevBox ? (prevBox.top + prevBox.bottom) / 2 : undefined), ...(above !== undefined ? { above } : {}) };
		};
		const rows: Snapshot['rows'] = [];
		for (const r of all) {
			const b = box(r);
			const centre = (b.top + b.bottom) / 2;
			const holdsOther = r.dataset.foreach !== undefined || [...r.querySelectorAll<HTMLElement>('[data-step-id]')].some((c) => c.dataset.stepId !== id);
			if (outside(r) && holdsOther) rows.push({ rowId: r.dataset.rowId!, centre, ...(r.dataset.scope ? { scope: r.dataset.scope } : {}), ...startOf(r) });
			else if (!r.dataset.scope && (r === own || outside(r))) {
				// The dragged row (or the one holding only the dragged step) is no target itself, but where it starts a section both
				// sides of its label stay: a drop there goes before the row after it.
				const at = startOf(r);
				if (at.section === undefined) continue;
				const next = all.slice(all.indexOf(r) + 1).find((n) => !n.dataset.scope && !r.contains(n));
				rows.push({ rowId: next?.dataset.rowId ?? null, centre, ...at });
			}
		}
		const bodies = [...list!.querySelectorAll<HTMLElement>('[data-body]')].filter(outside).map((b) => ({ scope: b.dataset.body!, box: box(b), depth: Number(b.dataset.depth) }));
		return { cards, rows, bodies, width: base.width };
	}

	// A press, before it becomes a drag (a mouse must move a few pixels first, so a click still edits).
	let press: { id: string; x: number; y: number; el: HTMLElement } | null = null;
	let swallowClick = false;
	/** IMM-3251: the pointer of the press or drag under way (a card's, or an output node's); any other pointer's moves and ups are ignored. */
	let pointerId: number | null = null;

	/** IMM-3201: the page's registry of a name in progress (an added outcome, field or input). */
	const naming = getContext<Naming | undefined>(NAMING);

	function begin(e: PointerEvent, id: string, el: HTMLElement, kind: Drag['kind'] = 'step') {
		// IMM-3201: the grip keeps focus, so a name being given to an added item is finished first (its own undo entry,
		// before the drop's), and drawn before the drag measures where everything is.
		if (naming) {
			naming.finish();
			flushSync();
		}
		// IMM-3224: a step at any depth, or a container.
		const step = kind === 'step' ? flowSteps(flow).find((s) => s.id === id) : undefined;
		const row = kind === 'row' ? allRows(flow.rows).find((r) => r.id === id) : undefined;
		if (!step && !row) return;
		const r = el.getBoundingClientRect();
		const title = step ? step.title || UNTITLED : containerName(row!);
		pointerId = e.pointerId;
		drag = { kind, id, title, prompt: step?.prompt ?? '', x: e.clientX, y: e.clientY, dx: e.clientX - r.left, dy: e.clientY - r.top, w: Math.min(r.width, 320), h: r.height, target: null, problem: null, zones: snapshot(kind, id) };
		press = null;
	}

	function cellDown(e: PointerEvent, id: string) {
		if (readonly || e.pointerType !== 'mouse' || e.button !== 0 || drag) return;
		const t = e.target as HTMLElement;
		// IMM-3251: an output node's press is a connection, not a card drag.
		if (t.closest('input, textarea, .actions, [data-testid="output-node"]')) return;
		press = { id, x: e.clientX, y: e.clientY, el: e.currentTarget as HTMLElement };
		pointerId = e.pointerId;
	}

	function gripDown(e: PointerEvent, id: string) {
		e.preventDefault();
		e.stopPropagation();
		const cell = (e.currentTarget as HTMLElement).closest<HTMLElement>('[data-step-id]');
		if (cell) begin(e, id, cell);
	}

	/** IMM-3224: a container's grip, which drags its whole row. */
	function rowGripDown(e: PointerEvent, rowId: string) {
		e.preventDefault();
		e.stopPropagation();
		const el = (e.currentTarget as HTMLElement).closest<HTMLElement>('[data-row-id]');
		if (el) begin(e, rowId, el, 'row');
	}

	/** IMM-3224: a container's name, for its grip and its ghost. */
	const containerName = (row: Row): string =>
		row.forEach ? row.forEach.name : row.repeat ? `Repeat of ${row.steps.length} ${row.steps.length === 1 ? 'step' : 'steps'}` : `Group of ${row.steps.length} steps`;

	function move(e: PointerEvent) {
		if (pointerId !== null && e.pointerId !== pointerId) return;
		// IMM-3251: a move with the button up is a press or drag whose release was lost (let go outside the window, say).
		if ((e.buttons & 1) === 0) {
			if (connectPress || connecting?.mode === 'drag') return stopConnect();
			if (press || drag) return end(false);
		}
		if (connectMove(e)) return;
		if (press && !drag) {
			if (Math.hypot(e.clientX - press.x, e.clientY - press.y) < DRAG_AFTER) return;
			begin(e, press.id, press.el);
		}
		if (!drag) return;
		e.preventDefault();
		drag.x = e.clientX;
		drag.y = e.clientY;
		const base = list!.getBoundingClientRect();
		const next = targetAt(drag.zones, e.clientX - base.left, e.clientY - base.top, drag.kind === 'row');
		// IMM-3224: a place the move may not go (too deep, or its own body) is no target; the hint says why.
		const problem = next ? moveProblem(flow, drag.kind === 'row' ? { rowId: drag.id } : { stepId: drag.id }, next) : null;
		const target = problem ? null : next;
		if (JSON.stringify(target) !== JSON.stringify(drag.target)) drag.target = target;
		if (problem !== drag.problem) drag.problem = problem;
	}

	function end(commit: boolean, e?: PointerEvent) {
		if (e && pointerId !== null && e.pointerId !== pointerId) return;
		if (connectEnd(commit, e)) return;
		press = null;
		pointerId = null;
		if (!drag) return;
		const d = drag;
		drag = null;
		swallowClick = true;
		setTimeout(() => (swallowClick = false), 0);
		if (commit && d.target) (d.kind === 'row' ? onmoverow?.(d.id, d.target) : onmove(d.id, d.target));
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Escape' && (connecting || connectPress)) {
			e.preventDefault();
			stopConnect();
			return;
		}
		if (e.key === 'Escape' && drag) {
			e.preventDefault();
			end(false);
		}
	}

	/**
	 * IMM-3251: an output being connected by pointing: dragged from its node (`drag`), or picked by a tap (`tap`, touch).
	 * `results` is what each target would set, worked out when it starts; `over` the target under the pointer, with what
	 * it would set; `from` and `to` the live connector's ends, relative to the graph.
	 */
	type Connecting = {
		src: ConnectSource;
		stepId: string;
		mode: 'drag' | 'tap';
		results: Map<string, ConnectResult>;
		over: { key: string; result: ConnectResult } | null;
		from: { x: number; y: number };
		to: { x: number; y: number } | null;
		/** Where the pointer is, for the hint beside it. */
		px: number;
		py: number;
		/** Tap mode: why the last tap picked nothing. */
		problem: string;
	};
	let connecting = $state<Connecting | null>(null);
	/** IMM-3251: a press on an output node, before it moves far enough to be a drag (else it is a click: the menu). */
	let connectPress: { src: ConnectSource; x: number; y: number } | null = null;
	/** IMM-3251: how far a press moves before it is a drag rather than a click. */
	const CONNECT_AFTER = 6;
	/** IMM-3251: the last reconnect, in words, for the live region. */
	let announce = $state('');

	branchView.connect = {
		press: (e, src) => {
			if (readonly || drag || connecting) return;
			connectPress = { src, x: e.clientX, y: e.clientY };
			pointerId = e.pointerId;
		},
		pick: (src) => {
			if (readonly || drag) return;
			startConnect(src, 'tap');
		}
	};

	/** IMM-3251: what every step, for-each and End of the flow would set for this step's output. */
	function connectResults(stepId: string): Map<string, ConnectResult> {
		const out = new Map<string, ConnectResult>();
		const add = (t: ConnectTarget) => out.set(connectKey(t), connectThen(flow, stepId, t));
		add({ end: null });
		for (const st of flowSteps(flow)) add({ step: st.id });
		for (const r of allRows(flow.rows)) {
			if (!r.forEach) continue;
			add({ row: r.id });
			add({ end: r.id });
		}
		return out;
	}

	/** IMM-3251: the element under a pointer: the one at its point (a pen's events go to the node it pressed), else its target. */
	const under = (e: PointerEvent): EventTarget | null => (typeof document.elementFromPoint === 'function' ? document.elementFromPoint(e.clientX, e.clientY) : null) ?? e.target;

	/** IMM-3251: the target an element is in: a scope's End, a step's card, or a row (a for-each, or a group's frame). */
	function connectTargetOf(el: EventTarget | null): ConnectTarget | null {
		if (!(el instanceof Element) || !list?.contains(el)) return null;
		const endEl = el.closest<HTMLElement>('[data-end]');
		if (endEl) return { end: endEl.dataset.end || null };
		const cell = el.closest<HTMLElement>('[data-step-id]');
		if (cell?.dataset.stepId) return { step: cell.dataset.stepId };
		const row = el.closest<HTMLElement>('[data-row-id]');
		return row?.dataset.rowId ? { row: row.dataset.rowId } : null;
	}

	const resultOf = (c: Connecting, t: ConnectTarget): ConnectResult => c.results.get(connectKey(t)) ?? connectThen(flow, c.stepId, t);

	/** IMM-3251: a target's state while connecting: one the output may take (`ok`), under the pointer (`over`), or refused there (`no`). */
	function connectState(key: string): 'ok' | 'over' | 'no' | undefined {
		if (!connecting) return undefined;
		const over = connecting.over?.key === key;
		if (over) return 'then' in connecting.over!.result ? 'over' : 'no';
		const r = connecting.results.get(key);
		return r && 'then' in r ? 'ok' : undefined;
	}

	function startConnect(src: ConnectSource, mode: Connecting['mode']) {
		// IMM-3201: a name being given to an added item is finished first, its own undo entry before the reconnect's.
		if (naming) {
			naming.finish();
			flushSync();
		}
		const { stepId } = parseRoute(src.route);
		const base = wrap!.getBoundingClientRect();
		const r = src.el.getBoundingClientRect();
		connecting = { src, stepId, mode, results: connectResults(stepId), over: null, from: { x: (r.left + r.right) / 2 - base.left, y: (r.top + r.bottom) / 2 - base.top }, to: null, px: 0, py: 0, problem: '' };
		branchView.connecting = src.route;
	}

	function stopConnect() {
		cancelAutoScroll();
		pointerId = null;
		connectPress = null;
		connecting = null;
		branchView.connecting = null;
	}

	/** IMM-3251: a connect under way ends when the flow changes (an undo, say): the targets it worked out may be stale. */
	$effect(() => {
		void flow;
		if (untrack(() => connecting || connectPress)) untrack(stopConnect);
	});

	/**
	 * IMM-3251: sets the output's target, unless it is where it goes already; one call, so one undo entry. `result` is
	 * worked out from the flow as it is now, not when the connect started.
	 */
	function connectTo(c: Connecting, result: ConnectResult): boolean {
		if (!('then' in result)) return false;
		stopConnect();
		if (thenValue(result.then) === thenValue(c.src.value)) return true;
		const words = goesTo(flow, c.stepId, result.then);
		c.src.onthen(result.then);
		say(`${c.src.name} now ${words}`);
		return true;
	}

	/** IMM-3251: says a reconnect in the live region: cleared first, so the same words twice are said twice. */
	async function say(words: string) {
		announce = '';
		await tick();
		announce = words;
	}

	/** IMM-3251: a pointer move while an output node is pressed or dragged; true when it was one. */
	function connectMove(e: PointerEvent): boolean {
		if (connectPress && !connecting) {
			if (Math.hypot(e.clientX - connectPress.x, e.clientY - connectPress.y) < CONNECT_AFTER) return true;
			const src = connectPress.src;
			connectPress = null;
			startConnect(src, 'drag');
		}
		if (connecting?.mode !== 'drag') return false;
		e.preventDefault();
		const base = wrap!.getBoundingClientRect();
		connecting.to = { x: e.clientX - base.left, y: e.clientY - base.top };
		connecting.px = e.clientX;
		connecting.py = e.clientY;
		overTarget(connectTargetOf(under(e)));
		wantAutoScroll();
		return true;
	}

	/** IMM-3251: the target under the pointer, as the connect state holds it. */
	function overTarget(t: ConnectTarget | null) {
		if (!connecting) return;
		const key = t ? connectKey(t) : null;
		if (key !== (connecting.over?.key ?? null)) connecting.over = t ? { key: key!, result: resultOf(connecting, t) } : null;
	}

	/**
	 * IMM-3272: while a connector is dragged, the pointer near the top or bottom of the graph's scroll box scrolls it, a
	 * frame at a time, faster nearer the edge. The pointer does not move while it scrolls, so each frame also works out
	 * the line's end and the target under the pointer again.
	 */
	let scrollFrame = 0;

	function cancelAutoScroll() {
		if (scrollFrame) cancelAnimationFrame(scrollFrame);
		scrollFrame = 0;
	}

	function scrollSpeed(): number {
		if (connecting?.mode !== 'drag' || !wrap) return 0;
		const { top, bottom } = visibleSpan(scrollParent(wrap));
		return edgeSpeed(connecting.py, top, bottom);
	}

	function wantAutoScroll() {
		if (!scrollFrame && scrollSpeed() !== 0) scrollFrame = requestAnimationFrame(autoScrollStep);
	}

	function autoScrollStep() {
		scrollFrame = 0;
		const speed = scrollSpeed();
		if (speed === 0 || !connecting || !wrap) return;
		scrollParent(wrap).scrollTop += speed;
		const base = wrap.getBoundingClientRect();
		connecting.to = { x: connecting.px - base.left, y: connecting.py - base.top };
		if (typeof document.elementFromPoint === 'function') overTarget(connectTargetOf(document.elementFromPoint(connecting.px, connecting.py)));
		scrollFrame = requestAnimationFrame(autoScrollStep);
	}

	/** IMM-3251: the pointer let go (or cancelled) while an output node is pressed or dragged; true when it was one. */
	function connectEnd(commit: boolean, e?: PointerEvent): boolean {
		if (connectPress && !connecting) {
			// A press that never moved: the click that follows opens the node's menu.
			connectPress = null;
			pointerId = null;
			return true;
		}
		if (connecting?.mode !== 'drag') return false;
		const c = connecting;
		const t = commit && e ? connectTargetOf(under(e)) : null;
		stopConnect();
		swallowClick = true;
		setTimeout(() => (swallowClick = false), 0);
		if (t) connectTo(c, connectThen(flow, c.stepId, t));
		return true;
	}

	/** IMM-3251: a tap while choosing by tapping: a target it may take sets it; one it may not says why. */
	function tapPick(el: EventTarget | null) {
		const c = connecting;
		if (!c) return;
		const t = connectTargetOf(el);
		if (!t) {
			c.problem = `Tap a highlighted step or ${scopeOfStep(flow, c.stepId) === null ? 'End' : 'Item done'}, or Cancel.`;
			return;
		}
		const r = connectThen(flow, c.stepId, t);
		if (!connectTo(c, r)) c.problem = 'problem' in r ? r.problem : '';
	}

	/** IMM-3251: the window lost focus mid-press or mid-drag, so its release may never come: cancel it. */
	function blur() {
		stopConnect();
		end(false);
	}

	/** IMM-3194: give a Repeat's last step the outcomes Done and Try again, and pick Done, as one flow edit. */
	function giveOutcomes(row: Row) {
		// One edit, so a future undo is one step.
		ongiveoutcomes(row.id);
	}

	/** The click that ends a mouse drag must not also start editing what it was over. */
	function click(e: MouseEvent) {
		// IMM-3251: choosing by tapping: a tap in the graph picks what it lands on, and does nothing else; a tap anywhere
		// else but the banner cancels, and does what it would have.
		if (connecting?.mode === 'tap') {
			const el = e.target instanceof Element ? e.target : null;
			if (el && list?.contains(el)) {
				e.preventDefault();
				e.stopPropagation();
				tapPick(el);
				return;
			}
			if (!el?.closest('[data-connect-banner]')) stopConnect();
		}
		if (swallowClick) {
			e.preventDefault();
			e.stopPropagation();
			swallowClick = false;
		}
	}
</script>

<svelte:window onpointermove={move} onpointerup={(e) => end(true, e)} onpointercancel={(e) => end(false, e)} onblur={blur} onkeydown={key} onclickcapture={click} />

{#snippet rowGrip(row: Row)}
	<!-- IMM-3224: drags the whole container, into a body or out of one. -->
	{#if !readonly && onmoverow}
		<button type="button" class="row-grip" aria-label="Drag {containerName(row)} to move it" onpointerdown={(e) => rowGripDown(e, row.id)}>
			<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><circle cx="6" cy="4" r="1.3" /><circle cx="10" cy="4" r="1.3" /><circle cx="6" cy="8" r="1.3" /><circle cx="10" cy="8" r="1.3" /><circle cx="6" cy="12" r="1.3" /><circle cx="10" cy="12" r="1.3" /></svg>
		</button>
	{/if}
{/snippet}

{#snippet adds(scope: Scope, name: string | undefined, after: Row | undefined)}
	<!-- IMM-3224: the add button of a scope; in a body it names it, so each reads apart. IMM-3252: one '+', adding a
	     regular step; its type selector makes it a gate or a Workflow step. -->
	<li class="add-item" class:no-entry={!!after && !fallsThrough(after)} style:--room-above={roomAbove(after?.id)} data-scope-box={scope ?? ''}>
		<button type="button" class="add" aria-label={name ? `Add a step to ${name}` : 'Add a step'} title="Add a step" onclick={() => onadd(scope)}>
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M8 3v10M3 8h10" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" /></svg>
		</button>
		{#if scope === null && sectionOps && sections.length < MAX_SECTIONS}
			<!-- IMM-3259: a new step at the end that starts a new section. -->
			<button type="button" class="add add-section" aria-label="Add a section with a new step" title="Add a section" onclick={() => sectionOps.addAtEnd()}>+ Section</button>
		{/if}
	</li>
{/snippet}

{#snippet endNode(scope: Scope, after: Row | undefined)}
	<!-- IMM-3251: where the scope's run (in a body, the item) ends, drawn like Start; outputs that end connect to it. -->
	{@const key = connectKey({ end: scope })}
	<li class="end-item" class:exit={scope !== null} class:no-entry={!!after && !fallsThrough(after)} data-testid="flow-end" data-scope-box={scope ?? ''} style:--room-above={readonly ? roomAbove(after?.id) : undefined} style:--exit-shift={scope === null ? undefined : `${bodyShift(scope)}px`}>
		{#if scope === null}
			<div class="start end" data-end="" class:branch-target={branchView.hover === key} data-connect={connectState(key)} data-taken={endTaken(scope) ? '' : undefined}>End</div>
		{:else}
			<!-- IMM-3276: a body's end is the for-each's exit, a pip centred on the frame's bottom border, on the line that goes on below. -->
			<div class="start end exit" role="img" aria-label="Item done: on to the next item, then after the loop" title="Item done: on to the next item, then after the loop" data-end={scope} class:branch-target={branchView.hover === key} data-connect={connectState(key)} data-taken={endTaken(scope) ? '' : undefined}></div>
		{/if}
	</li>
{/snippet}

{#snippet rowItems(rows: Row[], scope: Scope, depth: number)}
	{#each rows as row, i (row.id)}
		{@const fe = row.forEach}
		{@const rp = fe ? undefined : row.repeat}
		{@const group = !fe && !rp && row.steps.length > 1}
		{@const until = rp ? untilOf(row) : null}
		{@const choices = rp ? untilChoices(row) : []}
		{@const lastTitle = (rp && repeatLast(row)?.title) || UNTITLED}
		{@const loopRoute = rp && row.steps.length > 0 ? { first: row.steps[0].id, name: row.steps[0].title.trim() || UNTITLED, until: until?.id ?? null } : undefined}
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
			class:no-entry={i > 0 && !fallsThrough(rows[i - 1])}
			data-row-id={row.id}
			data-scope={scope ?? undefined}
			style:--room-above={scope === null && bandStarts.has(row.id) ? `max(3.5rem, ${roomAbove(rows[i - 1]?.id) ?? '0px'})` : roomAbove(rows[i - 1]?.id)}
			data-foreach={fe ? '' : undefined}
			data-repeat={rp ? '' : undefined}
			data-mode={group ? mode : undefined}
			class:branch-target={branchView.hover === row.id}
			data-branch-target={branchView.hover === row.id ? '' : undefined}
			data-connect={connectState(row.id)}
			aria-label={fe
				? `For each item of ${listName}`
				: rp
					? `Repeat of ${row.steps.length} ${row.steps.length === 1 ? 'step' : 'steps'} until ${until?.label || 'an output is picked'}, then back to ${row.steps[0]?.title || UNTITLED}`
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
						{#if rowRun.items && rowRun.items.total > 0}{rowRun.items.finished} of {rowRun.items.total} items done{#if rowRun.items.failed > 0}<span class="frame-sep" aria-hidden="true">·</span>{rowRun.items.failed} failed{/if}{:else}{rowRun.card.label}{/if}{#if rowRun.items?.yields !== undefined}<span class="frame-sep" aria-hidden="true">·</span><span data-testid="frame-run-yields">{rowRun.items.yields} {rowRun.items.yields === 1 ? 'yield' : 'yields'}</span>{/if}{#if rowRun.waiting}<span class="frame-sep" aria-hidden="true">·</span>{#if run?.runHref}<a class="frame-link" href={run.runHref(rowRun.waiting.runID)} data-testid="frame-run-waiting">Item {rowRun.waiting.index + 1} needs an answer</a>{:else}<span data-testid="frame-run-waiting">Item {rowRun.waiting.index + 1} needs an answer</span>{/if}{/if}
					</span>
				{:else if rowRun.kind === 'repeat' && rowRun.rounds > 0}
					<span class="frame-run" data-run-state={rowRun.state ?? 'running'} data-testid="frame-run">Round {rowRun.rounds} of at most {MAX_REPEATS}</span>
				{/if}
			{/if}
			{#if fe}
				<div class="group-label foreach-label" class:missing={!source} role="group" aria-label="For each settings" data-search={searchMark(rowKey(row.id), false)} data-search-key={search ? rowKey(row.id) : undefined}>
					<span class="fe-glyph" aria-hidden="true">⟳</span>
					{@render rowGrip(row)}
					<span>For each</span>
					<span class="fe-list" title={source ? `${source.field.label}, from ${source.step.title || UNTITLED}` : 'The list this ran over is gone, or is no longer a list'}>{source?.field.label || 'missing list'}</span>
					<select aria-label="Items at a time" value={fe.concurrency} disabled={readonly} onchange={(e) => onrowchange(row.id, { forEach: { ...fe, concurrency: Number(e.currentTarget.value) } })}>
						{#each Array.from({ length: MAX_CONCURRENCY }, (_, i) => i + 1) as n (n)}<option value={n}>{n} at a time</option>{/each}
					</select>
					{#if scope !== null}
						<!-- IMM-3228: a nested for-each may yield its own output to the for-each around it. -->
						{#if !readonly && onrowyield}
							<YieldToggle on={fe.yield === true} name={fe.name.trim() || 'For each'} what="for-each" ontoggle={(on) => onrowyield(row.id, on)} />
						{:else if fe.yield}
							<YieldMark />
						{/if}
					{/if}
					<!-- IMM-3213: no removing while read-only (run mode locks the graph). -->
					{#if !readonly}
						<button type="button" class="fe-remove" aria-label="Remove for each over {listName}" onclick={() => onremoveforeach(row.id)}>
							<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
						</button>
					{/if}
				</div>
				<!-- IMM-3225: a call form loaded as its one-step body draws as the call form, as before. -->
				{@const view = callFormView({ ...row, forEach: fe })}
				{@const body = bodyOf(view.forEach)}
				{@const callForm = body.length === 0 && view.forEach.workflowId !== null}
				{@const yielded = yieldNames(view.forEach)}
				<!-- IMM-3191: the engine's only fan-in for a for-each (ADR 0005 D7), so no picker. IMM-3228: a body's output is
				     its yields, so what yields is said here (a call form's output is its items). -->
				<p class="join-label">
					<span title="After an item fails no more start, and the for-each fails">Continue when all succeed</span>
					{#if !callForm}
						<span class="frame-sep" aria-hidden="true">·</span>
						{#if yielded.length > 0}
							<span class="fe-yields" data-testid="foreach-yields" title="Each finished execution of {yielded.join(', ')} adds to the for-each's output">Yields: {yielded.join(', ')}</span>
						{:else}
							<span class="fe-yields none" data-testid="foreach-yields" title="Mark a step in the body Yield to add its output to the for-each's output">Yields nothing</span>
						{/if}
					{/if}
				</p>
				<!-- IMM-3224: the body as a nested flow; the call form (IMM-3191) shows as its one Workflow card (ADR 0006 3.6). -->
				<div class="body" data-body={row.id} data-depth={depth + 1} data-testid="foreach-body-flow" style:padding-left={lanePad(bodyLanes.get(row.id)?.left, bodyLanes.get(row.id)?.leftLabel)} style:padding-right={lanePad(bodyLanes.get(row.id)?.right, bodyLanes.get(row.id)?.rightLabel)}>
					<ol class="flow nested" aria-label="Steps of {fe.name}, run for each item of {listName}">
						{#if rowRun?.kind === 'foreach' && rowRun.key && rowRun.items && rowRun.items.list.length > 0 && run?.onitem}
							<!-- IMM-3229: the items, one pill each; the selected item's child run is what the body's cards show. -->
							{@const key = rowRun.key}
							{@const pick = run.onitem}
							<li class="fe-items">
								<ItemStrip items={rowRun.items.list} selected={rowRun.selected} label="Items of {fe.name}" {phone} onselect={(i) => pick(key, i)} />
							</li>
						{/if}
						{#if rowRun?.kind === 'foreach' && rowRun.selected !== undefined}
							{@const picked = rowRun.items?.list.find((i) => i.index === rowRun.selected)}
							{@const why = picked?.runID ? run?.childErrors?.[picked.runID] : undefined}
							{#if picked && why}
								<!-- IMM-3229: the selected item's run could not be read, so its cards are not shown. -->
								<li class="fe-note"><p class="fe-warning" role="alert" data-testid="child-run-error">Couldn't read item {picked.index + 1}'s run. {why}</p></li>
							{/if}
						{/if}
						<li class="start-item" data-testid="flow-node" data-kind="start">
							<div class="start">Start</div>
						</li>
						{#if body.length > 0}
							{#if warning}<li class="fe-note"><p class="fe-warning" role="alert">{warning} A for-each runs whatever output is chosen, so it needs a list every output has.</p></li>{/if}
							{@render rowItems(body, row.id, depth + 1)}
						{:else}
							{#if !callForm && !readonly}
								<li class="row drop-empty" data-testid="body-drop" class:over={drag?.target?.kind === 'row' && drag.target.scope === row.id}>Drop steps here</li>
							{/if}
							{@const call = rowRun?.kind === 'foreach' ? rowRun.call : undefined}
							<li class="row call">
								<ForEachBody rowId={row.id} forEach={view.forEach} {warning} {calls} {readonly} onunyield={!readonly && onunyieldcall ? () => onunyieldcall(row.id) : undefined} run={call ? { index: call.index, status: call.status, href: call.runID ? run?.runHref?.(call.runID) : undefined } : undefined} onpick={(next) => onrowchange(row.id, { forEach: view.pick(next) })} />
							</li>
						{/if}
						{#if !readonly}{@render adds(row.id, fe.name, body.at(-1))}{/if}
						{@render endNode(row.id, body.at(-1))}
					</ol>
				</div>
			{/if}
			{#if rp}
				<!-- IMM-3194: what the loop stops on, one of its last step's outcomes; the engine's cap is fixed. -->
				<div class="group-label repeat-label" class:missing={!until} role="group" aria-label="Repeat settings" data-search={searchMark(rowKey(row.id), false)} data-search-key={search ? rowKey(row.id) : undefined}>
					{@render rowGrip(row)}
					<span class="rp-glyph" aria-hidden="true">↻</span>
					<span>Repeat until</span>
					{#if choices.length > 0}
						<select aria-label="Repeat until" value={until?.id ?? ''} disabled={readonly} onchange={(e) => onrowchange(row.id, { repeat: { untilOutcomeId: e.currentTarget.value || null } })}>
							{#if !until}<option value="" disabled>pick an output</option>{/if}
							{#each choices as o (o.id)}<option value={o.id}>{o.label?.trim() || 'Unnamed output'}</option>{/each}
						</select>
					{:else}
						<span class="rp-need">give {lastTitle} outputs</span>
						{#if !readonly}
							<button type="button" class="rp-give" aria-label="Give {lastTitle} the outputs Done and Try again" onclick={() => giveOutcomes(row)}>Add outputs</button>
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
				<div class="group-label" role="group" aria-label="How this group runs" data-search={searchMark(rowKey(row.id), false)} data-search-key={search ? rowKey(row.id) : undefined}>
					{@render rowGrip(row)}
					<button type="button" class="mode" aria-pressed={mode === 'parallel'} aria-label="Parallel" disabled={readonly} title="Parallel: run these steps at the same time" onclick={() => onrowchange(row.id, { mode: 'parallel' })}>⇉</button>
					<!-- IMM-3193: a sequential group has no fan-in, so it drops the rule. -->
					<button type="button" class="mode" aria-pressed={mode === 'sequential'} aria-label="Sequential" disabled={readonly} title="Sequential: run these steps one after another, left to right" onclick={() => onrowchange(row.id, { mode: 'sequential', waitFor: undefined, joinYield: undefined })}>→</button>
					{#if scope !== null && mode === 'parallel'}
						<!-- IMM-3228: in a body, a parallel group's join may yield its branch summary. -->
						{#if !readonly && onrowyield}
							<YieldToggle on={row.joinYield === true} name="the join of {row.steps.map((s) => s.title.trim() || UNTITLED).join(', ')}" what="join" ontoggle={(on) => onrowyield(row.id, on)} />
						{:else if row.joinYield}
							<YieldMark />
						{/if}
					{/if}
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
				<div class="cell" class:branch-target={branchView.hover === step.id} data-branch-target={branchView.hover === step.id ? '' : undefined} data-connect={connectState(step.id)} data-testid="flow-node" data-kind="step" data-step-id={step.id} data-search={searchMark(stepKey(step.id), true)} data-search-key={search ? stepKey(step.id) : undefined} onpointerdown={(e) => cellDown(e, step.id)} animate:flip={{ duration: 160 }}>
					{#if group && mode === 'parallel'}<span class="fork" aria-hidden="true"></span>{/if}
					{#if lifted && drag?.target}
						<div class="slot" data-slot style:width="{drag.w}px" style:height="{drag.h}px" aria-hidden="true"></div>
					{:else}
						<div class="card-wrap" class:lifted>
							{#if isWorkflowStep(step)}
								<!-- IMM-3227: a Workflow step: picker, preview, input mapping and answers. -->
								<WorkflowStepCard {step} {readonly} {calls} inBody={scope !== null} callForm={scope !== null && step.id === callKey(scope)} onyield={onyield && scope !== null ? (on) => onyield(step.id, on) : undefined} onkind={onkind && !readonly ? (k) => onkind(step.id, k) : undefined} onchange={(c, unnamed) => onchange(step.id, c, unnamed)} ondelete={() => ondelete(step.id)} ondragstart={(e) => gripDown(e, step.id)} thens={onthen ? thenChoices(flow, step.id) : undefined} ownThens={onthen ? (canRouteAny(flow, step.id) ? thenChoices(flow, step.id) : []) : undefined} repeatRoute={repeatLast(row)?.id === step.id ? loopRoute : undefined} onthen={onthen ? (o, t) => onthen(step.id, o, t) : undefined} />
							{:else}
							<StepCard {step} {readonly} onkind={onkind && !readonly && !run ? (k) => onkind(step.id, k) : undefined} run={run?.graph.cards[step.id]} now={run?.now} runMenu={run?.menu} streaming={run?.streaming !== undefined && run.streaming === step.id && run.graph.cards[step.id]?.runID === run.streamingRun} onchange={(c, unnamed) => onchange(step.id, c, unnamed)} ondelete={() => ondelete(step.id)} ondragstart={(e) => gripDown(e, step.id)} onforeach={canAddForEach(flow, step.id) ? (fieldId) => onforeach(step.id, fieldId) : undefined} onrepeat={onrepeat && canRepeat(flow, step.id) ? () => onrepeat(step.id) : undefined} sectionItems={scope === null ? sectionItemsOf(row.id) : undefined} onyield={onyield && scope !== null ? (on) => onyield(step.id, on) : undefined} repeats={rp !== undefined && repeatLast(row)?.id === step.id} thens={onthen ? thenChoices(flow, step.id) : undefined} ownThens={onthen ? (canRouteAny(flow, step.id) ? thenChoices(flow, step.id) : []) : undefined} repeatRoute={repeatLast(row)?.id === step.id ? loopRoute : undefined} onthen={onthen ? (o, t) => onthen(step.id, o, t) : undefined} />
							{/if}
						</div>
					{/if}
					{#if group && mode === 'parallel'}<span class="join" aria-hidden="true"></span>{/if}
				</div>
			{/each}
		</li>
	{/each}
{/snippet}

<div class="graph" bind:this={wrap} data-branches-cramped={cramped ? '' : undefined} data-run-shown={run ? '' : undefined}>
	<!-- IMM-3259: the sections: a full-width band behind the rows from its boundary line to the next one, and its name over them. -->
	<div class="bands" aria-hidden="true">
		{#each labelled as b (b.section.key)}
			<div class="band" data-testid="section-band" data-color={b.section.color} style:--tone="var(--tone-{b.section.color})" style:top="{bandBoxes[b.section.key]?.top ?? 0}px" style:height="{bandBoxes[b.section.key]?.height ?? 0}px"></div>
		{/each}
	</div>
	<div class="band-labels">
		{#each labelled as b (b.section.key)}
			<div class="band-label" data-band-label={b.section.key} style:top="{(bandBoxes[b.section.key]?.top ?? 0) + 4}px" data-search={searchMark(sectionKey(b.section.key), false)} data-search-key={search ? sectionKey(b.section.key) : undefined}>
				<SectionLabel
					section={b.section}
					editable={!!sectionOps && !readonly && !run}
					autofocus={sectionFocus === b.section.key}
					onrename={(name) => sectionOps?.rename(b.section.key, name)}
					onrecolor={(color) => sectionOps?.recolor(b.section.key, color)}
					removable={b.section.key !== INITIAL_KEY}
					onremove={() => sectionOps?.remove(b.section.key)}
				/>
			</div>
		{/each}
	</div>
	<ol class="flow" class:dragging={drag !== null} class:connecting={connecting !== null} aria-label="Workflow steps" bind:this={list}>
		<li class="start-item" data-testid="flow-node" data-kind="start" data-start>
			<div class="start">Start</div>
		</li>
		{@render rowItems(shown.rows, null, 0)}
		{#if !readonly}{@render adds(null, undefined, shown.rows.at(-1))}{/if}
		{@render endNode(null, shown.rows.at(-1))}
	</ol>
	{#if drawn.length > 0}
		<!-- IMM-3238: the branches; decorative, since each output node says the same to a keyboard and a screen reader (IMM-3250). -->
		<svg class="branches" aria-hidden="true" data-testid="branches">
			{#each drawn as d (d.b.key)}
				<!-- svelte-ignore a11y_no_static_element_interactions -->
				<g
					class="branch {d.b.kind}"
					class:taken={branchView.taken.has(d.b.key)}
					class:hovered={branchView.hover === targetOf(d.b)}
					data-branch={d.b.key}
					data-kind={d.b.kind}
					data-lane={d.b.lane}
					data-target={d.b.target ?? undefined}
					data-taken={branchView.taken.has(d.b.key) ? '' : undefined}
					onpointerenter={() => hoverBranch(d.b, true)}
					onpointerleave={() => hoverBranch(d.b, false)}
				>
					<path class="hit" d={d.line} />
					<path class="line" d={d.line} />
					<path class="head" d={d.head} />
					<!-- IMM-3251: End is a node the connector reaches, so its label is the output's name alone, as a jump's. -->
					{#if d.b.label}
						<text class="label" x={d.lx} y={d.ly} text-anchor={d.anchor}>{short(d.b.label)}</text>
					{/if}
				</g>
			{/each}
		</svg>
	{/if}
	{#if connecting?.mode === 'drag' && connecting.to}
		<!-- IMM-3251: the live connector, from the node being dragged to the pointer. -->
		<svg class="connect-line" aria-hidden="true" data-testid="connect-line" data-state={connecting.over ? ('then' in connecting.over.result ? 'ok' : 'no') : undefined}>
			<path d="M{connecting.from.x} {connecting.from.y}L{connecting.to.x} {connecting.to.y}" />
			<circle cx={connecting.to.x} cy={connecting.to.y} r="4" />
		</svg>
	{/if}
	<!-- IMM-3251: a reconnect made by dragging or tapping, said for a screen reader. -->
	<p class="visually-hidden" aria-live="polite" data-testid="connect-announce">{announce}</p>
</div>

{#if connecting?.mode === 'drag' && connecting.over && 'problem' in connecting.over.result}
	<!-- IMM-3251: why the output may not go where the pointer is. -->
	<p class="drop-hint" role="status" data-testid="connect-hint" style:left="{connecting.px + 12}px" style:top="{connecting.py + 20}px">{connecting.over.result.problem}</p>
{/if}

{#if connecting?.mode === 'tap'}
	<!-- IMM-3251: choosing by tapping: what to do, why the last tap picked nothing, and a way out. -->
	<div class="connect-banner" role="status" data-connect-banner data-testid="connect-banner">
		<span class="connect-ask">Choose where {connecting.src.name} goes: tap it on the graph. A tap anywhere else cancels.</span>
		{#if connecting.problem}<span class="connect-problem">{connecting.problem}</span>{/if}
		<button type="button" class="connect-cancel" onclick={stopConnect}>Cancel</button>
	</div>
{/if}

{#if drag}
	<div class="ghost" aria-hidden="true" style:left="{drag.x - drag.dx}px" style:top="{drag.y - drag.dy}px" style:width="{drag.w}px">
		<strong>{drag.title}</strong>
		{#if drag.prompt.trim()}<span class="ghost-prompt">{drag.prompt}</span>{/if}
	</div>
	{#if drag.problem}
		<!-- IMM-3224: why the pointer is over no target. -->
		<p class="drop-hint" role="status" data-testid="drop-hint" style:left="{drag.x + 12}px" style:top="{drag.y + 20}px">{drag.problem}</p>
	{/if}
{/if}

<style>
	/* IMM-3238: the graph with its branches drawn over it. */
	.graph {
		position: relative;
		isolation: isolate;
	}

	/* IMM-3259: the section bands sit behind the rows (negative z-index inside the graph's own stacking context), edge to edge. */
	.bands {
		position: absolute;
		inset: 0;
		z-index: -1;
		overflow: hidden;
		pointer-events: none;
	}

	.band {
		position: absolute;
		inset-inline: 0;
		box-sizing: border-box;
		border-top: 1.5px solid color-mix(in srgb, var(--tone) 50%, transparent);
		background: color-mix(in srgb, var(--tone) 9%, transparent);
	}

	/* The names are above the rows (their own layer), over the band's top-left; only the names take the pointer. */
	.band-labels {
		position: absolute;
		inset: 0;
		z-index: 3;
		pointer-events: none;
	}

	.band-label {
		position: absolute;
		inset-inline: 0.5rem;
		display: flex;
		min-width: 0;
		pointer-events: none;
	}

	.band-label :global(.label) {
		pointer-events: auto;
	}

	.add.add-section {
		padding: 0 0.6875rem;
		font-size: var(--text-s);
	}

	.branches {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		overflow: visible;
		pointer-events: none;
	}

	/* The editor's connector style: 2px lines and small heads, forward in the step colour, back in the repeat colour. */
	.branch {
		--branch-tone: var(--ink-dim);
	}

	.branch.forward {
		--branch-tone: var(--tone-blue);
	}

	.branch.back {
		--branch-tone: var(--tone-pink);
	}

	.branch .line,
	.branch .hit {
		fill: none;
		stroke-linejoin: round;
	}

	.branch .line {
		stroke: color-mix(in srgb, var(--branch-tone) 55%, transparent);
		stroke-width: 2;
	}

	.branch .hit {
		stroke: transparent;
		stroke-width: 10;
		pointer-events: stroke;
	}

	.branch .head {
		fill: color-mix(in srgb, var(--branch-tone) 55%, transparent);
		stroke: color-mix(in srgb, var(--branch-tone) 55%, transparent);
		stroke-width: 2;
	}

	.branch .label {
		fill: var(--branch-tone);
		font-size: var(--text-s);
		paint-order: stroke;
		stroke: var(--page);
		stroke-width: 3;
	}

	.branch.hovered .line,
	.branch.hovered .head {
		stroke: var(--branch-tone);
	}

	/* IMM-3251: the live connector while an output is dragged: dashed, solid green over a target it may take, red over one
	   it may not. */
	.connect-line {
		position: absolute;
		inset: 0;
		width: 100%;
		height: 100%;
		overflow: visible;
		pointer-events: none;
	}

	.connect-line path {
		fill: none;
		stroke: var(--tone-blue);
		stroke-width: 2;
		stroke-dasharray: 5 4;
	}

	.connect-line circle {
		fill: var(--tone-blue);
	}

	.connect-line[data-state='ok'] path {
		stroke: var(--tone-green);
		stroke-dasharray: none;
	}

	.connect-line[data-state='ok'] circle {
		fill: var(--tone-green);
	}

	.connect-line[data-state='no'] path {
		stroke: var(--red);
	}

	.connect-line[data-state='no'] circle {
		fill: var(--red);
	}

	.flow.connecting {
		cursor: grabbing;
		user-select: none;
	}

	/* IMM-3251: while connecting, every target the output may take is outlined, the one under the pointer firmly; one it
	   may not take, under the pointer, is outlined red with a not-allowed cursor. */
	.cell[data-connect] > .card-wrap,
	.row.foreach[data-connect],
	.end[data-connect] {
		outline: 2px dashed color-mix(in srgb, var(--tone-blue) 60%, transparent);
		outline-offset: 3px;
		border-radius: var(--radius-xs);
	}

	.cell[data-connect='over'] > .card-wrap,
	.row[data-connect='over'],
	.end[data-connect='over'] {
		outline: 3px solid var(--tone-green);
	}

	.cell[data-connect='no'] > .card-wrap,
	.row[data-connect='no'],
	.end[data-connect='no'] {
		outline: 2px solid var(--red);
		cursor: not-allowed;
	}

	.end[data-connect] {
		border-radius: var(--radius-xs);
	}

	/* IMM-3251: choosing by tapping: a banner along the bottom of the screen, clear of the graph's own controls. */
	.connect-banner {
		position: fixed;
		right: 0.75rem;
		bottom: 0.75rem;
		left: 0.75rem;
		z-index: 52;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: center;
		gap: 0.1875rem 0.5625rem;
		max-width: 32rem;
		margin: 0 auto;
		padding: 0.375rem 0.5625rem;
		border: 1px solid color-mix(in srgb, var(--tone-blue) 45%, transparent);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 4px 12px var(--shadow);
	}

	.connect-ask {
		font-weight: var(--font-semibold);
	}

	.connect-problem {
		flex-basis: 100%;
		color: var(--red);
		font-size: var(--text-s);
		text-align: center;
	}

	.connect-cancel {
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0.1875rem 0.75rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		cursor: pointer;
	}

	.connect-cancel:hover,
	.connect-cancel:focus-visible {
		background: var(--hover);
	}

	/* IMM-3238 (run mode): the route the latest execution took. */
	.branch.taken {
		--branch-tone: var(--tone-green);
	}

	.branch.taken .line {
		stroke: var(--branch-tone);
		stroke-width: 3;
	}

	/* IMM-3238: the card a hovered connector or output node leads to. */
	.cell.branch-target > .card-wrap,
	.row.branch-target,
	.end.branch-target {
		outline: 2px solid var(--tone-blue);
		outline-offset: 3px;
		border-radius: var(--radius-xs);
	}

	/* IMM-3256: the search. A match gets a soft accent outline, the current one a strong ring; any other card fades. An
	   outline, not a border or a background, so a run's tone down the card's edge and its badge keep their colours. */
	.cell[data-search='match'] > .card-wrap,
	.group-label[data-search='match'],
	.band-label[data-search='match'] :global(.label) {
		outline: 2px solid color-mix(in srgb, var(--accent) 40%, transparent);
		outline-offset: 3px;
		border-radius: var(--radius-xs);
	}

	.group-label[data-search] {
		border-radius: var(--radius-xs);
	}

	.cell[data-search='current'] > .card-wrap,
	.group-label[data-search='current'],
	.band-label[data-search='current'] :global(.label) {
		outline: 3px solid var(--accent);
		outline-offset: 3px;
		border-radius: var(--radius-xs);
	}

	.cell > .card-wrap {
		transition: opacity 120ms ease;
	}

	.cell[data-search='dim'] > .card-wrap {
		opacity: 0.5;
	}

	/* IMM-3256 (run mode): the card's frame keeps its run tone and the badge stays clear; only its content fades. */
	.graph[data-run-shown] .cell[data-search='dim'] > .card-wrap {
		opacity: 1;
	}

	.graph[data-run-shown] .cell[data-search='dim'] > .card-wrap :global(.card > :not(.run-badge)) {
		opacity: 0.4;
	}

	@media (prefers-reduced-motion: reduce) {
		.cell > .card-wrap {
			transition: none;
		}
	}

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
		/* IMM-3224: a Workflow step, a step that runs another workflow. */
		--wf-workflow: var(--tone-blue);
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
		padding: var(--flow-pad-top, 2.5rem) 0.75rem 1.875rem;
		list-style: none;
	}

	.flow.dragging {
		cursor: grabbing;
		user-select: none;
	}

	.start-item,
	.row,
	.add-item,
	.end-item {
		position: relative;
		display: flex;
		justify-content: center;
		gap: 0.375rem;
	}

	/* IMM-3224: a for-each's body, a nested flow inside the container. */
	.body {
		display: flex;
		justify-content: center;
		min-width: 0;
		padding: 0.375rem 0.1875rem 0;
	}

	.flow.nested {
		--gap: 1.75rem;
		padding: 0;
	}

	/* IMM-3229: the item strip fills the body's width without widening it, so a long strip scrolls instead. */
	.fe-items {
		display: flex;
		justify-content: center;
		box-sizing: border-box;
		width: 0;
		min-width: 100%;
	}

	/* IMM-3224: an empty body: where steps are dropped. */
	.drop-empty {
		box-sizing: border-box;
		min-width: var(--node-min);
		padding: 0.75rem 0.9375rem;
		border: 1.5px dashed color-mix(in srgb, var(--wf-foreach) 55%, transparent);
		border-radius: var(--radius-xs);
		color: var(--ink-dim);
		font-size: var(--text-s);
		text-align: center;
	}

	.drop-empty.over {
		border-style: solid;
		background: color-mix(in srgb, var(--wf-foreach) 10%, var(--page));
		color: var(--wf-foreach);
	}

	.fe-note {
		max-width: var(--node-max);
		font-size: var(--text-s);
	}

	.fe-warning {
		margin: 0;
		color: var(--tone-amber);
	}

	/* IMM-3224: a container's grip, in its top label. */
	.row-grip {
		display: grid;
		place-items: center;
		width: 1.4rem;
		height: 1.4rem;
		padding: 0;
		border: 0;
		border-radius: 999px;
		background: transparent;
		color: inherit;
		fill: currentColor;
		touch-action: none;
		cursor: grab;
	}

	.row-grip:hover,
	.row-grip:focus-visible {
		background: var(--hover);
	}

	/* IMM-3224: why a drag has no target here. */
	.drop-hint {
		position: fixed;
		z-index: 51;
		max-width: 18rem;
		margin: 0;
		padding: var(--space-xxs) var(--space-s);
		border: 1px solid color-mix(in srgb, var(--red) 45%, transparent);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--red);
		font-size: var(--text-s);
		box-shadow: 0 4px 12px var(--shadow);
		pointer-events: none;
	}

	/* IMM-3224: on a phone a body takes less room on each side, so nested cards keep theirs. */
	@media (max-width: 40rem) {
		.flow {
			--group-pad: 0.5rem;
			--node-min: 9rem;
		}

		.flow.nested {
			--col-gap: 0.5rem;
		}

		.add-item {
			flex-wrap: wrap;
		}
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
		gap: 0.1875rem;
		padding: 0.125rem 0.125rem 0.125rem 0.375rem;
	}

	.repeat-label select {
		padding: 0.05rem 0.1875rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-output) 9%, transparent);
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
		padding: 0.05rem 0.375rem;
		border: 1px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.rp-give:hover,
	.rp-give:focus-visible {
		background: color-mix(in srgb, var(--wf-group) 9%, transparent);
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
		gap: 0.1875rem;
		padding: 0.125rem 0.125rem 0.125rem 0.375rem;
	}

	.foreach-label.missing .fe-list {
		color: var(--red);
	}

	.fe-glyph {
		font-size: 1.05em;
	}

	.fe-list {
		padding: 0 var(--space-xxs);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-output) 9%, transparent);
		color: var(--wf-output);
		font-weight: var(--font-semibold);
	}

	.foreach-label select {
		padding: 0.05rem 0.1875rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-group) 9%, transparent);
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	/* IMM-3193: the fan-in picker inside the bottom-edge pill. */
	.wait-for select {
		padding: 0.05rem 0.1875rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-group) 9%, transparent);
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
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--wf-group);
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		white-space: nowrap;
	}

	.mode {
		min-width: 1.75rem;
		padding: 0.05rem var(--space-xxs);
		font-size: 1.05em;
		line-height: 1.2;
		border: 0;
		border-radius: var(--radius-xs);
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
		background: color-mix(in srgb, var(--wf-group) 9%, transparent);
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
		gap: 0.1875rem;
		transform: translateY(-50%);
		padding: 0.125rem var(--space-s);
		border: 1px solid color-mix(in srgb, var(--run-tone) 45%, transparent);
		border-radius: var(--radius-xs);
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

	/* IMM-3228: what a for-each body yields; dim when nothing does, so its output will be empty. */
	.fe-yields {
		max-width: 18rem;
		overflow: hidden;
		font-weight: var(--font-semibold);
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.fe-yields.none {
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
		gap: 0.1875rem;
		transform: translate(-50%, 50%);
		margin: 0;
		padding: 0.125rem var(--space-s);
		border: 1px solid color-mix(in srgb, var(--wf-group) 45%, transparent);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--wf-group);
		font-size: var(--text-s);
		white-space: nowrap;
	}

	/* IMM-3276: a for-each's exit pip sits where this rule would, centred on the bottom border, so the rule hangs just
	   below the frame, beside the line that goes on (clear of the pip and of the lanes inside the frame). */
	.row.foreach > .join-label {
		transform: translate(0.5rem, calc(100% + 0.25rem));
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
	/* IMM-3250: a row whose exits need more room below it than the gap (exitRoom) pushes the next item down. */
	.row,
	.add-item,
	.end-item {
		--gap-above: max(var(--gap), var(--room-above, 0px));
		margin-top: calc(var(--gap-above) - var(--gap));
	}

	.row::before,
	.add-item::before,
	.end-item::before {
		content: '';
		position: absolute;
		left: 50%;
		top: calc(-1 * var(--gap-above));
		height: var(--gap-above);
		border-left: 2px solid var(--line);
		transform: translateX(-1px);
	}

	.row::after,
	.end-item::after {
		content: '';
		position: absolute;
		left: 50%;
		top: -6px;
		border: 5px solid transparent;
		border-top-color: var(--line);
		transform: translateX(-5px);
	}

	.row.group::before {
		top: calc(-1 * var(--gap-above) - 1.5px);
	}

	.row.group::after {
		top: -7.5px;
	}

	/* IMM-3278: the item above never goes on by Next (its outputs all lead elsewhere): no line into this one. */
	.row.no-entry::before,
	.row.no-entry::after,
	.add-item.no-entry::before,
	.end-item.no-entry::before,
	.end-item.no-entry::after {
		content: none;
	}

	.start {
		box-sizing: border-box;
		min-width: 6rem;
		padding: 0.375rem 0.9375rem;
		border: 1.5px solid color-mix(in srgb, var(--wf-start) 55%, transparent);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-start) 9%, var(--page));
		color: var(--wf-start);
		font-weight: var(--font-semibold);
		text-align: center;
	}

	/* IMM-3251: End, drawn like Start in a quieter tone. */
	.start.end {
		--wf-start: var(--wf-end, var(--ink-dim));
	}

	/*
	 * IMM-3276: a for-each's exit: a small pip centred on the frame's bottom border, where the flow goes on below the loop.
	 * The end item is laid out there, not transformed, so its line (::before) runs all the way to the pip. The frame's
	 * padding-bottom (--group-pad + 0.75rem) lies between the body's end and the border's inner edge, and the border's
	 * centre is half its width (0.75px) further; the pip's centre must be on that, so the item's bottom is half the pip
	 * (--exit-size / 2) past it. A negative margin-bottom of all three pulls the item's bottom there, and the frame, which
	 * is as tall as its body plus that padding, ends on it.
	 */
	.end-item.exit {
		--exit-size: 0.875rem;
		margin-bottom: calc(-1 * (var(--group-pad) + 0.75rem + 0.75px + var(--exit-size) / 2));
	}

	/* Its line ends at the pip's top, which is the item's top, with no arrowhead: the flow goes on, this is a pass-through.
	   The body is padded by its lanes' room, so the pip moves back by half the difference to the frame's centre
	   (--exit-shift), and this elbow joins the line from the body's centre (::before) to it along the pip's top. */
	.end-item.exit:not(.no-entry)::after {
		content: '';
		top: -1px;
		left: min(50%, calc(50% - var(--exit-shift, 0px)));
		width: max(var(--exit-shift, 0px), calc(-1 * var(--exit-shift, 0px)));
		height: 0;
		border: 0;
		border-top: 2px solid var(--line);
		transform: none;
	}

	.start.end.exit {
		position: relative;
		min-width: 0;
		width: var(--exit-size);
		height: var(--exit-size);
		padding: 0;
		border-radius: 50%;
		background: var(--page);
		transform: translateX(calc(-1 * var(--exit-shift, 0px)));
	}

	/* A hit area of at least 24px for connecting to it and tapping it, 44px for a finger; its look is the pip's. */
	.start.end.exit::before {
		content: '';
		position: absolute;
		inset: calc(-0.5rem - 1.5px);
	}

	@media (pointer: coarse) {
		.start.end.exit::before {
			inset: calc((44px - var(--exit-size) + 3px) / -2);
		}
	}

	/* IMM-3251 (run mode): the latest run ended here. */
	.start.end[data-taken] {
		--wf-start: var(--tone-green);
		outline: 2px solid var(--tone-green);
		outline-offset: 2px;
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
		gap: var(--space-xxs);
		padding: 0.5625rem 0.875rem;
		border: 1px solid var(--wf-step);
		border-left: 3px solid var(--wf-step);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 6px 16px var(--shadow);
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

	/* IMM-3252: a round '+', a 44px touch target at least. */
	.add {
		display: grid;
		place-items: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0;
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
