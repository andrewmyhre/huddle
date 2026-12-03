import type { LabAgent } from '$lib/api';

/**
 * What an agent is doing, in words (IMM-2636). The Agents dialog and the
 * Activity panel's tree print this, never a proto enum name.
 *
 * Precedence, first match wins:
 *   FAILED                               Failed
 *   STOPPED                              Finished
 *   LOST                                 Lost
 *   STARTING                             Starting
 *   a held permission or question,
 *     or AWAITING_PERMISSION             Waiting for you
 *   IDLE, no sub-agent working           Idle
 *   IDLE, a descendant WORKING or
 *     AWAITING_PERMISSION                Waiting on <child> (the direct child it runs under)
 *   activity COMPACTING                  Compacting
 *   activity RETRYING                    Retrying
 *   an Agent, Task or dispatch_agent
 *     tool in flight                     Waiting on <sub-agent name(s)>
 *   any other tool in flight             Running <tool name>
 *   activity MODEL_CALL                  Thinking
 *   anything else                        Working
 *
 * "Working" is the honest fallback: a harness that does not report
 * MODEL_CALL (capabilities.model_call_activity false) leaves a WORKING agent
 * with no tool in flight at UNSPECIFIED, and the UI does not guess "Thinking".
 */

/**
 * The tool names that start a sub-agent: the SDK's Agent (earlier Task), and
 * dispatch_agent (IMM-2655), whose child is a session of its own, so no
 * agent under this one names it and the label reads "Waiting on a sub-agent".
 */
const SUB_AGENT_TOOLS = new Set(['Agent', 'Task', 'mcp__huddle__dispatch_agent']);

/** Descendants in these states are doing something; FINISHED, FAILED, LOST and IDLE ones are not. */
const ACTIVE_STATES = new Set(['WORKING', 'AWAITING_PERMISSION']);

const bare = (s: string, prefix: string): string => (s.startsWith(prefix) ? s.slice(prefix.length) : s);

/** Whether this agent or anything under it is working or waiting on a permission. */
function activeBelow(a: LabAgent): boolean {
	return ACTIVE_STATES.has(bare(a.state, 'AGENT_STATE_')) || (a.children ?? []).some(activeBelow);
}

/** Every agent in the tree under (and including) these. */
function descendants(agents: readonly LabAgent[]): LabAgent[] {
	return agents.flatMap((a) => [a, ...descendants(a.children ?? [])]);
}

/** The colour family of a label: it follows the words, so "Waiting for you" is amber whatever state it came from. */
export type AgentTone = 'green' | 'amber' | 'red' | 'blue' | 'gray';

export type AgentLook = { text: string; tone: AgentTone };

export const agentLabel = (a: LabAgent): string => agentLook(a).text;

export function agentLook(a: LabAgent): AgentLook {
	const state = bare(a.state, 'AGENT_STATE_');
	const activity = bare(a.activity ?? '', 'ACTIVITY_');
	if (state === 'FAILED') return { text: 'Failed', tone: 'red' };
	if (state === 'STOPPED') return { text: 'Finished', tone: 'gray' };
	if (state === 'LOST') return { text: 'Lost', tone: 'red' };
	if (state === 'STARTING') return { text: 'Starting', tone: 'blue' };
	if (state === 'AWAITING_PERMISSION' || (a.permission_requests?.length ?? 0) > 0 || (a.question_requests?.length ?? 0) > 0) {
		return { text: 'Waiting for you', tone: 'amber' };
	}
	if (state === 'IDLE') {
		// Owner decision: an idle agent whose sub-agents work is working, main included.
		const busy = (a.children ?? []).filter(activeBelow);
		if (busy.length === 0) return { text: 'Idle', tone: 'gray' };
		const names = busy.map((k) => k.name || k.id).filter((n) => n !== '');
		return { text: names.length > 0 ? `Waiting on ${names.join(', ')}` : 'Working (sub-agents)', tone: 'green' };
	}
	if (activity === 'COMPACTING') return { text: 'Compacting', tone: 'green' };
	if (activity === 'RETRYING') return { text: 'Retrying', tone: 'amber' };
	const tools = (a.tools ?? []).filter((t) => !t.lost);
	const spawning = tools.filter((t) => SUB_AGENT_TOOLS.has(t.name));
	if (spawning.length > 0) {
		const kids = descendants(a.children ?? []);
		const names = spawning.map((t) => {
			const child = kids.find((k) => k.parent_tool_call_id === t.id);
			return child?.name || child?.id || '';
		});
		const known = names.filter((n) => n !== '');
		return { text: known.length > 0 ? `Waiting on ${known.join(', ')}` : 'Waiting on a sub-agent', tone: 'green' };
	}
	if (tools.length > 0) return { text: `Running ${tools[0].name}`, tone: 'green' };
	if (activity === 'MODEL_CALL') return { text: 'Thinking', tone: 'green' };
	return { text: 'Working', tone: 'green' };
}
