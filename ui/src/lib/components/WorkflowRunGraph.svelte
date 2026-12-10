<script lang="ts">
	import { Panel, SvelteFlow, type Edge, type Node } from '@xyflow/svelte';
	import '@xyflow/svelte/dist/base.css';
	import type { WorkflowRunDetail } from '$lib/api/workflowRuns';
	import type { WorkflowStep } from '$lib/api/workflowSteps';
	import type { WorkflowStepLink } from '$lib/api/workflowLinks';
	import { ANY_HANDLE, CARD_W, IN_HANDLE, MAX_ZOOM, MIN_ZOOM, START_H, START_HANDLE, START_ID, START_W, autoLayout, cardHeight, cardRect, defaultStartAt, type Rect } from '$lib/workflowCanvas';
	import { deriveRunGraph } from '$lib/workflowRunState';
	import WorkflowFlowBridge, { type FlowApi } from './WorkflowFlowBridge.svelte';
	import WorkflowLinkEdge from './WorkflowLinkEdge.svelte';
	import WorkflowStartNode from './WorkflowStartNode.svelte';
	import WorkflowStepNode from './WorkflowStepNode.svelte';
	import WorkflowJoinNode from './WorkflowJoinNode.svelte';
	import WorkflowSubWorkflowNode from './WorkflowSubWorkflowNode.svelte';
	import WorkflowForEachNode from './WorkflowForEachNode.svelte';
	import WorkflowApprovalNode from './WorkflowApprovalNode.svelte';
	import { kindOf } from '$lib/workflowKinds';
	import { setCanvasContext, type CanvasContext, type LinkEdgeData, type StartFlowNode, type StepFlowNode } from './workflowCanvasContext';

	/**
	 * A run's picture (IMM-3174): the run's own snapshot drawn read-only on the same Svelte Flow cards, links and Start
	 * node the editor uses (IMM-3168), each step marked with its state in the run (see `workflowRunState.ts`). The
	 * snapshot carries no card positions, so the steps are laid out with `autoLayout`, the editor's own layout of unplaced
	 * steps. Editing the workflow never changes it: nothing here reads the live workflow. The pointer pans and zooms
	 * it; the executions list under it is the keyboard and screen-reader path.
	 */
	let { run, runHref }: { run: Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps'> & { children?: WorkflowRunDetail['children'] }; runHref?: (runID: string) => string } = $props();

	let flow: FlowApi | undefined = $state();
	let nodes: Node[] = $state.raw([]);
	let edges: Edge[] = $state.raw([]);
	const nodeTypes = { prompt: WorkflowStepNode, join: WorkflowJoinNode, sub_workflow: WorkflowSubWorkflowNode, for_each: WorkflowForEachNode, approval: WorkflowApprovalNode, start: WorkflowStartNode };
	const edgeTypes = { link: WorkflowLinkEdge };

	const graph = $derived(deriveRunGraph(run));
	const snapSteps = $derived((run.snapshot?.steps ?? []) as unknown as WorkflowStep[]);
	const snapLinks = $derived((run.snapshot?.links ?? []) as unknown as WorkflowStepLink[]);

	// A reader: every write is inert, and nothing is revealed or selected.
	setCanvasContext({
		canManage: false,
		busy: false,
		revealed: null,
		freshAnswer: null,
		handleLink: null,
		selectedLink: null,
		zoom: 1,
		endsRun: (stepID, answerID) => snapLinks.some((l) => l.from_step_id === stepID && (l.answer_id ?? null) === answerID && !l.to_step_id),
		anyLinked: (stepID) => snapLinks.some((l) => l.from_step_id === stepID && !l.answer_id),
		endedThrough: (stepID, answerID) => graph.endedThrough.includes(`${stepID}:${answerID ?? ANY_HANDLE}`),
		reveal: () => {},
		tapRemove: () => {},
		rename: () => {},
		openPrompt: () => {},
		openDetails: () => {},
		openOutput: () => {},
		tapOutput: () => {},
		openNewAnswer: () => {},
		askDelete: () => {},
		selectLink: () => {},
		hoverLink: () => {},
		removeLink: () => {},
		// A run's graph is the snapshot's, which has no groups (IMM-3170).
		toggleGroup: () => {},
		renameGroup: () => {},
		recolorGroup: () => {},
		askDeleteGroup: () => {}
	} satisfies CanvasContext);

	const places = $derived(autoLayout(snapSteps, snapLinks));

	$effect.pre(() => {
		const startAt = defaultStartAt(snapSteps[0] ? places[snapSteps[0].id] : undefined);
		const obstacles: Rect[] = [{ x: startAt.x, y: startAt.y, w: START_W, h: START_H }, ...snapSteps.map((s) => cardRect(s, places[s.id], 0))];
		const n: Node[] = [{ id: START_ID, type: 'start', position: startAt, data: {}, width: START_W, height: START_H, draggable: false, connectable: false, selectable: false, deletable: false, focusable: false } satisfies StartFlowNode];
		snapSteps.forEach((s, index) => n.push({ id: s.id, type: kindOf(s), position: places[s.id], data: { step: s, index, warnings: [], callee: (s as { call_workflow_name?: string }).call_workflow_name, run: graph.steps[s.id], runHref }, width: CARD_W, height: cardHeight(s, 0), draggable: false, connectable: false, selectable: false, deletable: false, focusable: false } satisfies StepFlowNode));
		nodes = n;

		const base = { type: 'link', interactionWidth: 0, selectable: false, deletable: false, focusable: false, ariaRole: 'img' } as const;
		const e: Edge[] = [];
		const first = snapSteps[0];
		if (first) {
			const data: LinkEdgeData = { label: 'Start', toName: first.name, obstacles, start: true, canManage: false, run: graph.start };
			e.push({ ...base, id: 'edge-start', source: START_ID, sourceHandle: START_HANDLE, target: first.id, targetHandle: IN_HANDLE, data, ariaLabel: `Link from Start to ${first.name}` });
		}
		snapLinks.forEach((l, i) => {
			const from = snapSteps.find((s) => s.id === l.from_step_id);
			const to = snapSteps.find((s) => s.id === l.to_step_id);
			if (!from || !to) return;
			const label = `${l.answer_id ? ((from.answers ?? []).find((x) => x.id === l.answer_id)?.label ?? 'answer') : 'Any'} of ${from.name}`;
			const data: LinkEdgeData = { label, toName: to.name, obstacles, start: false, canManage: false, run: graph.links[i] };
			e.push({ ...base, id: `edge-${i}`, source: from.id, sourceHandle: l.answer_id ?? ANY_HANDLE, target: to.id, targetHandle: IN_HANDLE, data, ariaLabel: `Link from ${label} to ${to.name}${graph.links[i] === 'taken' ? ', followed' : ''}` });
		});
		edges = e;
	});
</script>

{#if graph.running.length > 1}
	<p class="parallel" role="status" data-testid="run-parallel">{graph.running.length} steps running in parallel: {graph.running.map((id) => snapSteps.find((x) => x.id === id)?.name ?? 'a step').join(', ')}.</p>
{/if}
<div class="viewport" data-testid="run-graph" role="group" aria-label="Graph of the run. The list of step executions below has the same information.">
	<SvelteFlow
		bind:nodes
		bind:edges
		{nodeTypes}
		{edgeTypes}
		fitView
		fitViewOptions={{ padding: '24px', maxZoom: 1 }}
		minZoom={MIN_ZOOM}
		maxZoom={MAX_ZOOM}
		nodesDraggable={false}
		nodesConnectable={false}
		nodesFocusable={false}
		edgesFocusable={false}
		elementsSelectable={false}
		deleteKey={null}
		selectionKey={null}
		multiSelectionKey={null}
		zoomOnDoubleClick={false}
	>
		<WorkflowFlowBridge bind:api={flow} />
		<Panel position="top-right">
			<div class="toolbar" role="toolbar" aria-label="Graph tools">
				<button type="button" class="glyph" aria-label="Zoom out" title="Zoom out" onclick={() => flow?.zoomOut()}>−</button>
				<button type="button" class="glyph" aria-label="Zoom in" title="Zoom in" onclick={() => flow?.zoomIn()}>+</button>
				<button type="button" class="glyph" aria-label="Fit" title="Fit" onclick={() => flow?.fit()}>
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M1.5 5.5v-4h4M10.5 1.5h4v4M14.5 10.5v4h-4M5.5 14.5h-4v-4" fill="none" stroke="currentColor" stroke-width="1.4" /></svg>
				</button>
			</div>
		</Panel>
	</SvelteFlow>
</div>

<style>
	.parallel {
		margin: 0 0 var(--space-xs, 0.25rem);
		color: var(--ink-dim);
	}
	.viewport {
		position: relative;
		overflow: hidden;
		height: 420px;
		min-height: 360px;
		border: var(--edge-width) solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface);
	}
	.viewport :global(.svelte-flow) {
		color-scheme: inherit;
		color: var(--ink);
		--xy-background-color: var(--surface);
		--xy-edge-stroke: var(--ink-dim);
		--xy-edge-stroke-width: 2;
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
	/* The path taken is drawn in the accent and thicker; links the run decided against fade. */
	.viewport :global(.wf-line.run-taken) {
		stroke: var(--accent);
		stroke-width: 3.5;
	}
	.viewport :global(.wf-line.run-dim) {
		opacity: 0.3;
		stroke-dasharray: 6 4;
	}
	.viewport :global(.svelte-flow__handle.wf-handle) {
		width: 18px;
		height: 18px;
		min-width: 0;
		min-height: 0;
		box-sizing: border-box;
		border: 2px solid var(--ink-dim);
		border-radius: 50%;
		background: var(--surface);
		pointer-events: none;
	}
	.viewport :global(.svelte-flow__panel) {
		margin: var(--space-xs, 0.25rem);
	}
	.toolbar {
		display: flex;
		gap: var(--space-xs, 0.25rem);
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
	.glyph::after {
		content: '';
		position: absolute;
		inset: -8px;
	}
</style>
