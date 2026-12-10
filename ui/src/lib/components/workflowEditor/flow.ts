/**
 * The new workflow editor's graph model (IMM-3184). A node has no position:
 * its place in the list decides where it is drawn, so the graph lays itself out.
 */
export interface StartNode {
	id: 'start';
	kind: 'start';
}

export interface StepNode {
	id: string;
	kind: 'step';
	title: string;
	prompt: string;
}

export type FlowNode = StartNode | StepNode;

export const START_NODE: StartNode = { id: 'start', kind: 'start' };

/** A step's title when it has none. */
export const UNTITLED = 'Untitled step';

/** The flow for a workflow with no steps yet: Start, then a placeholder first step. */
export function emptyFlow(): FlowNode[] {
	return [START_NODE, { id: 'step-1', kind: 'step', title: 'First step', prompt: '' }];
}

/** The flow with one step's fields changed. */
export function updateStep(nodes: FlowNode[], id: string, change: Partial<Pick<StepNode, 'title' | 'prompt'>>): FlowNode[] {
	return nodes.map((n) => (n.kind === 'step' && n.id === id ? { ...n, ...change } : n));
}

/** The flow without one step. Start stays. */
export function deleteStep(nodes: FlowNode[], id: string): FlowNode[] {
	return nodes.filter((n) => n.kind === 'start' || n.id !== id);
}
