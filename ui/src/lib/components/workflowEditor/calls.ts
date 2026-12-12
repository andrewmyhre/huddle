import type { Callee } from './flow';

/** A workflow a for-each or a Workflow step can call, as the picker shows it (IMM-3191). */
export interface CalledWorkflow extends Callee {
	name: string;
}

/**
 * What a call needs from the page (IMM-3191; IMM-3227 for Workflow steps too): the workflows it may call, a called
 * workflow's steps for the preview, and the moves that leave the page (each saves this workflow first, and resolves with
 * why not if it can't).
 */
export interface ForEachCalls {
	/** The organization's workflows except this one. */
	workflows(): Promise<CalledWorkflow[]>;
	/** A workflow's step names, in order. */
	steps(workflowId: string): Promise<string[]>;
	/** A called workflow's editor, opened with this workflow as its parent. */
	href(workflowId: string): string;
	/** Saves this workflow, then opens a called workflow's editor. */
	open(workflowId: string): Promise<string | null>;
	/**
	 * Saves this workflow, creates a workflow for a for-each (by its row id) or IMM-3227 a Workflow step (by its step
	 * id), picks it there, saves again, then opens its editor.
	 */
	create(id: string): Promise<string | null>;
}
