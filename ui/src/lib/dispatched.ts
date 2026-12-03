import type { ActivitySession, ActivitySubAgent, DispatchedChild, LabAgent, LabView } from '$lib/api';

function find(agents: readonly LabAgent[], pick: (a: LabAgent) => boolean): LabAgent | undefined {
	for (const a of agents) {
		if (pick(a)) return a;
		const k = find(a.children ?? [], pick);
		if (k) return k;
	}
	return undefined;
}

/**
 * The session id behind an agent tab (IMM-2899): set when the agent is a sub-agent dispatched into a session of its own.
 * `kids` is the session's dispatched_children, which the read carries whether or not the parent is in flight (its live
 * view, and so the agent, is gone once it ends).
 */
export function sessionIDOfTab(view: LabView | null | undefined, id: string, kids: readonly DispatchedChild[] = []): string | undefined {
	return find(view?.roots ?? [], (a) => a.id === id)?.session_id || kids.find((k) => k.id === id)?.id || undefined;
}

/** The dispatched sub-agent a tool call started: from the live view when there is one, else from dispatched_children. */
export function dispatchedChildOf(view: LabView | null | undefined, toolCallID: string, kids: readonly DispatchedChild[] = []): string | undefined {
	if (!toolCallID) return undefined;
	return find(view?.roots ?? [], (a) => !!a.session_id && a.parent_tool_call_id === toolCallID)?.id ?? kids.find((k) => k.parent_tool_call_id === toolCallID)?.id;
}

/** A dispatched child's row state as a sub-agent state: a child that stopped or went idle has finished its one task. */
function subAgentState(s: ActivitySession): ActivitySubAgent['state'] {
	switch (s.state) {
		case 'waiting':
			return 'waiting';
		case 'lost':
			return 'lost';
		case 'stopping':
			return 'stopping';
		case 'failed':
		case 'interrupted':
			return 'failed';
		case 'idle':
		case 'stopped':
			return 'done';
		default:
			return 'running';
	}
}

/**
 * The sessions of a listing without the dispatched children whose parent is on it (IMM-2899): each child is a
 * sub-agent of its parent's row instead (the parent's own chip and rows), keeping its state, so a child waiting for a
 * person still shows on the dashboard. A child whose parent is not listed (another page, or a filter that leaves it
 * out) stays a row, so it is never unreachable.
 */
export function foldDispatched(rows: ActivitySession[]): ActivitySession[] {
	const ids = new Set(rows.map((r) => r.id));
	const kids = new Map<string, ActivitySession[]>();
	for (const r of rows) {
		const p = r.parent_session_id;
		if (p && ids.has(p)) kids.set(p, [...(kids.get(p) ?? []), r]);
	}
	if (kids.size === 0) return rows;
	return rows
		.filter((r) => !(r.parent_session_id && ids.has(r.parent_session_id)))
		.map((r) => {
			const mine = kids.get(r.id);
			if (!mine) return r;
			// The server may already list a child among the sub-agents; it is then not added twice.
			const have = new Set(r.sub_agents.map((a) => a.id));
			const subs: ActivitySubAgent[] = mine.filter((k) => !have.has(k.id)).map((k) => ({
				id: k.id,
				parent_id: r.id,
				name: k.title,
				model: k.model,
				state: subAgentState(k),
				state_since: k.state_since,
				waiting: k.waiting,
				detail: k.detail ?? ''
			}));
			return { ...r, sub_agents: [...r.sub_agents, ...subs], attention: r.attention || mine.some((k) => k.attention || k.waiting) };
		});
}
