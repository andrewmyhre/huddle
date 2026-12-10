import { getContext, setContext } from 'svelte';
import type { Node } from '@xyflow/svelte';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { Rect } from '$lib/workflowCanvas';
import type { GroupColor, WorkflowGroup } from '$lib/api/workflowGroups';
import type { LinkRunState, StepRunView } from '$lib/workflowRunState';

/**
 * What the canvas hands to its Svelte Flow node and edge components (IMM-3168). The writes, the dialogs and the
 * state behind them stay in `WorkflowCanvas.svelte`; a node or an edge reads them from this context, so Svelte Flow's
 * node `data` carries only what is drawn.
 */
export interface CanvasContext {
	readonly canManage: boolean;
	readonly busy: boolean;
	/** The output whose remove control is shown (`stepID:answerID`). */
	readonly revealed: string | null;
	/** The answer just added, whose output handle is highlighted for a few seconds. */
	readonly freshAnswer: string | null;
	/** The link whose end handles are shown: the one dragged, then the selected one, then the one under the mouse. */
	readonly handleLink: string | null;
	readonly selectedLink: string | null;
	readonly zoom: number;
	endsRun(stepID: string, answerID: string | null): boolean;
	anyLinked(stepID: string): boolean;
	/** On a run's graph: did the run end through this output's "ends the run" link? */
	endedThrough?(stepID: string, answerID: string | null): boolean;
	reveal(key: string | null): void;
	tapRemove(e: MouseEvent, step: WorkflowStep, answerID: string): void;
	rename(step: WorkflowStep, input: HTMLInputElement): void;
	openPrompt(step: WorkflowStep): void;
	openOutput(step: WorkflowStep, answerID: string | null): void;
	/** A click on an output handle: a tap opens its dialog, but the click that ends a link drag does not. */
	tapOutput(step: WorkflowStep, answerID: string | null): void;
	/** The details of a sub-workflow or for-each step: its workflow, mapping, list and concurrency. */
	openDetails(step: WorkflowStep): void;
	openNewAnswer(step: WorkflowStep): void;
	askDelete(step: WorkflowStep): void;
	selectLink(id: string): void;
	hoverLink(id: string | null): void;
	removeLink(id: string): void;
	/** The visual groups (IMM-3170): collapse and expand are the browser's, the rest are writes. */
	toggleGroup(id: string): void;
	renameGroup(group: WorkflowGroup, input: HTMLInputElement): void;
	recolorGroup(group: WorkflowGroup, color: GroupColor): void;
	askDeleteGroup(group: WorkflowGroup): void;
}

const KEY = Symbol('workflow-graph');
export const setCanvasContext = (c: CanvasContext) => setContext(KEY, c);
export const getCanvasContext = () => getContext<CanvasContext>(KEY);

export interface StepNodeData extends Record<string, unknown> {
	step: WorkflowStep;
	/** The step's place in the order, for the name field's label. */
	index: number;
	warnings: string[];
	/** The called workflow's name, for a sub-workflow or for-each card. */
	callee?: string;
	/** Set on a run's graph (IMM-3174): the step's state in the run. The card then shows it in place of the prompt. */
	run?: StepRunView;
	/** On a run's graph: the page of another run in the same project, for the child run links (IMM-3181). */
	runHref?: (runID: string) => string;
}
/** The node type of a step is its kind, so each kind has its own card component. */
export type StepFlowNode = Node<StepNodeData, 'prompt' | 'join' | 'sub_workflow' | 'for_each' | 'approval'>;
export interface GroupNodeData extends Record<string, unknown> {
	group: WorkflowGroup;
	collapsed: boolean;
	/** How many steps are in the group. */
	count: number;
}
export type GroupFlowNode = Node<GroupNodeData, 'group'>;
export type StartFlowNode = Node<Record<string, unknown>, 'start'>;

export interface LinkEdgeData extends Record<string, unknown> {
	/** The output's name and the step's, for the accessible name of the link and of its handles. */
	label: string;
	toName: string;
	/** Every card's rectangle and Start's: what the route keeps clear of. */
	obstacles: Rect[];
	/** The link from Start has no source handle to move. */
	start: boolean;
	/** An end of the link is a collapsed group (IMM-3170): the line stands for the links of its steps and cannot be edited. */
	grouped?: boolean;
	/** The link's mid point is drawn by the edge from its own route. */
	canManage: boolean;
	/** Set on a run's graph (IMM-3174): taken is highlighted, dim is faded. */
	run?: LinkRunState;
}
