/**
 * The new workflow editor's graph model (IMM-3184). A node has no position:
 * its place in the list decides where it is drawn, so the graph lays itself out.
 */
export type FlowNodeKind = 'start' | 'placeholder';

export interface FlowNode {
	id: string;
	kind: FlowNodeKind;
	label: string;
	hint?: string;
}

export const START_NODE: FlowNode = { id: 'start', kind: 'start', label: 'Start' };

/** The flow for a workflow with no steps yet: Start, then a placeholder for the first step. */
export function emptyFlow(): FlowNode[] {
	return [START_NODE, { id: 'placeholder-1', kind: 'placeholder', label: 'First step', hint: 'Not set up yet' }];
}
