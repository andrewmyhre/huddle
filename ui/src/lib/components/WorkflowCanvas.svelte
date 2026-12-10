<script lang="ts">
	import { onDestroy, onMount, setContext } from 'svelte';
	import { Panel, SvelteFlow, ConnectionLineType, type Connection, type Edge, type Node, type OnConnectEnd, type Viewport } from '@xyflow/svelte';
	import '@xyflow/svelte/dist/base.css';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ANY_ANSWER, workflowStepErrorText, workflowStepsRegistry, type StepAnswer, type StepKind, type WorkflowStep } from '$lib/api/workflowSteps';
	import { workflowsRegistry, type Workflow } from '$lib/api/workflows';
	import { ADDABLE_KINDS, DEFAULT_GATE_ANSWERS, kindLabel, kindOf, showOutputOptions } from '$lib/workflowKinds';
	import StepShowOutputs from './StepShowOutputs.svelte';
	import { linksOfOutput, planTargets, targetValues } from '$lib/workflowLinkPlan';
	import LinkTargetsPicker from './LinkTargetsPicker.svelte';
	import WorkflowKindFields from './WorkflowKindFields.svelte';
	import WorkflowJoinNode from './WorkflowJoinNode.svelte';
	import WorkflowSubWorkflowNode from './WorkflowSubWorkflowNode.svelte';
	import WorkflowForEachNode from './WorkflowForEachNode.svelte';
	import WorkflowApprovalNode from './WorkflowApprovalNode.svelte';
	import { workflowGroupErrorText, workflowGroupsRegistry, type GroupColor, type WorkflowGroup } from '$lib/api/workflowGroups';
	import { workflowLinkErrorText, workflowLinksRegistry, type WorkflowStepLink, type WorkflowValidation } from '$lib/api/workflowLinks';
	import { ApiError } from '$lib/api';
	import NamePicker, { type NameList } from './NamePicker.svelte';
	import StepOutputs from './StepOutputs.svelte';
	import { outputsProblem, toFields, toRows, type FieldRow } from '$lib/api/outputFields';
	import ResourceLimitsFields from './ResourceLimitsFields.svelte';
	import PromptField from './PromptField.svelte';
	import { availableValues } from '$lib/workflowValues';
	import type { WorkflowDeclaredInput } from '$lib/api/workflows';
	import WorkflowFlowBridge, { type FlowApi } from './WorkflowFlowBridge.svelte';
	import WorkflowGroupNode from './WorkflowGroupNode.svelte';
	import WorkflowLinkEdge from './WorkflowLinkEdge.svelte';
	import WorkflowStartNode from './WorkflowStartNode.svelte';
	import WorkflowStepNode from './WorkflowStepNode.svelte';
	import { setCanvasContext, type CanvasContext, type GroupFlowNode, type LinkEdgeData, type StartFlowNode, type StepFlowNode } from './workflowCanvasContext';
	import { validateResourceLimits, type ResourceLimits } from '$lib/api/resourceLimits';
	import { DEFAULT_GROUP_COLOR, GROUP_COLORS, collapsedBox, groupBox, groupNodeID, loadCollapsed, regroup, saveCollapsed } from '$lib/workflowGroups';
	import { ANY_HANDLE, CARD_W, IN_HANDLE, MAX_ZOOM, MIN_ZOOM, START_H, START_HANDLE, START_ID, START_W, autoLayout, cardHeight, cardRect, defaultStartAt, dropRadius, placeAt, type Point, type Rect } from '$lib/workflowCanvas';

	type FinalConnectionState = Parameters<OnConnectEnd>[1];

	/**
	 * The canvas graph editor for a workflow's steps and links (IMM-3038, story IMM-3033), on Svelte Flow (IMM-3168).
	 * Each step is a card (`WorkflowStepNode`) with an input handle on the left and an output handle on the right for
	 * every declared answer, `Any` last and always present. A drag from an output to an input (or to empty canvas) sets
	 * the link; a tap on an output, or on a link, opens the non-drag path. Svelte Flow owns pan, zoom, pinch, node
	 * dragging, the connection line and the hit tests; what stays here is what the workflow means: which writes a
	 * gesture makes, in what order, and what is said when one fails. Positions are saved with one layout request after a
	 * drag settles. Readers see the same canvas with no controls. Every write goes through the registries, and the
	 * server's words are shown for a refusal.
	 *
	 * IMM-3042: a Start node (implicit, no row in the database; its place is kept in this browser) links to the first
	 * step, and dragging its output to a card makes that card first. A double-click on empty canvas, or a link dragged
	 * to empty canvas, creates a step there. There is no End node: an unlinked output ends the run, and an explicit
	 * "Ends the run" is a link with no target, shown as a small marker on the output.
	 *
	 * IMM-3170: visual groups. A group is a labelled box drawn around its member cards (no geometry is stored); a card
	 * dropped inside a box joins it and one dropped outside leaves it. A collapsed group (kept in this browser) is one
	 * box, and the links that cross its edge end on it. Groups never change how a run executes.
	 */
	let {
		orgID,
		workflowID,
		canManage = false,
		loadSkills = async () => null,
		loadProfiles = async () => null,
		inputs = []
	}: { orgID: string; workflowID: string; canManage?: boolean; inputs?: WorkflowDeclaredInput[]; loadSkills?: () => Promise<NameList | null>; loadProfiles?: () => Promise<NameList | null> } = $props();

	/** How long a drag must be quiet before its places are saved. */
	const SAVE_MS = 400;
	/** Pointer travel under this many screen pixels is a tap, not a drag. */
	const TAP = 6;
	const reg = $derived(workflowStepsRegistry(orgID, workflowID));
	const linkReg = $derived(workflowLinksRegistry(orgID, workflowID));
	const groupReg = $derived(workflowGroupsRegistry(orgID, workflowID));

	let steps: WorkflowStep[] = $state([]);
	let links: WorkflowStepLink[] = $state([]);
	let groups: WorkflowGroup[] = $state([]);
	/** The groups drawn as one box: a view preference of this browser, not a shared edit. */
	let collapsed: Set<string> = $state.raw(new Set());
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

	const warningsOf = (id: string) => (validation?.warnings ?? []).filter((w) => w.step_id === id);
	const auto = $derived(autoLayout(steps, links, (id) => warningsOf(id).length));
	const at = (id: string): Point => moved[id] ?? auto[id] ?? { x: 0, y: 0 };
	const stepByID = (id: string) => steps.find((s) => s.id === id);
	/** Every link of an output: more than one is a parallel split (IMM-3164). */
	const linksOf = (stepID: string, answerID: string | null) => linksOfOutput(links, stepID, answerID);
	/** The output's first link, for the places that only need to know whether it goes anywhere. */
	const linkOf = (stepID: string, answerID: string | null) => linksOf(stepID, answerID)[0];
	/** The organization's workflows, for the target picker of a sub-workflow or for-each step. */
	let workflows: Workflow[] = $state([]);
	/** What the step being edited can use: the inputs and the fields of the steps that can run before it. */
	const valuesAt = (id: string) => availableValues({ steps, links, workflows, inputs, selfID: id });
	const calleeName = (s: WorkflowStep) => (s.call_workflow_id ? workflows.find((w) => w.id === s.call_workflow_id)?.name : undefined);

	// ---- groups (IMM-3170) -------------------------------------------------------------------------------------------

	const rectOf = (st: WorkflowStep): Rect => cardRect(st, at(st.id), warningsOf(st.id).length);
	const membersOf = (groupID: string) => steps.filter((st) => st.group_id === groupID);
	/** The box around a group's members, or null while it has none (nothing to draw). */
	const boxOf = (g: WorkflowGroup): Rect | null => groupBox(membersOf(g.id).map(rectOf));
	const isCollapsed = (groupID: string) => collapsed.has(groupID) && groups.some((g) => g.id === groupID) && membersOf(groupID).length > 0;
	/** The collapsed group a step is hidden in, if any. */
	const hiddenIn = (stepID: string): WorkflowGroup | null => {
		const gid = stepByID(stepID)?.group_id;
		return gid && isCollapsed(gid) ? (groups.find((g) => g.id === gid) ?? null) : null;
	};
	/** What is drawn of each group: its box (one small box when collapsed). */
	const groupBoxes = $derived(
		groups.flatMap((g) => {
			const b = boxOf(g);
			return b ? [{ group: g, box: isCollapsed(g.id) ? collapsedBox(b) : b, collapsed: isCollapsed(g.id), count: membersOf(g.id).length }] : [];
		})
	);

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
			await loadGroups();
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

	/** The groups only decorate the graph: when they cannot be read the steps and links are still shown, ungrouped. */
	async function loadGroups() {
		try {
			groups = await groupReg.list();
		} catch {
			// Not known to be gone: keep the remembered collapse state.
			groups = [];
			return;
		}
		// A collapsed group that is gone is forgotten.
		const known = new Set(groups.map((g) => g.id));
		if ([...collapsed].some((id) => !known.has(id))) {
			collapsed = new Set([...collapsed].filter((id) => known.has(id)));
			saveCollapsed(workflowID, collapsed);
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
		collapsed = loadCollapsed(workflowID);
		void workflowsRegistry(orgID)
			.list()
			.then((w) => (workflows = w))
			.catch(() => (workflows = []));
		void loadSkills()
			.then((n) => (n ? ((skillNames = [...new Set(n.names)].sort()), (skillComplete = n.complete), (skillStatus = 'ready')) : (skillStatus = 'unknown')))
			.catch(() => (skillStatus = 'error'));
		void loadProfiles()
			.then((n) => (n ? ((profileNames = [...new Set(n.names)].sort()), (profileComplete = n.complete), (profileStatus = 'ready')) : (profileStatus = 'unknown')))
			.catch(() => (profileStatus = 'error'));
		await load();
	});
	onDestroy(() => {
		selecting(false);
		clearTimeout(saveTimer);
		// A move still waiting for its save (the view was switched within the delay) is sent now.
		const body = Object.entries(moved).map(([id, p]) => ({ id, x: p.x, y: p.y }));
		if (body.length > 0) void reg.setLayout(body).catch(() => undefined);
	});

	// ---- the flow: nodes, edges, view ------------------------------------------------------------------------------

	let viewport: Viewport = $state.raw({ x: 0, y: 0, zoom: 1 });
	let flow: FlowApi | undefined = $state();
	let nodes: Node[] = $state.raw([]);
	let edges: Edge[] = $state.raw([]);
	const nodeTypes = { prompt: WorkflowStepNode, join: WorkflowJoinNode, sub_workflow: WorkflowSubWorkflowNode, for_each: WorkflowForEachNode, approval: WorkflowApprovalNode, start: WorkflowStartNode, group: WorkflowGroupNode };
	const edgeTypes = { link: WorkflowLinkEdge };
	const START_EDGE = 'edge-start';

	/** Every card's rectangle and Start's: what a link keeps clear of. */
	const obstacles = $derived<Rect[]>([startRect, ...steps.filter((s) => !hiddenIn(s.id)).map(rectOf), ...groupBoxes.filter((b) => b.collapsed).map((b) => b.box)]);

	// Pre effects: the flow is built before the page that shows it, so it opens on the steps and Fit has them to fit.
	$effect.pre(() => {
		// The groups come first, so every card is drawn over its box.
		const out: Node[] = groupBoxes.map(
			(b) => ({ id: groupNodeID(b.group.id), type: 'group', position: { x: b.box.x, y: b.box.y }, data: { group: b.group, collapsed: b.collapsed, count: b.count }, width: b.box.w, height: b.box.h, draggable: false, connectable: false, selectable: false, deletable: false, focusable: false }) satisfies GroupFlowNode
		);
		out.push(
			{ id: START_ID, type: 'start', position: startAt, data: {}, width: START_W, height: START_H, draggable: canManage, connectable: canManage, selectable: false, deletable: false, focusable: false } satisfies StartFlowNode
		);
		steps.forEach((s, index) => {
			const warnings = warningsOf(s.id).map((w) => w.message);
			out.push({ id: s.id, type: kindOf(s), position: at(s.id), data: { step: s, index, warnings, callee: calleeName(s) }, width: CARD_W, height: cardHeight(s, warnings.length), dragHandle: '.handle', hidden: !!hiddenIn(s.id), draggable: canManage, connectable: canManage, selectable: false, deletable: false, focusable: false } satisfies StepFlowNode);
		});
		nodes = out;
	});

	$effect.pre(() => {
		const base = { type: 'link', interactionWidth: 28, selectable: false, deletable: false, focusable: canManage, ariaRole: canManage ? 'button' : 'img' } as const;
		const out: Edge[] = [];
		const first = steps[0];
		if (first) {
			// A first step inside a collapsed group is reached through the group's box.
			const into = hiddenIn(first.id);
			const toName = into ? into.label : first.name;
			const data: LinkEdgeData = { label: 'Start', toName, obstacles, start: true, canManage, grouped: !!into };
			out.push({ ...base, id: START_EDGE, source: START_ID, sourceHandle: START_HANDLE, target: into ? groupNodeID(into.id) : first.id, targetHandle: IN_HANDLE, data, ariaLabel: `Link from Start to ${toName}`, ...(into ? { focusable: false, ariaRole: 'img' as const } : {}) });
		}
		const seen = new Set<string>();
		for (const l of links) {
			const from = stepByID(l.from_step_id);
			// An explicit "Ends the run" (no target) is a marker on the output, not a line.
			if (!from || !l.to_step_id) continue;
			const to = stepByID(l.to_step_id);
			if (!to) continue;
			const fromBox = hiddenIn(from.id);
			const toBox = hiddenIn(to.id);
			if (fromBox || toBox) {
				// A link inside one collapsed group is hidden with its cards; one that crosses its edge ends on the box, once per pair.
				if (fromBox && toBox && fromBox.id === toBox.id) continue;
				const source = fromBox ? groupNodeID(fromBox.id) : from.id;
				const sourceHandle = fromBox ? START_HANDLE : (l.answer_id ?? ANY_HANDLE);
				const target = toBox ? groupNodeID(toBox.id) : to.id;
				const key = `${source}|${sourceHandle}|${target}`;
				if (seen.has(key)) continue;
				seen.add(key);
				const fromName = fromBox ? fromBox.label : `${l.answer_id ? ((from.answers ?? []).find((x) => x.id === l.answer_id)?.label ?? 'answer') : ANY_ANSWER} of ${from.name}`;
				const toName = toBox ? toBox.label : to.name;
				const data: LinkEdgeData = { label: fromName, toName, obstacles, start: false, canManage, grouped: true };
				out.push({ ...base, id: `grouped:${l.id}`, source, sourceHandle, target, targetHandle: IN_HANDLE, data, ariaLabel: `Link from ${fromName} to ${toName}`, focusable: false, ariaRole: 'img' });
				continue;
			}
			const label = `${l.answer_id ? ((from.answers ?? []).find((x) => x.id === l.answer_id)?.label ?? 'answer') : ANY_ANSWER} of ${from.name}`;
			const data: LinkEdgeData = { label, toName: to.name, obstacles, start: false, canManage };
			out.push({ ...base, id: l.id, source: from.id, sourceHandle: l.answer_id ?? ANY_HANDLE, target: to.id, targetHandle: IN_HANDLE, data, ariaLabel: `Link from ${label} to ${to.name}` });
		}
		edges = out;
	});

	/**
	 * A gesture is starting on the canvas (IMM-3050): keep the page from starting a text selection for as long as it
	 * lasts, even when the pointer leaves the canvas. Svelte Flow stops the selection on the pane and the cards; the
	 * class covers the rest of the page.
	 */
	const SELECTING = 'drag-no-select';
	const selecting = (on: boolean) => document.documentElement.classList.toggle(SELECTING, on);

	/** The point a drag ended at, in flow coordinates, and what is under it. */
	const endPoint = (st: FinalConnectionState): Point => ({ x: st.to?.x ?? 0, y: st.to?.y ?? 0 });
	/**
	 * Is a drop point (flow coordinates) on a card or Start? Decided by the point, not by the event target: on touch the
	 * end event's target is the element the touch began on (a handle inside a card), whatever is under the finger.
	 */
	const overCard = (p: Point): boolean => obstacles.some((r) => p.x >= r.x && p.x <= r.x + r.w && p.y >= r.y && p.y <= r.y + r.h);
	/** A drag that started on an output handle ends in a click on it; that click is not a tap. */
	let linkDragged = false;
	let linkDragTimer: ReturnType<typeof setTimeout> | undefined;
	onDestroy(() => clearTimeout(linkDragTimer));

	/** A drag from an output ended: a drop on an input made a link already (onbeforeconnect); a drop on empty canvas creates a step there. */
	function onConnectEnd(event: MouseEvent | TouchEvent, st: FinalConnectionState) {
		selecting(false);
		clearTimeout(linkDragTimer);
		linkDragTimer = setTimeout(() => (linkDragged = false), 50);
		if (reconnecting || !canManage || busy || st.isValid || st.toHandle || st.toNode || overCard(endPoint(st))) return;
		const from = st.fromHandle;
		if (!from || from.type !== 'source') return;
		void createFrom(from.nodeId, from.id === ANY_HANDLE ? null : (from.id ?? null), endPoint(st));
	}
	/** Where a link dragged to empty canvas leads: a new step there, linked from that output (Start's makes it first). */
	async function createFrom(nodeID: string, answerID: string | null, p: Point, moving?: WorkflowStepLink) {
		if (nodeID === START_ID) return createFirstAt(p);
		const from = stepByID(nodeID);
		if (from) await createFromOutput(from, answerID, p, moving);
	}

	/** A drop on an input: the link is made here, and no edge is added behind the editor's back (returning nothing cancels Svelte Flow's own add). */
	function onBeforeConnect(c: Connection): null {
		if (!canManage || busy) return null;
		if (c.source === START_ID) void makeFirst(c.target);
		else {
			const from = stepByID(c.source);
			const answerID = c.sourceHandle === ANY_HANDLE ? null : (c.sourceHandle ?? null);
			// A second link from an output is another branch, not a replacement; an output already linked there stays as it is.
			if (from && !linksOf(from.id, answerID).some((l) => l.to_step_id === c.target)) void connect(from, answerID, c.target);
		}
		return null;
	}

	/** An end of a link was dragged (IMM-3045). `reconnecting` is set from the first move to the drop. */
	let reconnecting: { end: 'source' | 'target' } | null = null;
	let relinkingId: string | null = $state(null);
	function onBeforeReconnect(n: Edge, old: Edge): null {
		if (canManage && !busy) void reroute(n, old);
		return null;
	}
	/** An end of a link was dropped on a handle. Dropping back where it was changes nothing. */
	async function reroute(n: Edge, old: Edge) {
		hoverId = null;
		// A write was made: the link is drawn anew, so its handles go away until it is picked again.
		const drop = (f: () => Promise<void>) => {
			selectedLink = null;
			return f();
		};
		if (old.id === START_EDGE) {
			if (n.source !== START_ID || n.target === steps[0]?.id) return;
			return drop(() => makeFirst(n.target));
		}
		if (n.source === START_ID) return;
		const l = links.find((x) => x.id === old.id);
		if (!l) return;
		const answerID = n.sourceHandle === ANY_HANDLE ? null : (n.sourceHandle ?? null);
		if (n.source === l.from_step_id && answerID === (l.answer_id ?? null)) {
			const from = stepByID(l.from_step_id);
			if (!from || n.target === l.to_step_id) return;
			if (l.to_step_id && linksOf(from.id, answerID).length > 1) return drop(() => rerouteBranch(l, from, n.target));
			return drop(() => connect(from, answerID, n.target, false));
		}
		const have = linksOf(n.source, answerID);
		// Say so before replacing a link that goes somewhere else, or before moving Any's link (which changes what the answers follow).
		if (have.some((x) => (x.to_step_id ?? null) !== (l.to_step_id ?? null)) || l.answer_id == null) {
			confirmMove = { link: l, stepID: n.source, answerID };
			return;
		}
		await drop(() => moveSource(l, n.source, answerID));
	}
	/** A link end dropped on empty canvas: the target end creates a step there linked from that output; the source end does nothing. */
	function onReconnectEnd(event: MouseEvent | TouchEvent, edge: Edge, _type: unknown, st: FinalConnectionState) {
		const r = reconnecting;
		reconnecting = null;
		relinkingId = null;
		selecting(false);
		if (!r || r.end !== 'target' || !canManage || busy || st.isValid || st.toHandle || st.toNode || overCard(endPoint(st))) return;
		selectedLink = null;
		const p = endPoint(st);
		if (edge.id === START_EDGE) void createFirstAt(p);
		else {
			const l = links.find((x) => x.id === edge.id);
			if (l) void createFrom(l.from_step_id, l.answer_id ?? null, p, l);
		}
	}

	/** A card or Start was moved by its drag handle (a drag under the tap threshold does not start one). */
	function onNodeDragStop({ targetNode }: { targetNode: { id: string; position: Point } | null }) {
		selecting(false);
		if (!canManage || !targetNode) return;
		const { x, y } = targetNode.position;
		if (targetNode.id === START_ID) {
			if (startAt.x === x && startAt.y === y) return;
			startSaved = { x, y };
			saveStart();
			return;
		}
		const was = at(targetNode.id);
		if (was.x === x && was.y === y) return;
		moved = { ...moved, [targetNode.id]: { x, y } };
		scheduleSave();
		regroupStep(targetNode.id);
	}

	/**
	 * A card dropped inside a group's box joins that group, and one dropped outside the box of its own group leaves
	 * it (IMM-3170). The boxes tested are those of the other members, so the box the card is being dragged out of has
	 * already shrunk back around the rest.
	 */
	function regroupStep(stepID: string) {
		const st = stepByID(stepID);
		if (!st) return;
		const r = rectOf(st);
		const open = groups.filter((g) => !isCollapsed(g.id)).map((g) => ({ id: g.id, others: membersOf(g.id).filter((m) => m.id !== stepID).map(rectOf) }));
		const to = regroup({ x: r.x + r.w / 2, y: r.y + r.h / 2 }, st.group_id ?? null, open);
		if (!to.change) return;
		void run(async () => {
			await reg.patch(stepID, { group_id: to.group });
			await load(true);
		});
	}

	/** A double-click on empty canvas creates a step there. */
	function dblclick(e: MouseEvent) {
		if (!canManage || busy || !flow || !(e.target as Element).classList?.contains('svelte-flow__pane')) return;
		const p = flow.toFlow(e.clientX ?? 0, e.clientY ?? 0);
		void run(async () => {
			await createAt(p);
			partialCreate = false;
			await load(true);
		});
	}
	/** A click on empty canvas drops the selection, and a focused field loses focus (so its rename commits). */
	function paneClick() {
		selectedLink = null;
		const active = document.activeElement;
		if (active instanceof HTMLInputElement || active instanceof HTMLTextAreaElement) active.blur();
	}

	async function moveSource(l: WorkflowStepLink, stepID: string, answerID: string | null) {
		selectedLink = null;
		hoverId = null;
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
		const have = linksOf(m.stepID, m.answerID).filter((x) => x.id !== l.id && (x.to_step_id ?? null) !== (l.to_step_id ?? null));
		if (have.length > 0) notes.push(`${outputName(m.stepID, m.answerID)} already goes to ${have.map((x) => targetName(x.to_step_id)).join(' and ')}; ${have.length === 1 ? 'that link is' : 'those links are'} replaced.`);
		const from = stepByID(l.from_step_id);
		// One branch of a split moves and its siblings stay, so the old output goes on as before.
		if (linksOf(l.from_step_id, l.answer_id ?? null).length > 1) return notes;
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
	async function run(what: () => Promise<void>, kind: 'step' | 'link' | 'group' = 'step') {
		busy = true;
		actionError = null;
		partialCreate = false;
		partialMove = false;
		try {
			await what();
		} catch (e) {
			actionError = kind === 'link' ? workflowLinkErrorText(e, 'change') : kind === 'group' ? workflowGroupErrorText(e, 'change') : workflowStepErrorText(e, 'change');
			// A step that exists on the server but not on the canvas: say so, and read the workflow again so it shows.
			if (partialCreate) actionError = `A step was created, but the rest of the change failed. ${actionError}`;
			if (partialMove) actionError = `The new link was made, but the old output could not be cleared. ${actionError}`;
			if (partialCreate || partialMove || (e instanceof ApiError && (e.status === 404 || e.status === 422))) await load(true);
		} finally {
			busy = false;
		}
	}

	/** Does a new link from this output add a branch? Yes when the output already goes to steps; End and an empty output are replaced or set. */
	const addsBranch = (stepID: string, answerID: string | null) => linksOf(stepID, answerID).some((l) => l.to_step_id);

	/** Writes a link: `add` makes it another branch of the output, otherwise it replaces the output's links. */
	const setLink = (stepID: string, answerID: string | null, to: string | null, add: boolean) => (add ? linkReg.set(stepID, answerID, to, true) : linkReg.set(stepID, answerID, to));

	/** `add` defaults to a new branch when the output already goes to steps; a reroute of the output's only link passes false to replace it. */
	async function connect(from: WorkflowStep, answerID: string | null, target: string | null, add = target !== null && addsBranch(from.id, answerID)) {
		await run(async () => {
			await setLink(from.id, answerID, target, add);
			await loadLinks();
		}, 'link');
	}

	/** One link of a split is dragged to another step: that link alone moves (an add, then a remove), the other branches stay. */
	async function rerouteBranch(l: WorkflowStepLink, from: WorkflowStep, target: string) {
		await run(async () => {
			if (!linksOf(from.id, l.answer_id ?? null).some((x) => x.to_step_id === target)) await setLink(from.id, l.answer_id ?? null, target, true);
			partialMove = true;
			await linkReg.remove(l.id);
			partialMove = false;
			await loadLinks();
		}, 'link');
	}

	async function rename(s: WorkflowStep, input: HTMLInputElement) {
		const name = input.value.trim();
		if (name === s.name) return;
		if (name === '') {
			actionError = 'Give the step a name.';
			input.value = s.name;
			steps = [...steps];
			return;
		}
		await run(async () => {
			await reg.patch(s.id, { name });
			await load(true);
		});
		// A refused rename leaves the field showing what the server has.
		const cur = stepByID(s.id);
		if (cur) input.value = cur.name;
	}

	/** The kind the toolbar's Add creates (IMM-3169). A double-click on the canvas and a drag to empty canvas always make a prompt step. */
	let newKind: StepKind = $state('prompt');
	/** A name no step has: Step N (Join N, Sub-workflow N, For each N for the other kinds). */
	function nextName(kind: StepKind = 'prompt') {
		const word = kind === 'prompt' ? 'Step' : kindLabel(kind);
		let n = steps.length + 1;
		while (steps.some((s) => s.name.toLowerCase() === `${word} ${n}`.toLowerCase())) n++;
		return `${word} ${n}`;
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
			await reg.create({ name: nextName(newKind), ...(newKind !== 'prompt' ? { kind: newKind } : {}), ...(newKind === 'approval' ? { answers: DEFAULT_GATE_ANSWERS.map((label) => ({ label })) } : {}) });
			await load(true);
		});
	}

	/** An output dragged to empty canvas: a new step there, linked from that output (one create, one link, one layout write). */
	async function createFromOutput(from: WorkflowStep, answerID: string | null, p: Point, moving?: WorkflowStepLink) {
		await run(async () => {
			const made = await createAt(p);
			// A new gesture adds a branch; the end of an existing link dragged here moves that link: it replaces the output's only link, or (in a split) swaps just that one.
			const siblings = moving ? linksOf(from.id, answerID).length > 1 : false;
			await setLink(from.id, answerID, made.id, moving ? siblings : addsBranch(from.id, answerID));
			if (moving && siblings) {
				partialMove = true;
				await linkReg.remove(moving.id);
				partialMove = false;
			}
			partialCreate = false;
			await load(true);
		}, 'link');
	}

	/** Start's output dropped on a card: that card becomes first (nothing is sent if it already is). */
	async function makeFirst(stepID: string) {
		if (steps[0]?.id === stepID) return;
		await run(async () => {
			await reg.patch(stepID, { position: 0 });
			partialCreate = false;
			await load(true);
		});
	}

	/** Start's output dropped on empty canvas: a new first step there. */
	async function createFirstAt(p: Point) {
		await run(async () => {
			const made = await createAt(p);
			await reg.patch(made.id, { position: 0 });
			partialCreate = false;
			await load(true);
		});
	}

	let confirmDelete: WorkflowStep | null = $state(null);
	async function removeStep(s: WorkflowStep) {
		await run(async () => {
			await reg.remove(s.id);
			confirmDelete = null;
			// A place waiting to be saved for a step that is gone would be refused by the server.
			const { [s.id]: _gone, ...rest } = moved;
			moved = rest;
			await load(true);
		});
	}

	// ---- groups: collapse, create, rename, recolour, delete ---------------------------------------------------------

	function toggleGroup(id: string) {
		const next = new Set(collapsed);
		if (!next.delete(id)) next.add(id);
		collapsed = next;
		saveCollapsed(workflowID, next);
	}

	async function renameGroup(g: WorkflowGroup, input: HTMLInputElement) {
		const label = input.value.trim();
		if (label === g.label) return;
		if (label === '') {
			actionError = 'Give the group a name.';
			input.value = g.label;
			return;
		}
		await run(async () => {
			await groupReg.patch(g.id, { label });
			await load(true);
		}, 'group');
		// A refused rename leaves the field showing what the server has.
		const cur = groups.find((x) => x.id === g.id);
		if (cur) input.value = cur.label;
	}

	async function recolorGroup(g: WorkflowGroup, tint: GroupColor) {
		if (tint === g.color) return;
		await run(async () => {
			await groupReg.patch(g.id, { color: tint });
			await load(true);
		}, 'group');
	}

	let confirmDeleteGroup: WorkflowGroup | null = $state(null);
	async function removeGroup(g: WorkflowGroup) {
		await run(async () => {
			await groupReg.remove(g.id);
			confirmDeleteGroup = null;
			await load(true);
		}, 'group');
	}

	/** The form that groups steps: a label, a colour and the steps to put in it. */
	let newGroup: { label: string; tint: GroupColor; members: Record<string, boolean> } | null = $state(null);
	let newGroupError: string | null = $state(null);
	function openNewGroup() {
		actionError = null;
		newGroupError = null;
		let n = groups.length + 1;
		while (groups.some((g) => g.label === `Group ${n}`)) n++;
		newGroup = { label: `Group ${n}`, tint: DEFAULT_GROUP_COLOR, members: {} };
	}
	async function saveNewGroup() {
		const f = newGroup;
		if (!f) return;
		const label = f.label.trim();
		if (label === '') {
			newGroupError = 'Give the group a name.';
			return;
		}
		const ids = steps.filter((st) => f.members[st.id]).map((st) => st.id);
		await run(async () => {
			const made = await groupReg.create({ label, color: f.tint });
			for (const id of ids) await reg.patch(id, { group_id: made.id });
			newGroup = null;
			await load(true);
		}, 'group');
	}
	const groupName = (id: string | null | undefined) => groups.find((g) => g.id === id)?.label;

	// ---- dialogs -----------------------------------------------------------------------------------------------------

	let promptFor: WorkflowStep | null = $state(null);
	let promptText = $state('');
	let skillText = $state('');
	let profileText = $state('');
	/** The group the step is in, by id; empty for none (IMM-3170). */
	let groupText = $state('');
	let outputRows: FieldRow[] = $state([]);
	/** The outputs an approval gate shows, as bare paths (IMM-3179). */
	let showText: string[] = $state([]);
	let limitsText: ResourceLimits = $state({ memory_limit: '', memory_request: '', cpu_limit: '' });
	// The install's ceiling, read by the fields when this person may (IMM-3094).
	let limitsCeiling: ResourceLimits | null = $state(null);
	function openPrompt(s: WorkflowStep) {
		actionError = null;
		promptFor = s;
		promptText = s.prompt ?? '';
		skillText = s.skill ?? '';
		profileText = s.profile ?? '';
		groupText = s.group_id ?? '';
		outputRows = toRows(s.output_fields);
		showText = [...(s.show_outputs ?? [])];
		limitsText = { memory_limit: s.memory_limit ?? '', memory_request: s.memory_request ?? '', cpu_limit: s.cpu_limit ?? '' };
	}
	async function savePrompt() {
		const s = promptFor;
		if (!s) return;
		const gate = s.kind === 'approval';
		const problem = gate ? outputsProblem(outputRows) : (validateResourceLimits(limitsText, limitsCeiling) ?? ((s.kind ?? 'prompt') === 'prompt' ? outputsProblem(outputRows) : null));
		if (problem) {
			actionError = problem;
			return;
		}
		// A field emptied that had a value is cleared with null; one never set is left out.
		const lim = (k: keyof ResourceLimits) => (limitsText[k].trim() !== '' ? limitsText[k].trim() : s[k] ? null : undefined);
		if (gate) {
			await run(async () => {
				await reg.patch(s.id, { prompt: promptText, show_outputs: showText, ...(groupText !== (s.group_id ?? '') ? { group_id: groupText || null } : {}), ...(outputRows.length > 0 || s.output_fields?.length ? { output_fields: toFields(outputRows) } : {}) });
				promptFor = null;
				await load(true);
			});
			return;
		}
		await run(async () => {
			await reg.patch(s.id, { prompt: promptText, skill: skillText.trim(), profile: profileText.trim(), ...(groupText !== (s.group_id ?? '') ? { group_id: groupText || null } : {}), ...((s.kind ?? 'prompt') === 'prompt' && (outputRows.length > 0 || s.output_fields?.length) ? { output_fields: toFields(outputRows) } : {}), ...Object.fromEntries((['memory_limit', 'memory_request', 'cpu_limit'] as const).map((k) => [k, lim(k)]).filter(([, v]) => v !== undefined)) });
			promptFor = null;
			await load(true);
		});
	}

	/** The workflow, mapping, list and concurrency of a sub-workflow or for-each step being edited (IMM-3169). */
	let detailsFor: WorkflowStep | null = $state(null);
	let callID = $state('');
	let inputMap: Record<string, string> = $state({});
	let listPath = $state('');
	let concurrency = $state(1);
	function openDetails(s: WorkflowStep) {
		actionError = null;
		detailsFor = s;
		callID = s.call_workflow_id ?? '';
		inputMap = { ...(s.input_map ?? {}) };
		listPath = s.list_path ?? '';
		concurrency = s.concurrency ?? 1;
	}
	async function saveDetails() {
		const s = detailsFor;
		if (!s) return;
		// A mapping left blank is left out, so an optional input of the called workflow stays unset.
		const map = Object.fromEntries(Object.entries(inputMap).filter(([, v]) => v.trim() !== ''));
		await run(async () => {
			await reg.patch(s.id, { call_workflow_id: callID === '' ? null : callID, input_map: map, ...(kindOf(s) === 'for_each' ? { list_path: listPath.trim(), concurrency } : {}) });
			detailsFor = null;
			await load(true);
		});
	}

	/** The output being edited: a declared answer (answer set), the Any output (answer null) or a new answer (isNew). */
	let output: { step: WorkflowStep; answer: StepAnswer | null; isNew: boolean } | null = $state(null);
	let label = $state('');
	let condition = $state('');
	/** The picked next steps of the output being edited: step ids, or End alone. */
	let targets: string[] = $state([]);
	let outputError: string | null = $state(null);
	function openOutput(s: WorkflowStep, answerID: string | null) {
		const a = answerID === null ? null : ((s.answers ?? []).find((x) => x.id === answerID) ?? null);
		actionError = null;
		output = { step: s, answer: a, isNew: false };
		label = a?.label ?? ANY_ANSWER;
		condition = a?.condition ?? '';
		targets = targetValues(linksOf(s.id, answerID));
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
		targets = [];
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
				if (!(await saveTargets(s, a.id))) return;
			} else if (!(await saveTargets(s, null))) return;
			output = null;
			await load(true);
		});
	}
	/**
	 * Saves the picked targets. A refusal part-way through a multi-write save (409, 5xx) leaves some links changed, so
	 * on any failure the links and steps are read again, the picker is rebuilt from them, the server's words are shown
	 * and the dialog stays open. Returns whether it all went through.
	 */
	async function saveTargets(s: WorkflowStep, answerID: string | null): Promise<boolean> {
		try {
			await applyTargets(s, answerID, targets);
			return true;
		} catch (e) {
			const words = workflowLinkErrorText(e, 'change');
			await load(true);
			targets = targetValues(linksOf(s.id, answerID));
			actionError = words;
			return false;
		}
	}
	/** Takes the output from its links to the picked targets with the fewest writes (see `planTargets`): each dropped link is removed by its own id, so the others stay. */
	async function applyTargets(s: WorkflowStep, answerID: string | null, picked: string[]) {
		for (const op of planTargets(linksOf(s.id, answerID), picked)) {
			if (op.op === 'remove') await linkReg.remove(op.id);
			else await setLink(s.id, answerID, op.to, op.op === 'add');
		}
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


	// ---- links ---------------------------------------------------------------------------------------------------------

	let selectedLink: string | null = $state(null);
	/** The link whose pointer is over it (mouse): its end handles show on hover, on selection and while one is dragged. */
	let hoverId: string | null = $state(null);
	const handleLink = $derived(relinkingId ?? selectedLink ?? hoverId);
	const endsRun = (stepID: string, answerID: string | null) => links.some((l) => l.from_step_id === stepID && (l.answer_id ?? null) === answerID && !l.to_step_id);
	async function removeLink(id: string) {
		selectedLink = null;
		await run(async () => {
			await linkReg.remove(id);
			await loadLinks();
		}, 'link');
	}
	/** Enter or Space on a focused link selects it. It is handled here, not on the edge: an edge with a function in it would make Svelte Flow warn about deep reactivity. */
	function linkKey(e: KeyboardEvent) {
		const id = (e.target as Element | null)?.closest?.('.svelte-flow__edge[data-id]')?.getAttribute('data-id');
		if (id && canManage && (e.key === 'Enter' || e.key === ' ')) {
			e.preventDefault();
			selectedLink = id;
		}
	}

	const ctx: CanvasContext = {
		get canManage() {
			return canManage;
		},
		get busy() {
			return busy;
		},
		get revealed() {
			return revealed;
		},
		get freshAnswer() {
			return freshAnswer;
		},
		get handleLink() {
			return handleLink;
		},
		get selectedLink() {
			return selectedLink;
		},
		get zoom() {
			return viewport.zoom;
		},
		endsRun,
		anyLinked: (stepID) => !!linkOf(stepID, null),
		reveal: (key) => (revealed = key),
		tapRemove,
		rename: (s, input) => void rename(s, input),
		openPrompt,
		openDetails,
		openOutput,
		tapOutput: (s, answerID) => {
			if (linkDragged) linkDragged = false;
			else openOutput(s, answerID);
		},
		openNewAnswer,
		askDelete: (s) => (confirmDelete = s),
		selectLink: (id) => (selectedLink = id),
		hoverLink: (id) => (hoverId = id),
		removeLink: (id) => void removeLink(id),
		toggleGroup,
		renameGroup: (g, input) => void renameGroup(g, input),
		recolorGroup: (g, color) => void recolorGroup(g, color),
		askDeleteGroup: (g) => (confirmDeleteGroup = g)
	};
	setCanvasContext(ctx);

	/** A dialog hides the page behind it, so a refused write is shown inside it. */
	const dialogOpen = $derived(promptFor !== null || detailsFor !== null || output !== null || confirmDelete !== null || confirmMove !== null || newGroup !== null || confirmDeleteGroup !== null);
</script>
<svelte:window onblur={() => selecting(false)} onpointerup={() => !relinkingId && !reconnecting && selecting(false)} />

<div class="graph-editor">
	{#if actionError && !dialogOpen}<p class="error" role="alert">{actionError}</p>{/if}
	{#if loading}
		<p role="status">Loading steps…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else}
		<!-- svelte-ignore a11y_no_static_element_interactions -->
		<div class="viewport" data-testid="graph" ondblclick={dblclick} onkeydown={linkKey}>
			<SvelteFlow
				bind:nodes
				bind:edges
				bind:viewport
				{nodeTypes}
				{edgeTypes}
				fitView
				fitViewOptions={{ padding: '24px', maxZoom: 1 }}
				minZoom={MIN_ZOOM}
				maxZoom={MAX_ZOOM}
				nodesDraggable={canManage}
				nodesConnectable={canManage}
				nodesFocusable={false}
				edgesFocusable={canManage}
				elementsSelectable={false}
				deleteKey={null}
				selectionKey={null}
				multiSelectionKey={null}
				zoomOnDoubleClick={false}
				clickConnect={false}
				nodeDragThreshold={TAP}
				connectionDragThreshold={TAP}
				connectionRadius={dropRadius(viewport.zoom)}
				connectionLineType={ConnectionLineType.SmoothStep}
				connectionLineStyle="stroke-dasharray: 6 4"
				onbeforeconnect={onBeforeConnect}
				onbeforereconnect={onBeforeReconnect}
				onconnectstart={() => {
					linkDragged = true;
					selecting(true);
				}}
				onconnectend={onConnectEnd}
				onreconnectstart={(_e, edge, type) => {
					reconnecting = { end: type };
					relinkingId = edge.id;
				}}
				onreconnectend={onReconnectEnd}
				onnodedragstart={() => selecting(true)}
				onnodedragstop={onNodeDragStop}
				onmovestart={() => selecting(true)}
				onmoveend={() => selecting(false)}
				onedgeclick={({ edge }) => canManage && !edge.data?.grouped && (selectedLink = edge.id)}
				onedgepointerenter={({ edge, event }) => canManage && !edge.data?.grouped && event.pointerType === 'mouse' && (hoverId = edge.id)}
				onedgepointerleave={() => (hoverId = null)}
				onpaneclick={paneClick}
			>
				<WorkflowFlowBridge bind:api={flow} />
				<Panel position="top-left">
					<div class="status">
						{#if validation}
							{#if validation.ok}<span class="ok">No warnings.</span>{:else}<span class="warning">{validation.warnings?.length ?? 0} {(validation.warnings?.length ?? 0) === 1 ? 'warning' : 'warnings'}</span>{/if}
						{/if}
						{#if steps.length === 0}<span class="empty">{canManage ? 'No steps yet. Double-click to add one.' : 'This workflow has no steps yet.'}</span>{/if}
					</div>
				</Panel>
				<Panel position="top-right">
					<div class="toolbar" role="toolbar" aria-label="Editor tools">
						{#if canManage}
							<select class="kind-select" aria-label="Kind of step to add" value={newKind} onchange={(e) => (newKind = e.currentTarget.value as StepKind)} disabled={busy}>
								{#each ADDABLE_KINDS as k (k.kind)}<option value={k.kind}>{k.label}</option>{/each}
							</select>
							<button type="button" class="glyph" aria-label="Add a step" title="Add a step" disabled={busy} onclick={addStep}>
								<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><rect x="1.5" y="3.5" width="9" height="9" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.4" /><path d="M13 1.5v5M10.5 4h5" stroke="currentColor" stroke-width="1.4" /></svg>
							</button>
						{/if}
						{#if canManage}
							<button type="button" class="glyph" aria-label="Group steps" title="Group steps" disabled={busy || steps.length === 0} onclick={openNewGroup}>
								<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><rect x="1.5" y="1.5" width="13" height="13" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.4" stroke-dasharray="3 2" /><rect x="4.5" y="5" width="7" height="6" rx="1" fill="none" stroke="currentColor" stroke-width="1.4" /></svg>
							</button>
						{/if}
						<button type="button" class="glyph" aria-label="Zoom out" title="Zoom out" onclick={() => flow?.zoomOut()}>−</button>
						<button type="button" class="glyph" aria-label="Zoom in" title="Zoom in" onclick={() => flow?.zoomIn()}>+</button>
						<button type="button" class="glyph" aria-label="Fit" title="Fit" onclick={() => flow?.fit()}>
							<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M1.5 5.5v-4h4M10.5 1.5h4v4M14.5 10.5v4h-4M5.5 14.5h-4v-4" fill="none" stroke="currentColor" stroke-width="1.4" /></svg>
						</button>
					</div>
				</Panel>
			</SvelteFlow>
		</div>
	{/if}

	{#if promptFor}
		{@const gate = promptFor.kind === 'approval'}
		<ConfirmDialog title="{gate ? 'Gate' : 'Prompt'} of {promptFor.name}" confirmLabel={gate ? 'Save gate' : 'Save prompt'} busyLabel="Saving…" danger={false} {busy} oncancel={() => (promptFor = null)} onconfirm={savePrompt}>
			<div class="field"><label for="graph-prompt">{gate ? 'Message' : 'Prompt'}</label><PromptField id="graph-prompt" rows={12} maxlength={20000} bind:value={promptText} values={valuesAt(promptFor.id)} /></div>
			{#if gate}
				<p class="field-note">What the person reads when the run waits here. Type {'{{'} to put in an input or an earlier step’s result. Its answers are the outputs on the card.</p>
				<StepShowOutputs idPrefix="graph" bind:value={showText} options={showOutputOptions(steps, promptFor.id)} disabled={busy} />
			{:else}
			<div class="field"><label for="graph-skill">Skill (optional)</label><NamePicker id="graph-skill" label="Skill (optional)" bind:value={skillText} names={skillNames} status={skillStatus} complete={skillComplete} disabled={busy} resetKey={promptFor.id} /></div>
			<div class="field"><label for="graph-profile">Profile (optional)</label><NamePicker id="graph-profile" label="Profile (optional)" bind:value={profileText} names={profileNames} status={profileStatus} complete={profileComplete} disabled={busy} describedby="graph-profile-note" resetKey={promptFor.id} /></div>
			<p class="field-note" id="graph-profile-note">The profile the step runs on, None is the project’s default. Choose Other for a name that is not listed.</p>
			{#if groups.length > 0}
				<label class="field">Group (optional)
					<select value={groupText} onchange={(e) => (groupText = e.currentTarget.value)} disabled={busy}>
						<option value="">No group</option>
						{#each groups as g (g.id)}<option value={g.id}>{g.label}</option>{/each}
					</select>
				</label>
			{/if}
			<ResourceLimitsFields idPrefix="graph" bind:value={limitsText} disabled={busy} bind:ceiling={limitsCeiling} />
			{/if}
			{#if (promptFor.kind ?? 'prompt') === 'prompt' || gate}<StepOutputs idPrefix="graph" bind:rows={outputRows} disabled={busy} {gate} />{/if}
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
		</ConfirmDialog>
	{/if}

	{#if detailsFor}
		{@const d = detailsFor}
		<ConfirmDialog title="{kindLabel(kindOf(d))} {d.name}" confirmLabel="Save" busyLabel="Saving…" danger={false} {busy} oncancel={() => (detailsFor = null)} onconfirm={saveDetails}>
			<WorkflowKindFields idPrefix="graph-call" kind={kindOf(d)} {workflows} bind:callID bind:inputMap bind:listPath bind:concurrency values={valuesAt(d.id)} disabled={busy} />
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
				<LinkTargetsPicker {steps} bind:value={targets} disabled={busy} noLink={o.answer ? 'No link: this answer follows Any.' : 'No link: the run ends.'} />
			{:else}
				{@const any = linkOf(o.step.id, null)}
				<p class="field-note">Drag from the new output to a step to link it. Until then {any ? `it follows Any (${targetName(any.to_step_id)}).` : 'the run ends here.'}</p>
			{/if}
			{#if outputError}<p class="error" role="alert">{outputError}</p>{/if}
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
			{#if o.answer}<button type="button" class="button danger" disabled={busy} onclick={removeAnswer}>Remove answer</button>{/if}
		</ConfirmDialog>
	{/if}

	{#if newGroup}
		{@const f = newGroup}
		<ConfirmDialog title="Group steps" confirmLabel="Create group" busyLabel="Creating…" danger={false} {busy} oncancel={() => (newGroup = null)} onconfirm={saveNewGroup}>
			<label class="field">Name<input type="text" maxlength="100" bind:value={f.label} /></label>
			<label class="field">Colour
				<select value={f.tint} onchange={(e) => (f.tint = e.currentTarget.value as GroupColor)}>{#each GROUP_COLORS as c (c)}<option value={c}>{c}</option>{/each}</select>
			</label>
			<fieldset class="field">
				<legend>Steps in the group</legend>
				{#each steps as st (st.id)}
					<label class="check"><input type="checkbox" bind:checked={f.members[st.id]} />{st.name}{#if st.group_id && groupName(st.group_id)} <span class="field-note">(now in {groupName(st.group_id)})</span>{/if}</label>
				{/each}
			</fieldset>
			<p class="field-note">A group is only a box on the graph: it does not change how the workflow runs. Drag a card into or out of the box to change who is in it.</p>
			{#if newGroupError}<p class="error" role="alert">{newGroupError}</p>{/if}
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
		</ConfirmDialog>
	{/if}

	{#if confirmDeleteGroup}
		{@const d = confirmDeleteGroup}
		<ConfirmDialog title="Delete group {d.label}?" confirmLabel="Delete group" busyLabel="Deleting…" {busy} oncancel={() => (confirmDeleteGroup = null)} onconfirm={() => removeGroup(d)}>
			<p>This removes the box only. Its steps and their links stay.</p>
			{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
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
	.graph-editor :global(.button) {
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
		user-select: none;
		-webkit-user-select: none;
		-webkit-touch-callout: none;
		border: var(--edge-width) solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
	}
	/* The theme: no dot grid, the surface token as the background, the app's ink for lines and dots. */
	.viewport :global(.svelte-flow) {
		color-scheme: inherit;
		color: var(--ink);
		--xy-background-color: var(--surface);
		--xy-edge-stroke: var(--ink-dim);
		--xy-edge-stroke-width: 2;
		--xy-edge-stroke-selected: var(--tone-red);
		--xy-connectionline-stroke: var(--ink-dim);
		--xy-connectionline-stroke-width: 2;
		--xy-attribution-background-color: transparent;
	}
	.viewport :global(.svelte-flow__attribution a) {
		color: var(--ink-dim);
	}
	.viewport :global(.svelte-flow__node) {
		cursor: default;
	}
	.viewport :global(.svelte-flow__edge-path) {
		stroke-linejoin: round;
	}
	.viewport :global(.wf-line.on) {
		stroke: var(--tone-red);
	}
	/* The wide invisible path a mouse or finger can hit. */
	.viewport :global(.svelte-flow__edge-interaction) {
		stroke: transparent;
		cursor: pointer;
	}
	/* user-select: none above would stop iOS focusing a field, so the fields opt back in. */
	.viewport :global(input),
	.viewport :global(textarea),
	.viewport :global([contenteditable]) {
		user-select: text;
		-webkit-user-select: text;
	}
	/* Handles: the same small dot on every output and input, with the 44px touch target as an invisible hit area. */
	.viewport :global(.svelte-flow__handle.wf-handle) {
		width: 18px;
		height: 18px;
		min-width: 0;
		min-height: 0;
		box-sizing: border-box;
		border: 2px solid var(--ink-dim);
		border-radius: 50%;
		background: var(--surface);
		touch-action: none;
	}
	.viewport :global(.svelte-flow__handle.wf-handle.connectable) {
		pointer-events: all;
		cursor: crosshair;
	}
	.viewport :global(.svelte-flow__handle.wf-handle.connectable::after) {
		content: '';
		position: absolute;
		inset: -13px;
	}
	.viewport :global(.svelte-flow__handle.wf-handle.fresh) {
		border-color: var(--accent);
		box-shadow: 0 0 0 4px color-mix(in srgb, var(--accent) 35%, transparent);
	}
	/* The end handles of a link (IMM-3045): a small dot in an invisible 44px box. */
	.viewport :global(.wf-anchor) {
		display: grid;
		place-items: center;
		touch-action: none;
		cursor: grab;
	}
	.viewport :global(.wf-anchor-dot) {
		width: 12px;
		height: 12px;
		box-sizing: border-box;
		border: 2px solid var(--ink);
		border-radius: 50%;
		background: var(--surface);
	}
	.viewport :global(.link-remove) {
		min-height: 44px;
		min-width: 44px;
		font: inherit;
		color: var(--ink);
		background: var(--surface);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		cursor: pointer;
	}
	/* The tools: small glyphs in the top-right corner, with the 44px touch target as an invisible hit area. */
	.toolbar {
		display: flex;
		gap: var(--space-xs, 0.25rem);
		cursor: default;
	}
	.kind-select {
		font: inherit;
		min-height: 28px;
		max-width: 9rem;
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
		display: flex;
		gap: var(--space-s, 0.5rem);
		font-size: 0.85rem;
		cursor: default;
	}
	.viewport :global(.svelte-flow__panel) {
		margin: var(--space-xs, 0.25rem);
	}
	@media (pointer: coarse) {
		.glyph::after {
			content: '';
			position: absolute;
			inset: -8px;
		}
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
	.field textarea {
		font: inherit;
		min-height: 44px;
		width: 100%;
		box-sizing: border-box;
	}
	.error {
		margin: 0;
		color: var(--tone-red);
	}
	.check {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
		font-weight: normal;
	}
	.check input {
		width: auto;
		min-height: 0;
	}
	.warning {
		color: var(--tone-amber);
	}
	.ok,
	.empty {
		color: var(--ink-dim);
		margin: 0;
	}
</style>
