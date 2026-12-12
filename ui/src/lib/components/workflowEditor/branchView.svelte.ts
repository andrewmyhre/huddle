import type { Then } from './flow';

/**
 * IMM-3238: what FlowGraph shares with each output node below it (IMM-3250), as context: the target being hovered (a
 * node or a connector sets it; its card is highlighted) and, in run mode, the route keys the latest executions took.
 */
export const BRANCHES = Symbol('branches');

/** IMM-3251: an output node a connection starts from: its route key, its name, its target now, and how to set one. */
export interface ConnectSource {
	route: string;
	name: string;
	value?: Then;
	onthen: (then: Then) => void;
	el: HTMLElement;
}

/**
 * IMM-3251: FlowGraph's side of connecting an output by pointing: `press` on a node's pointer-down (a drag once it moves
 * past a few pixels, else the click opens the node's menu), `pick` to choose by tapping a target (touch).
 */
export interface ConnectHost {
	press: (e: PointerEvent, src: ConnectSource) => void;
	pick: (src: ConnectSource) => void;
}

export class BranchView {
	/** The target entry (a step id, or a for-each's row id) under the pointer or focus, highlighted on the graph. */
	hover: string | null = $state(null);
	/** IMM-3238 (run mode): route keys taken (branches.ts routeKey). */
	taken: Set<string> = $state(new Set());
	/** IMM-3250: no lanes are drawn (a phone, or lanes that do not fit), so each output node says its target as text. */
	textTargets = $state(false);
	/** IMM-3251: set by a graph that lets outputs be connected by dragging or tapping. */
	connect: ConnectHost | undefined = undefined;
	/** IMM-3251: the route key of the output being connected, drawn as pressed. */
	connecting: string | null = $state(null);
}
