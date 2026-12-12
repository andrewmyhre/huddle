/**
 * IMM-3238: what FlowGraph shares with each "then" control below it, as context: the target being hovered (a control
 * or a connector sets it; its card is highlighted) and, in run mode, the route keys the latest executions took.
 */
export const BRANCHES = Symbol('branches');

export class BranchView {
	/** The target entry (a step id, or a for-each's row id) under the pointer or focus, highlighted on the graph. */
	hover: string | null = $state(null);
	/** IMM-3238 (run mode): route keys taken (branches.ts routeKey). */
	taken: Set<string> = $state(new Set());
}
