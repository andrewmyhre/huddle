import type { AgentEventJSON, StreamEntry, WorkflowNoticeJSON } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';

export const WORKFLOW_NOTICE_CODES = ['workflow_run_started', 'workflow_step_started', 'workflow_step_answered', 'workflow_run_finished', 'workflow_approval_needed', 'workflow_approval_answered'] as const;
export type WorkflowNoticeCode = (typeof WORKFLOW_NOTICE_CODES)[number];

export type WorkflowNoticeView = { code: WorkflowNoticeCode; text: string; data: WorkflowNoticeJSON };

/** The workflow notice (IMM-3093) an entry is, or null for any other entry. */
export function workflowNoticeOf(x: StreamEntry): WorkflowNoticeView | null {
	if (x.type !== 'notice') return null;
	const n = ((x.json as LabEvent | undefined)?.event as AgentEventJSON | undefined)?.notice;
	const code = n?.code as WorkflowNoticeCode | undefined;
	if (!code || !WORKFLOW_NOTICE_CODES.includes(code)) return null;
	return { code, text: n?.text ?? '', data: n?.workflow ?? {} };
}
