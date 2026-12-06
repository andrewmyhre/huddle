/** The prefix of the `created_by` the server stores on a finished background sub-agent's result message (IMM-3096). */
export const SUBAGENT_PREFIX = 'subagent:';

export type SubAgentResult = {
	/** The child session's id: the part of `created_by` after the prefix. */
	childID: string;
	title: string;
	/** `completed`, `failed`, or empty when the text does not say. */
	outcome: 'completed' | 'failed' | '';
	/** The child's reply or error, the text after the first line. */
	reply: string;
};

/**
 * A stored message sent by a finished sub-agent, not a person: its `created_by` is `subagent:<child id>` and its text
 * `[Sub-agent finished] "<title>" (session <id>) ended: completed.` then the reply. Undefined for any other sender.
 */
export function subAgentResult(createdBy: string | undefined, text: string | undefined): SubAgentResult | undefined {
	if (!createdBy?.startsWith(SUBAGENT_PREFIX)) return undefined;
	const t = text ?? '';
	const m = /^\[Sub-agent finished\]\s*(?:"(.*)"\s*)?(?:\(session [^)]*\)\s*)?(?:ended:\s*(completed|failed)\.?)?[ \t]*\n?([\s\S]*)$/.exec(t);
	return {
		childID: createdBy.slice(SUBAGENT_PREFIX.length),
		title: m?.[1] || 'Sub-agent',
		outcome: (m?.[2] as 'completed' | 'failed' | undefined) ?? '',
		reply: (m ? m[3] : t).trim()
	};
}
