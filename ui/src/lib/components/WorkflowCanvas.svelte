<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ANY_ANSWER, workflowStepErrorText, workflowStepsRegistry, type StepAnswer, type WorkflowStep } from '$lib/api/workflowSteps';
	import { workflowLinkErrorText, workflowLinksRegistry, type WorkflowStepLink, type WorkflowValidation } from '$lib/api/workflowLinks';
	import { ApiError } from '$lib/api';
	import { CARD_W, DROP_R, END_H, END_W, HEAD_H, BODY_H, OUT_H, autoLayout, cardHeight, clampZoom, curve, curveMid, inputNode, outputNode, outputRow, type Point } from '$lib/workflowCanvas';

	/**
	 * The canvas graph editor for a workflow's steps and links (IMM-3038, story IMM-3033). Each step is a card
	 * with an input node on the left and an output node on the right for every declared answer, `Any` last and
	 * always present. A drag from an output to an input node (or to End) sets the link; a tap on an output, or on
	 * a link, opens the non-drag path. Pointer Events carry mouse, pen and touch alike. Positions are saved with one
	 * layout request after a drag settles. Readers see the same canvas with no controls. Every write goes through
	 * the registries, and the server's words are shown for a refusal.
	 */
	let {
		orgID,
		workflowID,
		canManage = false,
		loadSkills = async () => []
	}: { orgID: string; workflowID: string; canManage?: boolean; loadSkills?: () => Promise<string[]> } = $props();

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

	/** The End node sits right of everything. */
	const endAt = $derived.by((): Point => {
		let x = 0;
		let y = 0;
		for (const s of steps) x = Math.max(x, at(s.id).x + CARD_W);
		if (steps.length > 0) y = at(steps[0].id).y;
		return { x: x + 100, y };
	});
	const endIn = $derived<Point>({ x: endAt.x, y: endAt.y + END_H / 2 });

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
		void loadSkills()
			.then((n) => (skillNames = [...new Set(n)].sort()))
			.catch(() => (skillNames = []));
		await load();
		fit();
	});
	onDestroy(() => {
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
	/** Fit every card and End in the viewport. A viewport with no size (not laid out) is left alone. */
	function fit() {
		const { w, h } = viewSize();
		if (w === 0 || h === 0 || steps.length === 0) return;
		let x0 = Infinity;
		let y0 = Infinity;
		let x1 = -Infinity;
		let y1 = -Infinity;
		for (const s of steps) {
			const p = at(s.id);
			x0 = Math.min(x0, p.x);
			y0 = Math.min(y0, p.y);
			x1 = Math.max(x1, p.x + CARD_W);
			y1 = Math.max(y1, p.y + cardHeight(s, warningsOf(s.id).length));
		}
		x1 = Math.max(x1, endAt.x + END_W);
		const pad = 24;
		const z = clampZoom(Math.min((w - 2 * pad) / (x1 - x0), (h - 2 * pad) / (y1 - y0), 1));
		zoom = z;
		pan = { x: (w - (x1 - x0) * z) / 2 - x0 * z, y: (h - (y1 - y0) * z) / 2 - y0 * z };
	}

	type Gesture =
		| { kind: 'pan'; start: Point; from: Point }
		| { kind: 'card'; id: string; start: Point; from: Point; prior: Point | undefined; moved: boolean }
		| { kind: 'link'; stepID: string; answerID: string | null; start: Point; moved: boolean };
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

	function downBackground(e: PointerEvent) {
		if ((e.target as Element).closest('[data-nopan]')) return;
		selectedLink = null;
		// A second finger while a card or a link is held is not a pinch: the held gesture goes on.
		if (gesture && gesture.kind !== 'pan') return;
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
		else if (g.kind === 'card') {
			if (Math.hypot(dx, dy) > 0) g.moved = true;
			moved = { ...moved, [g.id]: { x: g.from.x + dx / zoom, y: g.from.y + dy / zoom } };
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
		if (!g) return;
		if (g.kind === 'card' && g.moved) scheduleSave();
		if (g.kind === 'link') {
			const from = stepByID(g.stepID);
			if (!from) return;
			if (!g.moved) {
				openOutput(from, g.answerID);
				return;
			}
			const p = to ?? toWorld(cx(e), cy(e));
			void connect(from, g.answerID, dropTarget(p));
		}
	}

	/** What a link dropped at a world point lands on: a step's input node, End, or nothing. */
	function dropTarget(p: Point): { stepID: string | null } | null {
		// At least 44 screen pixels wide, whatever the zoom: at Fit on a phone 30 world pixels would be a few.
		const r = Math.max(DROP_R, 44 / zoom);
		if (Math.hypot(p.x - endIn.x, p.y - endIn.y) <= r || (p.x >= endAt.x && p.x <= endAt.x + END_W && p.y >= endAt.y && p.y <= endAt.y + END_H)) return { stepID: null };
		for (const s of steps) {
			const n = inputNode(at(s.id));
			if (Math.hypot(p.x - n.x, p.y - n.y) <= r) return { stepID: s.id };
		}
		return null;
	}

	function wheel(e: WheelEvent) {
		e.preventDefault();
		zoomAbout(zoom * Math.exp(-e.deltaY * 0.0015), e.clientX ?? 0, e.clientY ?? 0);
	}

	function startCard(e: PointerEvent, s: WorkflowStep) {
		if (!canManage) return;
		e.stopPropagation();
		capture(e);
		gesture = { kind: 'card', id: s.id, start: { x: cx(e), y: cy(e) }, from: at(s.id), prior: moved[s.id], moved: false };
	}

	function startLink(e: PointerEvent, s: WorkflowStep, answerID: string | null) {
		if (!canManage) return;
		e.stopPropagation();
		capture(e);
		gesture = { kind: 'link', stepID: s.id, answerID, start: { x: cx(e), y: cy(e) }, moved: false };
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

	async function run(what: () => Promise<void>, kind: 'step' | 'link' = 'step') {
		busy = true;
		actionError = null;
		try {
			await what();
		} catch (e) {
			actionError = kind === 'link' ? workflowLinkErrorText(e, 'change') : workflowStepErrorText(e, 'change');
			if (e instanceof ApiError && (e.status === 404 || e.status === 422)) await load(true);
		} finally {
			busy = false;
		}
	}

	async function connect(from: WorkflowStep, answerID: string | null, target: { stepID: string | null } | null) {
		if (!target) return;
		await run(async () => {
			await linkReg.set(from.id, answerID, target.stepID);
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

	async function addStep() {
		let n = steps.length + 1;
		while (steps.some((s) => s.name === `Step ${n}`)) n++;
		await run(async () => {
			await reg.create({ name: `Step ${n}` });
			await load(true);
		});
	}

	async function makeFirst(s: WorkflowStep) {
		await run(async () => {
			await reg.patch(s.id, { position: 0 });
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
	function openPrompt(s: WorkflowStep) {
		actionError = null;
		promptFor = s;
		promptText = s.prompt ?? '';
		skillText = s.skill ?? '';
		profileText = s.profile ?? '';
	}
	async function savePrompt() {
		const s = promptFor;
		if (!s) return;
		await run(async () => {
			await reg.patch(s.id, { prompt: promptText, skill: skillText.trim(), profile: profileText.trim() });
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
				if (id && target !== '') await linkReg.set(s.id, id, target === 'end' ? null : target);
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
	async function removeAnswer() {
		const o = output;
		if (!o?.answer) return;
		const a = o.answer;
		await run(async () => {
			await reg.patch(o.step.id, { answers: (o.step.answers ?? []).filter((x) => x.id !== a.id).map((x) => ({ id: x.id, label: x.label })) });
			output = null;
			await load(true);
		});
	}

	// ---- links to draw -----------------------------------------------------------------------------------------------

	let selectedLink: string | null = $state(null);
	const drawn = $derived(
		links.flatMap((l) => {
			const from = stepByID(l.from_step_id);
			if (!from) return [];
			const a = outputNode(at(from.id), outputRow(from, l.answer_id ?? null));
			let b: Point;
			let toName = 'End';
			if (l.to_step_id) {
				const to = stepByID(l.to_step_id);
				if (!to) return [];
				b = inputNode(at(to.id));
				toName = to.name;
			} else b = endIn;
			const out = l.answer_id ? ((from.answers ?? []).find((x) => x.id === l.answer_id)?.label ?? 'answer') : ANY_ANSWER;
			return [{ link: l, d: curve(a, b), mid: curveMid(a, b), from, toName, out }];
		})
	);
	const selected = $derived(drawn.find((d) => d.link.id === selectedLink));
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
	const dialogOpen = $derived(promptFor !== null || output !== null || confirmDelete !== null);
	const preview = (s: WorkflowStep) => (s.prompt ?? '').trim();
	const dragLine = $derived.by(() => {
		const g = gesture;
		if (g?.kind !== 'link' || !dragTo) return null;
		const s = stepByID(g.stepID);
		return s ? curve(outputNode(at(s.id), outputRow(s, g.answerID)), dragTo) : null;
	});
</script>

<div class="graph-editor">
	{#if actionError && !dialogOpen}<p class="error" role="alert">{actionError}</p>{/if}
	{#if loading}
		<p role="status">Loading steps…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else}
		<div class="toolbar">
			{#if canManage}<button type="button" class="button" disabled={busy} onclick={addStep}>Add a step</button>{/if}
			<button type="button" class="button" aria-label="Zoom out" onclick={() => zoomBy(1 / 1.25)}>−</button>
			<button type="button" class="button" aria-label="Zoom in" onclick={() => zoomBy(1.25)}>+</button>
			<button type="button" class="button" onclick={fit}>Fit</button>
			{#if validation}
				{#if validation.ok}<span class="ok">No warnings.</span>{:else}<span class="warning">{validation.warnings?.length ?? 0} {(validation.warnings?.length ?? 0) === 1 ? 'warning' : 'warnings'}</span>{/if}
			{/if}
		</div>
		{#if steps.length === 0}<p class="empty">This workflow has no steps yet.</p>{/if}
		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div class="viewport" data-testid="graph" bind:this={viewport} onpointerdown={downBackground} onpointermove={move} onpointerup={up} onpointercancel={cancel} onwheel={wheel}>
			<div class="world" style="transform: translate({pan.x}px, {pan.y}px) scale({zoom})">
				<svg class="links" width="1" height="1" overflow="visible" aria-hidden={false}>
					{#each drawn as d (d.link.id)}
						{#if canManage}
							<path class="hit" data-nopan role="button" tabindex="0" aria-label="Link from {d.out} of {d.from.name} to {d.toName}" d={d.d} onclick={() => (selectedLink = d.link.id)} onkeydown={(e) => linkKey(e, d.link.id)} />
						{/if}
						<path class="line" class:on={selectedLink === d.link.id} d={d.d} data-link={d.link.id} />
					{/each}
					{#if dragLine}<path class="line drag" d={dragLine} />{/if}
				</svg>

				<div class="end" data-end style="left: {endAt.x}px; top: {endAt.y}px; width: {END_W}px; height: {END_H}px">
					<span class="node in" data-node="in" data-step="end" style="left: 0; top: {END_H / 2}px"></span>
					End
				</div>

				{#each steps as s, i (s.id)}
					{@const p = at(s.id)}
					<div class="card" data-nopan data-card={s.id} style="left: {p.x}px; top: {p.y}px; width: {CARD_W}px; height: {cardHeight(s, warningsOf(s.id).length)}px">
						<span class="node in" data-node="in" data-step={s.id} data-cx={inputNode(p).x} data-cy={inputNode(p).y} style="left: 0; top: {HEAD_H / 2}px"></span>
						<div class="head" style="height: {HEAD_H}px">
							{#if canManage}
								<span class="handle" role="button" tabindex="-1" aria-label="Move {s.name}" data-handle={s.id} onpointerdown={(e) => startCard(e, s)}>⠿</span>
								<input class="title" aria-label="Name of step {i + 1}" value={s.name} maxlength="200" onchange={(e) => rename(s, e.currentTarget.value)} />
							{:else}
								<span class="title text">{s.name}</span>
							{/if}
							{#if i === 0}<span class="first" title="The first step: the run starts here">Start</span>{/if}
						</div>
						<div class="body" style="height: {BODY_H}px">
							<p class="prompt" title={preview(s)}>{preview(s) || 'No prompt yet.'}</p>
							{#if canManage}
								<div class="actions">
									<button type="button" class="chip" onclick={() => openPrompt(s)}>Edit prompt<span class="sr-only"> of {s.name}</span></button>
									{#if i !== 0}<button type="button" class="chip" disabled={busy} onclick={() => makeFirst(s)}>Make first<span class="sr-only">: {s.name}</span></button>{/if}
									<button type="button" class="chip danger" onclick={() => (confirmDelete = s)}>Delete<span class="sr-only"> {s.name}</span></button>
								</div>
							{/if}
						</div>
						{#each s.answers ?? [] as a, k (a.id)}
							<div class="out" style="height: {OUT_H}px">
								<span class="label" title={a.condition || undefined}>{a.label}</span>
								{#if canManage}
									<button type="button" class="node out" data-node="out" data-step={s.id} data-answer={a.id} data-row={k} data-cx={outputNode(p, k).x} data-cy={outputNode(p, k).y} aria-label="Output {a.label} of {s.name}" onpointerdown={(e) => startLink(e, s, a.id)} onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), openOutput(s, a.id))}></button>
								{:else}
									<span class="node out" data-node="out" data-step={s.id} data-answer={a.id} data-cx={outputNode(p, k).x} data-cy={outputNode(p, k).y}></span>
								{/if}
							</div>
						{/each}
						<div class="out plus" style="height: {OUT_H}px">
							{#if canManage}<button type="button" class="chip" aria-label="Add an answer to {s.name}" onclick={() => openNewAnswer(s)}>+</button>{/if}
						</div>
						<div class="out any" style="height: {OUT_H}px">
							<span class="label implicit" title="Every step has this output: the fall-through when no answer above is chosen.">{ANY_ANSWER}{linkOf(s.id, null) ? '' : ' · ends run'}</span>
							{#if canManage}
								<button type="button" class="node out" data-node="out" data-step={s.id} data-answer="any" data-row={(s.answers?.length ?? 0) + 1} data-cx={outputNode(p, (s.answers?.length ?? 0) + 1).x} data-cy={outputNode(p, (s.answers?.length ?? 0) + 1).y} aria-label="Output Any of {s.name}" onpointerdown={(e) => startLink(e, s, null)} onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && (e.preventDefault(), openOutput(s, null))}></button>
							{:else}
								<span class="node out" data-node="out" data-step={s.id} data-answer="any"></span>
							{/if}
						</div>
						{#each warningsOf(s.id) as w, k (k)}<p class="card-warning" title={w.message}>{w.message}</p>{/each}
					</div>
				{/each}
			</div>
			{#if selected && canManage}
				<button type="button" class="link-remove" style="left: {selected.mid.x * zoom + pan.x}px; top: {selected.mid.y * zoom + pan.y}px" onclick={() => removeLink(selected.link.id)}>Remove link</button>
			{/if}
		</div>
	{/if}

	{#if promptFor}
		<ConfirmDialog title="Prompt of {promptFor.name}" confirmLabel="Save prompt" busyLabel="Saving…" danger={false} {busy} oncancel={() => (promptFor = null)} onconfirm={savePrompt}>
			<label class="field">Prompt<textarea rows="12" maxlength="20000" bind:value={promptText}></textarea></label>
			<label class="field">Skill (optional)<input type="text" list="graph-skill-options" bind:value={skillText} /></label>
			<label class="field">Profile (optional)<input type="text" bind:value={profileText} maxlength="64" autocapitalize="none" autocomplete="off" spellcheck="false" aria-describedby="graph-profile-note" /></label>
			<p class="field-note" id="graph-profile-note">The profile the step runs on, such as coder or reviewer. Empty is the project’s default.</p>
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
			<datalist id="graph-skill-options">{#each skillNames as n (n)}<option value={n}></option>{/each}</datalist>
		</ConfirmDialog>
	{/if}

	{#if output}
		{@const o = output}
		<ConfirmDialog title={o.isNew ? `New answer of ${o.step.name}` : o.answer ? `Answer ${o.answer.label} of ${o.step.name}` : `Any of ${o.step.name}`} confirmLabel="Save" busyLabel="Saving…" danger={false} {busy} oncancel={() => (output = null)} onconfirm={saveOutput}>
			{#if o.isNew || o.answer}
				<label class="field">Label<input type="text" maxlength="200" bind:value={label} /></label>
				<label class="field">Condition: when to choose it<textarea rows="3" maxlength="1000" bind:value={condition}></textarea></label>
			{/if}
			<label class="field">
				Next step
				<select value={target} onchange={(e) => (target = e.currentTarget.value)}>
					<option value="">{o.isNew || o.answer ? 'Follows Any' : 'Ends the run (no link)'}</option>
					{#each steps as t (t.id)}<option value={t.id}>{t.name}</option>{/each}
					<option value="end">End</option>
				</select>
			</label>
			{#if outputError}<p class="error" role="alert">{outputError}</p>{/if}
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
			{#if o.answer}<button type="button" class="button danger" disabled={busy} onclick={removeAnswer}>Remove answer</button>{/if}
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
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	.toolbar {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
		align-items: center;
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
	.viewport {
		position: relative;
		overflow: hidden;
		height: min(70dvh, 640px);
		min-height: 360px;
		touch-action: none;
		cursor: grab;
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		background-image: radial-gradient(var(--border) 1px, transparent 1px);
		background-size: 24px 24px;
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
		stroke-width: 2.5;
		pointer-events: none;
	}
	.line.on {
		stroke: var(--tone-red);
	}
	.line.drag {
		stroke-dasharray: 6 4;
	}
	.hit {
		fill: none;
		stroke: transparent;
		stroke-width: 28;
		cursor: pointer;
	}
	.card,
	.end {
		position: absolute;
		box-sizing: border-box;
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		cursor: default;
	}
	.end {
		display: grid;
		place-items: center;
		font-weight: var(--font-semibold);
	}
	.head {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		padding: 0 var(--space-xs, 0.25rem);
		box-sizing: border-box;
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
	.first {
		font-size: 0.75rem;
		padding: 0 0.4rem;
		border: var(--edge-width) solid var(--border);
		border-radius: 999px;
	}
	.body {
		padding: 0 var(--space-s, 0.5rem);
		box-sizing: border-box;
		overflow: hidden;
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
	.chip.danger {
		color: var(--tone-red);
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
	.node.out {
		right: -9px;
		top: 50%;
		transform: translateY(-50%);
		touch-action: none;
		cursor: crosshair;
	}
	/* The 44px touch target around the dot. */
	button.node::after {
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
