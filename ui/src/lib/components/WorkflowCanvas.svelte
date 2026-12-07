<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ANY_ANSWER, workflowStepErrorText, workflowStepsRegistry, type StepAnswer, type WorkflowStep } from '$lib/api/workflowSteps';
	import { workflowLinkErrorText, workflowLinksRegistry, type WorkflowStepLink, type WorkflowValidation } from '$lib/api/workflowLinks';
	import { ApiError } from '$lib/api';
	import NamePicker, { type NameList } from './NamePicker.svelte';
	import ResourceLimitsFields from './ResourceLimitsFields.svelte';
	import { validateResourceLimits, type ResourceLimits } from '$lib/api/resourceLimits';
	import { CARD_W, DROP_R, HEAD_H, BODY_H, OUT_H, START_H, START_ID, START_W, autoLayout, cardHeight, cardRect, clampZoom, defaultStartAt, inputNode, outputNode, outputRow, pathD, pathMid, placeAt, route, startOutput, type Point, type Rect } from '$lib/workflowCanvas';

	/**
	 * The canvas graph editor for a workflow's steps and links (IMM-3038, story IMM-3033). Each step is a card
	 * with an input node on the left and an output node on the right for every declared answer, `Any` last and
	 * always present. A drag from an output to an input node (or to End) sets the link; a tap on an output, or on
	 * a link, opens the non-drag path. Pointer Events carry mouse, pen and touch alike. Positions are saved with one
	 * layout request after a drag settles. Readers see the same canvas with no controls. Every write goes through
	 * the registries, and the server's words are shown for a refusal.
	 *
	 * IMM-3042: a Start node (implicit, no row in the database; its place is kept in this browser) links to the first
	 * step, and dragging its output to a card makes that card first. A double-click on empty canvas, or a link dragged
	 * to empty canvas, creates a step there. There is no End node: an unlinked output ends the run, and an explicit
	 * "Ends the run" is a link with no target, shown as a small marker on the output.
	 */
	let {
		orgID,
		workflowID,
		canManage = false,
		loadSkills = async () => null,
		loadProfiles = async () => null
	}: { orgID: string; workflowID: string; canManage?: boolean; loadSkills?: () => Promise<NameList | null>; loadProfiles?: () => Promise<NameList | null> } = $props();

	/** How long a drag must be quiet before its places are saved. */
	const SAVE_MS = 400;
	/** Pointer travel under this many screen pixels is a tap. */
	const TAP = 6;
	const reg = $derived(workflowStepsRegistry(orgID, workflowID));
	const linkReg = $derived(workflowLinksRegistry(orgID, workflowID));

	let steps: WorkflowStep[] = $state([]);
	let links: WorkflowStepLink[] = $state([]);
	let validation: WorkflowValidation | null = $state(null);
	let skillNames: string[] = $state([]);
	let skillComplete = $state(false);
	let profileComplete = $state(false);
	let skillStatus: 'loading' | 'ready' | 'unknown' | 'error' = $state('loading');
	let profileNames: string[] = $state([]);
	let profileStatus: 'loading' | 'ready' | 'unknown' | 'error' = $state('loading');
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);
	/** Places moved by a drag and not yet saved. */
	let moved: Record<string, Point> = $state({});
	let saveTimer: ReturnType<typeof setTimeout> | undefined;

	let pan: Point = $state({ x: 0, y: 0 });
	let zoom = $state(1);
	let viewport: HTMLDivElement | undefined = $state();

	const warningsOf = (id: string) => (validation?.warnings ?? []).filter((w) => w.step_id === id);
	const auto = $derived(autoLayout(steps, links, (id) => warningsOf(id).length));
	const at = (id: string): Point => moved[id] ?? auto[id] ?? { x: 0, y: 0 };
	const stepByID = (id: string) => steps.find((s) => s.id === id);
	const linkOf = (stepID: string, answerID: string | null) => links.find((l) => l.from_step_id === stepID && (l.answer_id ?? null) === answerID);

	/** The Start node's saved place (this browser, per workflow); until it is moved it sits left of the first step. */
	let startSaved: Point | null = $state(null);
	const startKey = $derived(`huddle.workflow-start.${workflowID}`);
	const startAt = $derived(startSaved ?? defaultStartAt(steps[0] ? at(steps[0].id) : undefined));
	const startRect = $derived<Rect>({ x: startAt.x, y: startAt.y, w: START_W, h: START_H });
	function loadStart() {
		try {
			const raw = localStorage.getItem(startKey);
			const v = raw ? JSON.parse(raw) : null;
			startSaved = v && Number.isFinite(v.x) && Number.isFinite(v.y) ? { x: v.x, y: v.y } : null;
		} catch {
			startSaved = null;
		}
	}
	function saveStart() {
		try {
			if (startSaved) localStorage.setItem(startKey, JSON.stringify(startSaved));
		} catch {
			/* storage is full or blocked: the place is kept for this visit only */
		}
	}

	/**
	 * Reads the steps and links. `silent` (every refresh after a write) keeps the page as it is: the viewport stays
	 * mounted, so focus, a gesture and any place not yet saved survive; a failed silent read keeps what is shown.
	 */
	async function load(silent = false) {
		if (!silent) {
			loading = true;
			listError = null;
		}
		try {
			steps = await reg.list();
			if (!silent) moved = {};
			await loadLinks();
		} catch (e) {
			const text = e instanceof ApiError && e.status === 403 ? 'You do not have permission to see this workflow’s steps.' : 'Could not load the steps. Please try again.';
			if (silent) actionError = text;
			else {
				steps = [];
				listError = text;
			}
		} finally {
			loading = false;
		}
	}

	async function loadLinks() {
		try {
			const g = await linkReg.list();
			links = g.links;
			validation = g.validation;
		} catch (e) {
			links = [];
			validation = null;
			actionError = e instanceof ApiError && e.status === 403 ? 'You do not have permission to see this workflow’s links.' : 'Could not load the links. Please try again.';
		}
	}

	onMount(async () => {
		loadStart();
		void loadSkills()
			.then((n) => (n ? ((skillNames = [...new Set(n.names)].sort()), (skillComplete = n.complete), (skillStatus = 'ready')) : (skillStatus = 'unknown')))
			.catch(() => (skillStatus = 'error'));
		void loadProfiles()
			.then((n) => (n ? ((profileNames = [...new Set(n.names)].sort()), (profileComplete = n.complete), (profileStatus = 'ready')) : (profileStatus = 'unknown')))
			.catch(() => (profileStatus = 'error'));
		await load();
		fit();
	});
	onDestroy(() => {
		document.documentElement.classList.remove(SELECTING);
		clearTimeout(saveTimer);
		// A move still waiting for its save (the view was switched within the delay) is sent now.
		const body = Object.entries(moved).map(([id, p]) => ({ id, x: p.x, y: p.y }));
		if (body.length > 0) void reg.setLayout(body).catch(() => undefined);
	});

	// ---- view: pan, zoom, fit -------------------------------------------------------------------------------------

	function viewSize() {
		return { w: viewport?.clientWidth ?? 0, h: viewport?.clientHeight ?? 0 };
	}
	function origin(): Point {
		const r = viewport?.getBoundingClientRect();
		return { x: r?.left ?? 0, y: r?.top ?? 0 };
	}
	/** A client point in world coordinates. */
	function toWorld(cx: number, cy: number): Point {
		const o = origin();
		return { x: (cx - o.x - pan.x) / zoom, y: (cy - o.y - pan.y) / zoom };
	}
	function zoomAbout(next: number, cx: number, cy: number) {
		const z = clampZoom(next);
		const o = origin();
		const px = cx - o.x;
		const py = cy - o.y;
		pan = { x: px - ((px - pan.x) / zoom) * z, y: py - ((py - pan.y) / zoom) * z };
		zoom = z;
	}
	function zoomBy(f: number) {
		const { w, h } = viewSize();
		const o = origin();
		zoomAbout(zoom * f, o.x + w / 2, o.y + h / 2);
	}
	/** Fit every card and the Start node in the viewport. A viewport with no size (not laid out) is left alone. */
	function fit() {
		const { w, h } = viewSize();
		if (w === 0 || h === 0 || steps.length === 0) return;
		let x0 = startRect.x;
		let y0 = startRect.y;
		let x1 = startRect.x + START_W;
		let y1 = startRect.y + START_H;
		for (const s of steps) {
			const p = at(s.id);
			x0 = Math.min(x0, p.x);
			y0 = Math.min(y0, p.y);
			x1 = Math.max(x1, p.x + CARD_W);
			y1 = Math.max(y1, p.y + cardHeight(s, warningsOf(s.id).length));
		}
		const pad = 24;
		const z = clampZoom(Math.min((w - 2 * pad) / (x1 - x0), (h - 2 * pad) / (y1 - y0), 1));
		zoom = z;
		pan = { x: (w - (x1 - x0) * z) / 2 - x0 * z, y: (h - (y1 - y0) * z) / 2 - y0 * z };
	}

	type Gesture =
		| { kind: 'pan'; start: Point; from: Point }
		| { kind: 'card'; id: string; start: Point; from: Point; prior: Point | undefined; moved: boolean }
		| { kind: 'start'; start: Point; from: Point; prior: Point | null; moved: boolean }
		| { kind: 'link'; stepID: string; answerID: string | null; start: Point; moved: boolean }
		/** IMM-3045: an end of a drawn link, dragged. `stepID` is the link's source (START_ID for Start's link), `toID` its target. */
		| { kind: 'relink'; linkID: string; end: 'source' | 'target'; stepID: string; answerID: string | null; toID: string; start: Point; moved: boolean };
	let gesture: Gesture | null = $state(null);
	/** Fingers on empty canvas, for a pinch. */
	const touches = new Map<number, Point>();
	let pinch: { dist: number; zoom: number } | null = null;
	/** While a link is dragged: where the pointer is in the world. */
	let dragTo: Point | null = $state(null);

	const pid = (e: PointerEvent) => e.pointerId ?? 1;
	const cx = (e: PointerEvent) => e.clientX ?? 0;
	const cy = (e: PointerEvent) => e.clientY ?? 0;
	const capture = (e: PointerEvent) => {
		try {
			(e.target as Element).setPointerCapture?.(pid(e));
		} catch {
			/* a pointer that is already gone */
		}
	};

	/**
	 * A gesture is starting on the canvas (IMM-3050): stop the browser starting a text selection from it, and keep the
	 * page unselectable for as long as the gesture lasts, even when the pointer leaves the canvas. Form fields keep
	 * their own pointer behaviour. A pointerdown default is also what focuses the element, so the target is focused here.
	 */
	const SELECTING = 'drag-no-select';
	function begin(e: PointerEvent) {
		if (e.button) return;
		const t = e.target as HTMLElement | null;
		// Card inputs are inside data-nopan, so no gesture starts on a form field and none needs excluding here.
		e.preventDefault();
		// preventDefault also stops the blur a pointerdown causes, so a focused field is blurred by hand: its rename commits and the keyboard closes.
		const active = document.activeElement;
		if (active && active !== t && (active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement) && viewport?.contains(active)) active.blur();
		document.documentElement.classList.add(SELECTING);
		if (t?.closest?.('[tabindex]')) (t.closest('[tabindex]') as HTMLElement).focus?.({ preventScroll: true });
		else if (t instanceof HTMLButtonElement) t.focus({ preventScroll: true });
	}
	function release() {
		if (!gesture && !pinch) document.documentElement.classList.remove(SELECTING);
	}

	/** A finger that lifts or is cancelled outside the canvas never reaches its handlers: forget it, so it cannot hold the page unselectable. */
	function windowEnd(e: PointerEvent) {
		touches.delete(pid(e));
		if (touches.size < 2) pinch = null;
		release();
	}

	function downBackground(e: PointerEvent) {
		if ((e.target as Element).closest('[data-nopan]')) return;
		// A second finger while a card, a link or a link's end is held is not a pinch: the held gesture goes on.
		if (gesture && gesture.kind !== 'pan') return;
		begin(e);
		selectedLink = null;
		touches.set(pid(e), { x: cx(e), y: cy(e) });
		if (touches.size === 2) {
			const [a, b] = [...touches.values()];
			pinch = { dist: Math.hypot(a.x - b.x, a.y - b.y) || 1, zoom };
			gesture = null;
			return;
		}
		capture(e);
		gesture = { kind: 'pan', start: { x: cx(e), y: cy(e) }, from: pan };
	}

	function move(e: PointerEvent) {
		if (touches.has(pid(e))) touches.set(pid(e), { x: cx(e), y: cy(e) });
		if (pinch && touches.size === 2) {
			const [a, b] = [...touches.values()];
			zoomAbout(pinch.zoom * (Math.hypot(a.x - b.x, a.y - b.y) / pinch.dist), (a.x + b.x) / 2, (a.y + b.y) / 2);
			return;
		}
		const g = gesture;
		if (!g) return;
		const dx = cx(e) - g.start.x;
		const dy = cy(e) - g.start.y;
		if (g.kind === 'pan') pan = { x: g.from.x + dx, y: g.from.y + dy };
		else if (g.kind === 'start') {
			if (Math.hypot(dx, dy) > TAP) g.moved = true;
			if (g.moved) startSaved = { x: g.from.x + dx / zoom, y: g.from.y + dy / zoom };
		} else if (g.kind === 'card') {
			if (Math.hypot(dx, dy) > TAP) g.moved = true;
			if (g.moved) moved = { ...moved, [g.id]: { x: g.from.x + dx / zoom, y: g.from.y + dy / zoom } };
		} else {
			if (Math.hypot(dx, dy) > TAP) g.moved = true;
			if (g.moved) dragTo = toWorld(cx(e), cy(e));
		}
	}

	/** The browser took the pointer (a scroll, a system gesture): nothing is written, and a half-made move is undone. */
	function cancel(e: PointerEvent) {
		touches.delete(pid(e));
		if (touches.size < 2) pinch = null;
		const g = gesture;
		gesture = null;
		dragTo = null;
		release();
		if (g?.kind === 'start') startSaved = g.prior;
		if (g?.kind === 'card') {
			const rest = { ...moved };
			if (g.prior) rest[g.id] = g.prior;
			else delete rest[g.id];
			moved = rest;
		}
	}

	function up(e: PointerEvent) {
		touches.delete(pid(e));
		if (touches.size < 2) pinch = null;
		const g = gesture;
		gesture = null;
		const to = dragTo;
		dragTo = null;
		release();
		if (!g) return;
		if (g.kind === 'card' && g.moved) scheduleSave();
		if (g.kind === 'start' && g.moved) saveStart();
		if (g.kind === 'relink') {
			if (!g.moved) {
				selectedLink = g.linkID;
				return;
			}
			void dropRelink(g, to ?? toWorld(cx(e), cy(e)));
			return;
		}
		if (g.kind === 'link') {
			const p = to ?? toWorld(cx(e), cy(e));
			if (g.stepID === START_ID) {
				if (g.moved) void dropStart(p);
				return;
			}
			const from = stepByID(g.stepID);
			if (!from) return;
			if (!g.moved) {
				openOutput(from, g.answerID);
				return;
			}
			const hit = dropTarget(p);
			if (hit) void connect(from, g.answerID, hit.stepID);
			else if (!overCard(p)) void createFromOutput(from, g.answerID, p);
		}
	}

	/** Is a world point inside a card (or the Start node)? A drop there is not on empty canvas. */
	const overCard = (p: Point) => [startRect, ...steps.map((s) => cardRect(s, at(s.id), warningsOf(s.id).length))].some((r) => p.x >= r.x && p.x <= r.x + r.w && p.y >= r.y && p.y <= r.y + r.h);

	/** What a link dropped at a world point lands on: a step's input node, or nothing. */
	function dropTarget(p: Point): { stepID: string } | null {
		// At least 44 screen pixels wide, whatever the zoom: at Fit on a phone 30 world pixels would be a few.
		const r = Math.max(DROP_R, 44 / zoom);
		for (const s of steps) {
			const n = inputNode(at(s.id));
			if (Math.hypot(p.x - n.x, p.y - n.y) <= r) return { stepID: s.id };
		}
		return null;
	}

	/** What a link's source end dropped at a world point lands on: the nearest output node in reach (a declared answer or Any), or nothing. */
	function outputTarget(p: Point): { stepID: string; answerID: string | null } | null {
		const r = Math.max(DROP_R, 44 / zoom);
		let best: { stepID: string; answerID: string | null } | null = null;
		let bestD = Infinity;
		for (const s of steps) {
			const rows: (string | null)[] = [...(s.answers ?? []).map((a) => a.id), null];
			for (const answerID of rows) {
				const n = outputNode(at(s.id), outputRow(s, answerID));
				const d = Math.hypot(p.x - n.x, p.y - n.y);
				if (d <= r && d < bestD) {
					best = { stepID: s.id, answerID };
					bestD = d;
				}
			}
		}
		return best;
	}

	/** An end of a link was dragged and dropped at a world point (IMM-3045). Dropping back where it was, or on nothing, changes nothing. */
	async function dropRelink(g: Extract<Gesture, { kind: 'relink' }>, p: Point) {
		hoverLink = null;
		// A write was made: the link is drawn anew, so its handles go away until it is picked again.
		const drop = (f: () => Promise<void>) => {
			selectedLink = null;
			return f();
		};
		if (g.end === 'target') {
			if (g.stepID === START_ID) {
				const hit = dropTarget(p);
				if (hit ? steps[0]?.id === hit.stepID : overCard(p)) return;
				return drop(() => dropStart(p));
			}
			const from = stepByID(g.stepID);
			if (!from) return;
			const hit = dropTarget(p);
			if (hit) {
				if (hit.stepID !== g.toID) await drop(() => connect(from, g.answerID, hit.stepID));
			} else if (!overCard(p)) await drop(() => createFromOutput(from, g.answerID, p));
			return;
		}
		const l = links.find((x) => x.id === g.linkID);
		const hit = outputTarget(p);
		if (!l || !hit || (hit.stepID === l.from_step_id && hit.answerID === (l.answer_id ?? null))) return;
		const have = linkOf(hit.stepID, hit.answerID);
		// Say so before replacing a link that goes somewhere else, or before moving Any's link (which changes what the answers follow).
		if ((have && (have.to_step_id ?? null) !== (l.to_step_id ?? null)) || l.answer_id == null) {
			confirmMove = { link: l, stepID: hit.stepID, answerID: hit.answerID };
			return;
		}
		await moveSource(l, hit.stepID, hit.answerID);
	}

	/** Moves a link's source: the new output is linked first, then the old one is cleared, so a failure never loses the link (at worst both outputs point at the target, which the canvas shows). */
	async function moveSource(l: WorkflowStepLink, stepID: string, answerID: string | null) {
		selectedLink = null;
		hoverLink = null;
		await run(async () => {
			await linkReg.set(stepID, answerID, l.to_step_id ?? null);
			partialMove = true;
			await linkReg.remove(l.id);
			partialMove = false;
			await loadLinks();
		}, 'link');
	}
	let confirmMove: { link: WorkflowStepLink; stepID: string; answerID: string | null } | null = $state(null);
	/** What a move changes besides the new link, in words: the replaced link, and what the old output does from now on. */
	function moveNotes(m: { link: WorkflowStepLink; stepID: string; answerID: string | null }): string[] {
		const l = m.link;
		const notes: string[] = [];
		const have = linkOf(m.stepID, m.answerID);
		if (have && (have.to_step_id ?? null) !== (l.to_step_id ?? null)) notes.push(`${outputName(m.stepID, m.answerID)} already goes to ${targetName(have.to_step_id)}; that link is replaced.`);
		const from = stepByID(l.from_step_id);
		if (l.answer_id != null) {
			const sameAny = m.stepID === l.from_step_id && m.answerID === null;
			const any = sameAny ? l : linkOf(l.from_step_id, null);
			notes.push(`${outputName(l.from_step_id, l.answer_id)} will ${any ? `follow Any (${targetName(any.to_step_id)})` : 'end the run'}.`);
		} else {
			const open = (from?.answers ?? []).filter((a) => !linkOf(l.from_step_id, a.id) && !(m.stepID === l.from_step_id && m.answerID === a.id));
			if (open.length > 0) notes.push(`The unlinked answers of ${from?.name ?? 'a step'} (${open.map((a) => a.label).join(', ')}) will end the run.`);
			else notes.push(`${outputName(l.from_step_id, null)} will have no link.`);
		}
		return notes;
	}

	async function acceptMove() {
		const m = confirmMove;
		confirmMove = null;
		if (m) await moveSource(m.link, m.stepID, m.answerID);
	}
	const outputName = (stepID: string, answerID: string | null) => {
		const s = stepByID(stepID);
		return `${answerID === null ? ANY_ANSWER : ((s?.answers ?? []).find((a) => a.id === answerID)?.label ?? 'answer')} of ${s?.name ?? 'a step'}`;
	};
	const targetName = (id: string | null | undefined) => (id ? (stepByID(id)?.name ?? 'a step') : 'the end of the run');

	function startRelink(e: PointerEvent, l: { id: string; from_step_id: string; answer_id?: string | null; to_step_id?: string | null }, end: 'source' | 'target') {
		if (!canManage) return;
		e.stopPropagation();
		begin(e);
		capture(e);
		gesture = { kind: 'relink', linkID: l.id, end, stepID: l.from_step_id, answerID: l.answer_id ?? null, toID: l.to_step_id ?? '', start: { x: cx(e), y: cy(e) }, moved: false };
	}

	function wheel(e: WheelEvent) {
		e.preventDefault();
		zoomAbout(zoom * Math.exp(-e.deltaY * 0.0015), e.clientX ?? 0, e.clientY ?? 0);
	}

	function startCard(e: PointerEvent, s: WorkflowStep) {
		if (!canManage) return;
		e.stopPropagation();
		begin(e);
		capture(e);
		gesture = { kind: 'card', id: s.id, start: { x: cx(e), y: cy(e) }, from: at(s.id), prior: moved[s.id], moved: false };
	}

	function startLink(e: PointerEvent, s: WorkflowStep, answerID: string | null) {
		if (!canManage) return;
		e.stopPropagation();
		begin(e);
		capture(e);
		gesture = { kind: 'link', stepID: s.id, answerID, start: { x: cx(e), y: cy(e) }, moved: false };
	}

	/** The Start node's output: a drag from it is a link drag whose source is Start. */
	function startStartLink(e: PointerEvent) {
		if (!canManage) return;
		e.stopPropagation();
		begin(e);
		capture(e);
		gesture = { kind: 'link', stepID: START_ID, answerID: null, start: { x: cx(e), y: cy(e) }, moved: false };
	}

	/** The Start node's body: a drag moves it (its place is kept in this browser). */
	function startStartMove(e: PointerEvent) {
		if (!canManage) return;
		e.stopPropagation();
		begin(e);
		capture(e);
		gesture = { kind: 'start', start: { x: cx(e), y: cy(e) }, from: startAt, prior: startSaved, moved: false };
	}

	/** A double-click on empty canvas creates a step there. */
	function dblclick(e: MouseEvent) {
		if (!canManage || busy || (e.target as Element).closest('[data-nopan]')) return;
		void run(async () => {
			await createAt(toWorld(e.clientX ?? 0, e.clientY ?? 0));
			partialCreate = false;
			await load(true);
		});
	}

	// ---- saving places ----------------------------------------------------------------------------------------------

	function scheduleSave() {
		clearTimeout(saveTimer);
		saveTimer = setTimeout(() => void saveLayout(), SAVE_MS);
	}

	let saving = false;
	let saveAgain = false;
	/** One layout request in flight at a time; a move made meanwhile is sent after it, with the latest places. */
	async function saveLayout() {
		if (saving) {
			saveAgain = true;
			return;
		}
		saving = true;
		try {
			do {
				saveAgain = false;
				const sent = { ...moved };
				const body = Object.entries(sent).map(([id, p]) => ({ id, x: p.x, y: p.y }));
				if (body.length === 0) break;
				try {
					steps = await reg.setLayout(body);
					const rest = { ...moved };
					for (const [id, p] of Object.entries(sent)) if (rest[id]?.x === p.x && rest[id]?.y === p.y) delete rest[id];
					moved = rest;
				} catch (e) {
					// A refused layout (a step gone, a place out of range): show the server's words and redraw from the server.
					actionError = workflowStepErrorText(e, 'change');
					moved = {};
					saveAgain = false;
					await load(true);
				}
			} while (saveAgain);
		} finally {
			saving = false;
		}
	}

	// ---- writes ------------------------------------------------------------------------------------------------------

	/** A step was created and the write that finishes the gesture (its place, its link, its position) has not succeeded yet. */
	let partialCreate = false;
	/** A link's new output was linked and its old one has not been cleared yet (IMM-3045). */
	let partialMove = false;
	async function run(what: () => Promise<void>, kind: 'step' | 'link' = 'step') {
		busy = true;
		actionError = null;
		partialCreate = false;
		partialMove = false;
		try {
			await what();
		} catch (e) {
			actionError = kind === 'link' ? workflowLinkErrorText(e, 'change') : workflowStepErrorText(e, 'change');
			// A step that exists on the server but not on the canvas: say so, and read the workflow again so it shows.
			if (partialCreate) actionError = `A step was created, but the rest of the change failed. ${actionError}`;
			if (partialMove) actionError = `The new link was made, but the old output could not be cleared. ${actionError}`;
			if (partialCreate || partialMove || (e instanceof ApiError && (e.status === 404 || e.status === 422))) await load(true);
		} finally {
			busy = false;
		}
	}

	async function connect(from: WorkflowStep, answerID: string | null, target: string | null) {
		await run(async () => {
			await linkReg.set(from.id, answerID, target);
			await loadLinks();
		}, 'link');
	}

	async function rename(s: WorkflowStep, value: string) {
		const name = value.trim();
		if (name === s.name) return;
		if (name === '') {
			actionError = 'Give the step a name.';
			steps = [...steps];
			return;
		}
		await run(async () => {
			await reg.patch(s.id, { name });
			await load(true);
		});
	}

	/** A name no step has: Step N. */
	function nextName() {
		let n = steps.length + 1;
		while (steps.some((s) => s.name === `Step ${n}`)) n++;
		return `Step ${n}`;
	}

	/** Creates a step with its input node at a world point: one create and one layout write. Call inside run(). */
	async function createAt(p: Point): Promise<WorkflowStep> {
		const made = await reg.create({ name: nextName() });
		partialCreate = true;
		const place = placeAt(p);
		await reg.setLayout([{ id: made.id, x: place.x, y: place.y }]);
		return made;
	}

	async function addStep() {
		await run(async () => {
			await reg.create({ name: nextName() });
			await load(true);
		});
	}

	/** An output dragged to empty canvas: a new step there, linked from that output (one create, one link, one layout write). */
	async function createFromOutput(from: WorkflowStep, answerID: string | null, p: Point) {
		await run(async () => {
			const made = await createAt(p);
			await linkReg.set(from.id, answerID, made.id);
			partialCreate = false;
			await load(true);
		}, 'link');
	}

	/** Start's output dropped at a world point: on a card it makes that card first; on empty canvas it creates a first step. */
	async function dropStart(p: Point) {
		const hit = dropTarget(p);
		if (!hit && overCard(p)) return;
		await run(async () => {
			if (hit) {
				if (steps[0]?.id !== hit.stepID) await reg.patch(hit.stepID, { position: 0 });
			} else {
				const made = await createAt(p);
				await reg.patch(made.id, { position: 0 });
			}
			partialCreate = false;
			await load(true);
		});
	}

	let confirmDelete: WorkflowStep | null = $state(null);
	async function removeStep(s: WorkflowStep) {
		await run(async () => {
			await reg.remove(s.id);
			confirmDelete = null;
			await load(true);
		});
	}

	// ---- dialogs -----------------------------------------------------------------------------------------------------

	let promptFor: WorkflowStep | null = $state(null);
	let promptText = $state('');
	let skillText = $state('');
	let profileText = $state('');
	let limitsText: ResourceLimits = $state({ memory_limit: '', memory_request: '', cpu_limit: '' });
	// The install's ceiling, read by the fields when this person may (IMM-3094).
	let limitsCeiling: ResourceLimits | null = $state(null);
	function openPrompt(s: WorkflowStep) {
		actionError = null;
		promptFor = s;
		promptText = s.prompt ?? '';
		skillText = s.skill ?? '';
		profileText = s.profile ?? '';
		limitsText = { memory_limit: s.memory_limit ?? '', memory_request: s.memory_request ?? '', cpu_limit: s.cpu_limit ?? '' };
	}
	async function savePrompt() {
		const s = promptFor;
		if (!s) return;
		const problem = validateResourceLimits(limitsText, limitsCeiling);
		if (problem) {
			actionError = problem;
			return;
		}
		// A field emptied that had a value is cleared with null; one never set is left out.
		const lim = (k: keyof ResourceLimits) => (limitsText[k].trim() !== '' ? limitsText[k].trim() : s[k] ? null : undefined);
		await run(async () => {
			await reg.patch(s.id, { prompt: promptText, skill: skillText.trim(), profile: profileText.trim(), ...Object.fromEntries((['memory_limit', 'memory_request', 'cpu_limit'] as const).map((k) => [k, lim(k)]).filter(([, v]) => v !== undefined)) });
			promptFor = null;
			await load(true);
		});
	}

	/** The output being edited: a declared answer (answer set), the Any output (answer null) or a new answer (isNew). */
	let output: { step: WorkflowStep; answer: StepAnswer | null; isNew: boolean } | null = $state(null);
	let label = $state('');
	let condition = $state('');
	let target = $state('');
	let outputError: string | null = $state(null);
	function openOutput(s: WorkflowStep, answerID: string | null) {
		const a = answerID === null ? null : ((s.answers ?? []).find((x) => x.id === answerID) ?? null);
		actionError = null;
		output = { step: s, answer: a, isNew: false };
		label = a?.label ?? ANY_ANSWER;
		condition = a?.condition ?? '';
		const l = linkOf(s.id, answerID);
		target = l === undefined ? '' : (l.to_step_id ?? 'end');
		outputError = null;
	}
	/** The answer just added, so its output node shows where to drag from. Cleared after a moment. */
	let freshAnswer: string | null = $state(null);
	let freshTimer: ReturnType<typeof setTimeout> | undefined;
	function markFresh(id: string) {
		freshAnswer = id;
		clearTimeout(freshTimer);
		freshTimer = setTimeout(() => (freshAnswer = null), 4000);
	}
	onDestroy(() => clearTimeout(freshTimer));
	function openNewAnswer(s: WorkflowStep) {
		actionError = null;
		output = { step: s, answer: null, isNew: true };
		label = '';
		condition = '';
		target = '';
		outputError = null;
	}
	const keepAll = (s: WorkflowStep) => (s.answers ?? []).map((a) => ({ id: a.id, label: a.label }));

	async function saveOutput() {
		const o = output;
		if (!o) return;
		const s = o.step;
		if (o.isNew || o.answer) {
			if (label.trim() === '') {
				outputError = 'Give the answer a label.';
				return;
			}
		}
		await run(async () => {
			if (o.isNew) {
				const saved = await reg.patch(s.id, { answers: [...keepAll(s), { label: label.trim(), condition: condition.trim() }] });
				const before = new Set((s.answers ?? []).map((x) => x.id));
				const id = (saved.answers ?? []).find((x) => !before.has(x.id))?.id;
				// Created unlinked (it follows Any): on the graph the link is made by dragging from the new output.
				if (id) markFresh(id);
			} else if (o.answer) {
				const a = o.answer;
				const changed = label.trim() !== a.label || condition.trim() !== (a.condition ?? '');
				if (changed) await reg.patch(s.id, { answers: (s.answers ?? []).map((x) => (x.id === a.id ? { id: x.id, label: label.trim(), condition: condition.trim() } : { id: x.id, label: x.label })) });
				await applyTarget(s, a.id, target);
			} else {
				await applyTarget(s, null, target);
			}
			output = null;
			await load(true);
		});
	}
	async function applyTarget(s: WorkflowStep, answerID: string | null, value: string) {
		const have = linkOf(s.id, answerID);
		const now = have === undefined ? '' : (have.to_step_id ?? 'end');
		if (value === now) return;
		if (value === '') {
			if (have) await linkReg.remove(have.id);
		} else await linkReg.set(s.id, answerID, value === 'end' ? null : value);
	}
	async function removeAnswerOf(step: WorkflowStep, answerID: string) {
		await run(async () => {
			await reg.patch(step.id, { answers: (step.answers ?? []).filter((x) => x.id !== answerID).map((x) => ({ id: x.id, label: x.label })) });
			output = null;
			await load(true);
		});
	}
	const removeAnswer = () => (output?.answer ? removeAnswerOf(output.step, output.answer.id) : undefined);
	/**
	 * The remove control is invisible until its row is revealed (a mouse over the row, focus in it, or a tap on the
	 * label), and it takes no pointer until then. A click that is not a keyboard activation (detail 0) before the
	 * reveal only reveals, so a touch user taps twice and a stray tap on the label's end deletes nothing.
	 */
	function tapRemove(e: MouseEvent, step: WorkflowStep, answerID: string) {
		const key = `${step.id}:${answerID}`;
		if (revealed !== key && e.detail !== 0) {
			revealed = key;
			return;
		}
		void removeAnswerOf(step, answerID);
	}
	/** The output whose remove control a tap on its label revealed (touch has no hover). */
	let revealed: string | null = $state(null);

	// ---- links to draw -----------------------------------------------------------------------------------------------

	let selectedLink: string | null = $state(null);
	/** Every card's rectangle and Start's: what a link keeps clear of. */
	const obstacles = $derived<Rect[]>([startRect, ...steps.map((s) => cardRect(s, at(s.id), warningsOf(s.id).length))]);
	const drawn = $derived(
		links.flatMap((l) => {
			const from = stepByID(l.from_step_id);
			// An explicit "Ends the run" (no target) is a marker on the output, not a line.
			if (!from || !l.to_step_id) return [];
			const to = stepByID(l.to_step_id);
			if (!to) return [];
			const a = outputNode(at(from.id), outputRow(from, l.answer_id ?? null));
			const pts = route(a, inputNode(at(to.id)), obstacles);
			const out = l.answer_id ? ((from.answers ?? []).find((x) => x.id === l.answer_id)?.label ?? 'answer') : ANY_ANSWER;
			return [{ link: l, d: pathD(pts), mid: pathMid(pts), from, toName: to.name, out }];
		})
	);
	/** The line from Start to the first step. */
	const startLine = $derived.by(() => {
		const first = steps[0];
		return first ? pathD(route(startOutput(startAt), inputNode(at(first.id)), obstacles)) : null;
	});
	const endsRun = (stepID: string, answerID: string | null) => links.some((l) => l.from_step_id === stepID && (l.answer_id ?? null) === answerID && !l.to_step_id);
	const selected = $derived(drawn.find((d) => d.link.id === selectedLink));
	/** The link whose pointer is over it (mouse): its end handles show on hover, on selection and while one is dragged. */
	let hoverLink: string | null = $state(null);
	const HANDLE_OFFSET = 28;
	/** The handles' reach in world pixels: 44 screen pixels across at any zoom. */
	const handleR = $derived(Math.max(22, 22 / zoom));
	const handleOff = $derived(Math.max(HANDLE_OFFSET, HANDLE_OFFSET / zoom));
	const relinking = (g: Gesture | null) => (g?.kind === 'relink' ? g.linkID : null);
	const handleLink = $derived(relinking(gesture) ?? selectedLink ?? hoverLink);
	/** The end handles of the shown link: one at each end, on the line a little way out of the output and in front of the input. */
	const handles = $derived.by(() => {
		if (!canManage || !handleLink) return [];
		if (handleLink === START_ID) {
			const first = steps[0];
			if (!first) return [];
			const b = inputNode(at(first.id));
			return [{ end: 'target' as const, link: { id: START_ID, from_step_id: START_ID, answer_id: null, to_step_id: first.id }, x: b.x - handleOff, y: b.y, r: handleR, label: 'Start' }];
		}
		const d = drawn.find((x) => x.link.id === handleLink);
		if (!d) return [];
		const a = outputNode(at(d.from.id), outputRow(d.from, d.link.answer_id ?? null));
		const to = stepByID(d.link.to_step_id ?? '');
		if (!to) return [];
		const b = inputNode(at(to.id));
		const sx = a.x + handleOff;
		const tx = b.x - handleOff;
		// Ends closer than two reaches: the target keeps its whole reach and the source gets what is left, so it cannot steal the target.
		const gap = Math.hypot(tx - sx, b.y - a.y);
		const sr = gap >= 2 * handleR ? handleR : Math.max(0, gap - handleR);
		const label = `${d.out} of ${d.from.name}`;
		return [
			...(sr > 0 ? [{ end: 'source' as const, link: d.link, x: sx, y: a.y, r: sr, label }] : []),
			{ end: 'target' as const, link: d.link, x: tx, y: b.y, r: handleR, label }
		];
	});
	async function removeLink(id: string) {
		selectedLink = null;
		await run(async () => {
			await linkReg.remove(id);
			await loadLinks();
		}, 'link');
	}
	const linkKey = (e: KeyboardEvent, id: string) => {
		if (e.key === 'Enter' || e.key === ' ') {
			e.preventDefault();
			selectedLink = id;
		}
	};

	/** A dialog hides the page behind it, so a refused write is shown inside it. */
	const dialogOpen = $derived(promptFor !== null || output !== null || confirmDelete !== null || confirmMove !== null);
	const preview = (s: WorkflowStep) => (s.prompt ?? '').trim();
	const dragLine = $derived.by(() => {
		const g = gesture;
		if (g?.kind === 'relink' && dragTo) {
			if (g.end === 'source') return pathD(route(dragTo, inputNode(at(g.toID)), obstacles));
			if (g.stepID === START_ID) return pathD(route(startOutput(startAt), dragTo));
			const s = stepByID(g.stepID);
			return s ? pathD(route(outputNode(at(s.id), outputRow(s, g.answerID)), dragTo)) : null;
		}
		if (g?.kind !== 'link' || !dragTo) return null;
		if (g.stepID === START_ID) return pathD(route(startOutput(startAt), dragTo));
		const s = stepByID(g.stepID);
		return s ? pathD(route(outputNode(at(s.id), outputRow(s, g.answerID)), dragTo)) : null;
	});
</script>
<svelte:window onpointerup={windowEnd} onpointercancel={windowEnd} onlostpointercapture={release} onblur={() => document.documentElement.classList.remove(SELECTING)} />

<div class="graph-editor">
	{#if actionError && !dialogOpen}<p class="error" role="alert">{actionError}</p>{/if}
	{#if loading}
		<p role="status">Loading steps…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else}
		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div class="viewport" data-testid="graph" bind:this={viewport} onpointerdown={downBackground} onpointermove={move} onpointerup={up} onpointercancel={cancel} onwheel={wheel} ondblclick={dblclick}>
			<div class="world" style="transform: translate({pan.x}px, {pan.y}px) scale({zoom})">
				<svg class="links" width="1" height="1" overflow="visible" aria-hidden={false}>
					{#if startLine}
						{#if canManage}<path class="hit" data-nopan role="button" tabindex="-1" aria-label="Link from Start" d={startLine} data-link-hit="start" onclick={() => (selectedLink = START_ID)} onkeydown={(e) => linkKey(e, START_ID)} onpointerenter={() => (hoverLink = START_ID)} onpointerleave={() => (hoverLink = null)} />{/if}
						<path class="line" class:on={selectedLink === START_ID} d={startLine} data-link="start" />
					{/if}
					{#each drawn as d (d.link.id)}
						{#if canManage}
							<path class="hit" data-nopan role="button" tabindex="0" aria-label="Link from {d.out} of {d.from.name} to {d.toName}" d={d.d} onclick={() => (selectedLink = d.link.id)} onpointerenter={() => (hoverLink = d.link.id)} onpointerleave={() => (hoverLink = null)} onkeydown={(e) => linkKey(e, d.link.id)} />
						{/if}
						<path class="line" class:on={selectedLink === d.link.id} d={d.d} data-link={d.link.id} />
					{/each}
					{#if dragLine}<path class="line drag" d={dragLine} />{/if}
				</svg>

				<div class="start" data-nopan data-start style="left: {startAt.x}px; top: {startAt.y}px; width: {START_W}px; height: {START_H}px">
					{#if canManage}
						<span class="start-body" role="presentation" onpointerdown={startStartMove}>Start</span>
						<button type="button" class="node out" data-node="out" data-step={START_ID} data-answer="start" data-cx={startOutput(startAt).x} data-cy={startOutput(startAt).y} aria-label="Output of Start" onpointerdown={startStartLink} onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && e.preventDefault()}></button>
					{:else}
						<span class="start-body">Start</span>
						<span class="node out" data-node="out" data-step={START_ID} data-answer="start"></span>
					{/if}
				</div>

				{#each steps as s, i (s.id)}
					{@const p = at(s.id)}
					<div class="card" data-nopan data-card={s.id} style="left: {p.x}px; top: {p.y}px; width: {CARD_W}px; height: {cardHeight(s, warningsOf(s.id).length)}px">
						<span class="node in" data-node="in" data-step={s.id} data-cx={inputNode(p).x} data-cy={inputNode(p).y} style="left: 0; top: {HEAD_H / 2}px"></span>
						{#if canManage}<button type="button" class="corner" aria-label="Delete {s.name}" title="Delete {s.name}" onclick={() => (confirmDelete = s)}>×</button>{/if}
						<div class="head" style="height: {HEAD_H}px">
							{#if canManage}
								<span class="handle" role="button" tabindex="-1" aria-label="Move {s.name}" data-handle={s.id} onpointerdown={(e) => startCard(e, s)}>⠿</span>
								<input class="title" aria-label="Name of step {i + 1}" value={s.name} maxlength="200" onchange={(e) => rename(s, e.currentTarget.value)} />
							{:else}
								<span class="title text">{s.name}</span>
							{/if}
						</div>
						<div class="body" style="height: {BODY_H}px">
							<p class="prompt" title={preview(s)}>{preview(s) || 'No prompt yet.'}</p>
							{#if canManage}
								<div class="actions">
									<button type="button" class="chip" onclick={() => openPrompt(s)}>Edit prompt<span class="sr-only"> of {s.name}</span></button>
								</div>
							{/if}
						</div>
						{#each s.answers ?? [] as a, k (a.id)}
							<!-- svelte-ignore a11y_no_static_element_interactions -->
							<div class="out" class:revealed={revealed === `${s.id}:${a.id}`} style="height: {OUT_H}px" onpointerenter={(e) => e.pointerType === 'mouse' && (revealed = `${s.id}:${a.id}`)} onpointerleave={(e) => e.pointerType === 'mouse' && revealed === `${s.id}:${a.id}` && (revealed = null)}>
								{#if canManage}
									<button type="button" class="remove" aria-label="Remove answer {a.label} of {s.name}" title="Remove answer {a.label}" disabled={busy} onclick={(e) => tapRemove(e, s, a.id)}>×</button>
								{/if}
								<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
								<span class="label" title={a.condition || undefined} onclick={() => (revealed = revealed === `${s.id}:${a.id}` ? null : `${s.id}:${a.id}`)}>{a.label}</span>
								{#if canManage}
									<button type="button" class="node out" class:fresh={freshAnswer === a.id} data-node="out" data-step={s.id} data-answer={a.id} data-row={k} data-cx={outputNode(p, k).x} data-cy={outputNode(p, k).y} aria-label="Output {a.label} of {s.name}" onpointerdown={(e) => startLink(e, s, a.id)} onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), openOutput(s, a.id))}></button>
								{:else}
									<span class="node out" data-node="out" data-step={s.id} data-answer={a.id} data-cx={outputNode(p, k).x} data-cy={outputNode(p, k).y}></span>
								{/if}
								{#if endsRun(s.id, a.id)}<span class="end-mark" role="img" aria-label="Ends the run" title="Ends the run"></span>{/if}
							</div>
						{/each}
						<div class="out plus" style="height: {OUT_H}px">
							{#if canManage}<button type="button" class="node add" aria-label="Add an answer to {s.name}" title="Add an answer" onclick={() => openNewAnswer(s)}>+</button>{/if}
						</div>
						<div class="out any" style="height: {OUT_H}px">
							<span class="label implicit" title="Every step has this output: the fall-through when no answer above is chosen.">{ANY_ANSWER}{linkOf(s.id, null) ? '' : ' · ends run'}</span>
							{#if canManage}
								<button type="button" class="node out" data-node="out" data-step={s.id} data-answer="any" data-row={(s.answers?.length ?? 0) + 1} data-cx={outputNode(p, (s.answers?.length ?? 0) + 1).x} data-cy={outputNode(p, (s.answers?.length ?? 0) + 1).y} aria-label="Output Any of {s.name}" onpointerdown={(e) => startLink(e, s, null)} onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), openOutput(s, null))}></button>
							{:else}
								<span class="node out" data-node="out" data-step={s.id} data-answer="any"></span>
							{/if}
							{#if endsRun(s.id, null)}<span class="end-mark" role="img" aria-label="Ends the run" title="Ends the run"></span>{/if}
						</div>
						{#each warningsOf(s.id) as w, k (k)}<p class="card-warning" title={w.message}>{w.message}</p>{/each}
					</div>
				{/each}
				<!-- The end handles of a link, above the cards so they can be grabbed over an output or an input node. -->
				<svg class="handles" width="1" height="1" overflow="visible">
					{#each handles as h (h.end)}
						<g data-nopan role="button" tabindex="-1" aria-label="Reroute the {h.end} end of the link from {h.label}" data-relink={h.end} data-link-id={h.link.id} data-cx={h.x} data-cy={h.y} onpointerenter={() => (hoverLink = h.link.id)} onpointerleave={() => (hoverLink = null)} onpointerdown={(e) => startRelink(e, h.link, h.end)}>
							<circle class="handle-hit" cx={h.x} cy={h.y} r={h.r} />
							<circle class="handle-dot" cx={h.x} cy={h.y} r="6" />
						</g>
					{/each}
				</svg>
			</div>
			<div class="status" data-nopan>
				{#if validation}
					{#if validation.ok}<span class="ok">No warnings.</span>{:else}<span class="warning">{validation.warnings?.length ?? 0} {(validation.warnings?.length ?? 0) === 1 ? 'warning' : 'warnings'}</span>{/if}
				{/if}
				{#if steps.length === 0}<span class="empty">{canManage ? 'No steps yet. Double-click to add one.' : 'This workflow has no steps yet.'}</span>{/if}
			</div>
			<div class="toolbar" data-nopan role="toolbar" aria-label="Editor tools">
				{#if canManage}
					<button type="button" class="glyph" aria-label="Add a step" title="Add a step" disabled={busy} onclick={addStep}>
						<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><rect x="1.5" y="3.5" width="9" height="9" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.4" /><path d="M13 1.5v5M10.5 4h5" stroke="currentColor" stroke-width="1.4" /></svg>
					</button>
				{/if}
				<button type="button" class="glyph" aria-label="Zoom out" title="Zoom out" onclick={() => zoomBy(1 / 1.25)}>−</button>
				<button type="button" class="glyph" aria-label="Zoom in" title="Zoom in" onclick={() => zoomBy(1.25)}>+</button>
				<button type="button" class="glyph" aria-label="Fit" title="Fit" onclick={fit}>
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M1.5 5.5v-4h4M10.5 1.5h4v4M14.5 10.5v4h-4M5.5 14.5h-4v-4" fill="none" stroke="currentColor" stroke-width="1.4" /></svg>
				</button>
			</div>
			{#if selected && canManage}
				<button type="button" class="link-remove" style="left: {selected.mid.x * zoom + pan.x}px; top: {selected.mid.y * zoom + pan.y}px" onclick={() => removeLink(selected.link.id)}>Remove link</button>
			{/if}
		</div>
	{/if}

	{#if promptFor}
		<ConfirmDialog title="Prompt of {promptFor.name}" confirmLabel="Save prompt" busyLabel="Saving…" danger={false} {busy} oncancel={() => (promptFor = null)} onconfirm={savePrompt}>
			<label class="field">Prompt<textarea rows="12" maxlength="20000" bind:value={promptText}></textarea></label>
			<div class="field"><label for="graph-skill">Skill (optional)</label><NamePicker id="graph-skill" label="Skill (optional)" bind:value={skillText} names={skillNames} status={skillStatus} complete={skillComplete} disabled={busy} resetKey={promptFor.id} /></div>
			<div class="field"><label for="graph-profile">Profile (optional)</label><NamePicker id="graph-profile" label="Profile (optional)" bind:value={profileText} names={profileNames} status={profileStatus} complete={profileComplete} disabled={busy} describedby="graph-profile-note" resetKey={promptFor.id} /></div>
			<p class="field-note" id="graph-profile-note">The profile the step runs on, None is the project’s default. Choose Other for a name that is not listed.</p>
			<ResourceLimitsFields idPrefix="graph" bind:value={limitsText} disabled={busy} bind:ceiling={limitsCeiling} />
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
		</ConfirmDialog>
	{/if}

	{#if output}
		{@const o = output}
		<ConfirmDialog title={o.isNew ? `New answer of ${o.step.name}` : o.answer ? `Answer ${o.answer.label} of ${o.step.name}` : `Any of ${o.step.name}`} confirmLabel="Save" busyLabel="Saving…" danger={false} {busy} oncancel={() => (output = null)} onconfirm={saveOutput}>
			{#if o.isNew || o.answer}
				<label class="field">Label<input type="text" maxlength="200" bind:value={label} /></label>
				<label class="field">Condition: when to choose it<textarea rows="3" maxlength="1000" bind:value={condition}></textarea></label>
			{/if}
			{#if !o.isNew}
				<label class="field">
					Next step
					<select value={target} onchange={(e) => (target = e.currentTarget.value)}>
						<option value="">{o.answer ? 'Follows Any' : 'No link (the run ends)'}</option>
						{#each steps as t (t.id)}<option value={t.id}>{t.name}</option>{/each}
						<option value="end">Ends the run</option>
					</select>
				</label>
			{:else}
				{@const any = linkOf(o.step.id, null)}
				<p class="field-note">Drag from the new output to a step to link it. Until then {any ? `it follows Any (${targetName(any.to_step_id)}).` : 'the run ends here.'}</p>
			{/if}
			{#if outputError}<p class="error" role="alert">{outputError}</p>{/if}
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
			{#if o.answer}<button type="button" class="button danger" disabled={busy} onclick={removeAnswer}>Remove answer</button>{/if}
		</ConfirmDialog>
	{/if}

	{#if confirmMove}
		{@const m = confirmMove}
		<ConfirmDialog title="Move the link to {outputName(m.stepID, m.answerID)}?" confirmLabel="Move link" busyLabel="Moving…" danger={false} {busy} oncancel={() => (confirmMove = null)} onconfirm={acceptMove}>
			<p>Move the link of {outputName(m.link.from_step_id, m.link.answer_id ?? null)} to {outputName(m.stepID, m.answerID)}, so it goes to {targetName(m.link.to_step_id)}.</p>
			{#each moveNotes(m) as n (n)}<p>{n}</p>{/each}
		</ConfirmDialog>
	{/if}

	{#if confirmDelete}
		{@const d = confirmDelete}
		<ConfirmDialog title="Delete {d.name}?" confirmLabel="Delete step" busyLabel="Deleting…" {busy} oncancel={() => (confirmDelete = null)} onconfirm={() => removeStep(d)}>
			<p>This removes the step, its answers and every link to or from it.</p>
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
		</ConfirmDialog>
	{/if}
</div>

<style>
	.graph-editor {
		display: flex;
		flex-direction: column;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
		min-height: 0;
		flex: 1;
	}
	.graph-editor :global(.button),
	.chip,
	.link-remove {
		min-height: 44px;
		min-width: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
	/* The editor fills its container: the page gives the section a height, and the viewport takes what is left. */
	.viewport {
		position: relative;
		overflow: hidden;
		flex: 1;
		min-height: 360px;
		touch-action: none;
		cursor: grab;
		user-select: none;
		-webkit-user-select: none;
		-webkit-touch-callout: none;
		border: var(--edge-width) solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
	}
	/* The tools: small glyphs in the top-right corner, with the 44px touch target as an invisible hit area. */
	.toolbar {
		position: absolute;
		top: var(--space-xs, 0.25rem);
		right: var(--space-xs, 0.25rem);
		display: flex;
		gap: var(--space-xs, 0.25rem);
		cursor: default;
	}
	.glyph {
		position: relative;
		display: inline-grid;
		place-items: center;
		width: 28px;
		height: 28px;
		padding: 0;
		font: inherit;
		line-height: 1;
		color: var(--ink);
		background: var(--surface);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		cursor: pointer;
	}
	.glyph:disabled {
		opacity: 0.5;
	}
	.status {
		position: absolute;
		top: var(--space-xs, 0.25rem);
		left: var(--space-xs, 0.25rem);
		display: flex;
		gap: var(--space-s, 0.5rem);
		font-size: 0.85rem;
		cursor: default;
	}
	.world {
		position: absolute;
		left: 0;
		top: 0;
		transform-origin: 0 0;
	}
	.links {
		position: absolute;
		left: 0;
		top: 0;
		overflow: visible;
	}
	.line {
		fill: none;
		stroke: var(--ink-dim);
		stroke-width: 2;
		stroke-linejoin: round;
		pointer-events: none;
	}
	.line.on {
		stroke: var(--tone-red);
	}
	.line.drag {
		stroke-dasharray: 6 4;
	}
	.handles {
		position: absolute;
		left: 0;
		top: 0;
		overflow: visible;
	}
	.handle-dot {
		fill: var(--surface);
		stroke: var(--ink);
		stroke-width: 2;
		cursor: grab;
	}
	/* The 44px target: a 22px radius, invisible; the dot is small. */
	.handle-hit {
		fill: transparent;
		cursor: grab;
		touch-action: none;
	}
	.hit {
		fill: none;
		stroke: transparent;
		stroke-width: 28;
		cursor: pointer;
	}
	.card,
	.start {
		position: absolute;
		box-sizing: border-box;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		cursor: default;
	}
	.start {
		display: grid;
		place-items: center;
		font-weight: var(--font-semibold);
	}
	.start-body {
		display: grid;
		place-items: center;
		width: 100%;
		height: 100%;
		cursor: grab;
		touch-action: none;
		user-select: none;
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
	/* user-select: none above would stop iOS focusing a field, so the fields opt back in. */
	.viewport :global(input),
	.viewport :global(textarea),
	.viewport :global([contenteditable]) {
		user-select: text;
		-webkit-user-select: text;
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
	.node {
		position: absolute;
		width: 18px;
		height: 18px;
		box-sizing: border-box;
		margin: 0;
		padding: 0;
		border: 2px solid var(--ink-dim);
		border-radius: 50%;
		background: var(--surface);
		transform: translate(-50%, -50%);
	}
	.node.out.fresh {
		border-color: var(--accent);
		box-shadow: 0 0 0 4px color-mix(in srgb, var(--accent) 35%, transparent);
	}
	.node.out {
		right: -9px;
		top: 50%;
		transform: translateY(-50%);
		touch-action: none;
		cursor: crosshair;
	}
	/* The + that adds an output: the same dot, on the same line as the output nodes. */
	.node.add {
		right: -9px;
		top: 50%;
		transform: translateY(-50%);
		display: grid;
		place-items: center;
		font: inherit;
		font-size: 0.8rem;
		line-height: 1;
		color: var(--ink-dim);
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
	button.node::after,
	.corner::after,
	.remove::after {
		content: '';
		position: absolute;
		inset: -13px;
	}
	@media (pointer: coarse) {
		.glyph::after {
			content: '';
			position: absolute;
			inset: -8px;
		}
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
	.link-remove {
		position: absolute;
		transform: translate(-50%, -50%);
		font: inherit;
	}
	.field-note {
		margin: 0;
		color: var(--ink-dim);
	}
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		font-weight: var(--font-semibold);
	}
	.field input,
	.field textarea,
	.field select {
		font: inherit;
		min-height: 44px;
		width: 100%;
		box-sizing: border-box;
	}
	.error {
		margin: 0;
		color: var(--tone-red);
	}
	.warning {
		color: var(--tone-amber);
	}
	.ok,
	.empty {
		color: var(--ink-dim);
		margin: 0;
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
