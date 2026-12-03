import { eventsOfAgent } from '$lib/activityPanel';
import { agentEventOf } from '$lib/agentEvent';
import type { LabAgent, LabEvent, LabView } from '$lib/api';

/**
 * The open agent tabs of a session's stream window (IMM-2637). `ids` are the
 * sub-agent tabs in the order they were opened; `active` is the one showing,
 * or null for the main stream, which is always the first tab and the default.
 * Nothing is stored: the tabs are in the page, and a reload starts on main.
 */
export type AgentTabs = { ids: string[]; active: string | null };

export const MAIN_TABS: AgentTabs = { ids: [], active: null };

/** Opens an agent's tab (or just selects it when open). Opening a root agent selects the main tab. */
export function openTab(t: AgentTabs, id: string, view: LabView | null | undefined): AgentTabs {
	if (view?.roots.some((r) => r.id === id)) return { ...t, active: null };
	return { ids: t.ids.includes(id) ? t.ids : [...t.ids, id], active: id };
}

/** Closes a tab. Closing the one showing selects its left neighbour, or main. */
export function closeTab(t: AgentTabs, id: string): AgentTabs {
	const i = t.ids.indexOf(id);
	if (i < 0) return t;
	const ids = t.ids.filter((x) => x !== id);
	return { ids, active: t.active === id ? (ids[i - 1] ?? null) : t.active };
}

function find(agents: readonly LabAgent[], id: string): LabAgent | undefined {
	for (const a of agents) {
		if (a.id === id) return a;
		const k = find(a.children ?? [], id);
		if (k) return k;
	}
	return undefined;
}

/**
 * An agent's tab label: its name from the live tree, else from its agent_started
 * event (a dismissed or swept agent is out of the tree but its events stay),
 * else its id.
 */
export function agentLabel(view: LabView | null | undefined, events: readonly LabEvent[], id: string): string {
	const live = find(view?.roots ?? [], id)?.name;
	if (live) return live;
	for (const e of events) {
		const ae = agentEventOf(e);
		if (ae?.agent_id === id && ae.agent_started?.name) return ae.agent_started.name;
	}
	return id;
}

/** The agent's own events, in stream order: the existing event stream filtered by agent id. */
export const agentEvents = eventsOfAgent;
