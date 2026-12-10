import { projectWorkflowsHref } from './routing';
import type { components } from './api/openapi';

/** The run a workflow step session belongs to, as the sessions lists return it (IMM-3173). */
export type SessionRun = components['schemas']['SessionWorkflowRun'];

/** One entry of a sessions list: an ordinary session, or a workflow run's step sessions under one line. */
export type SessionEntry<T> = { kind: 'session'; row: T } | { kind: 'run'; run: SessionRun; rows: T[] };

const STATUS_TEXT: Record<string, string> = {
	pending: 'Pending',
	running: 'Running',
	waiting: 'Waiting for approval',
	finished: 'Finished',
	failed: 'Failed',
	cancelled: 'Cancelled'
};

/** The text of a run's status, or the status itself when it is one this client does not know. */
export function runStatusText(status: string): string {
	return STATUS_TEXT[status] ?? status;
}

/** The line over a run's step sessions: `<workflow name> - <status>`. */
export function runHeading(run: SessionRun): string {
	return `${run.workflow_name} - ${runStatusText(run.status)}`;
}

/** The link to a run's page (the project's Workflows tab, which opens the run). */
export function runHref(run: SessionRun, project: { slug: string; organization_slug?: string }): string {
	return projectWorkflowsHref(project, { run: run.run_id });
}

/**
 * The order of a run tree's step sessions under one line (IMM-3181): by when each step started, since `seq` counts per
 * run; a row without a time (an older server) falls back to `seq`.
 */
function byStart(a: SessionRun | undefined, b: SessionRun | undefined): number {
	// Parsed, not compared as text: RFC 3339 times with and without a fraction do not sort as strings.
	const x = a?.at ? Date.parse(a.at) : NaN;
	const y = b?.at ? Date.parse(b.at) : NaN;
	if (!Number.isNaN(x) && !Number.isNaN(y) && x !== y) return x - y;
	return (a?.seq ?? 0) - (b?.seq ?? 0);
}

/**
 * Group a list's workflow step sessions by run (IMM-3173). A run's line takes the place of the first of its sessions in
 * `rows`, wherever the others are, and its steps follow in the order they started. A child run's steps (IMM-3181) group under the TOP run's line: the server sends the top run as `run_id`, with `step_run_id` naming the child. An ordinary session, and a step session
 * the caller may not read the run of (the server leaves `workflow_run` out), stays a plain row in its place. The run's
 * status is the one the server sent with the row, so a refresh of the list updates the line.
 */
export function groupByRun<T extends { workflow_run?: SessionRun }>(rows: readonly T[]): SessionEntry<T>[] {
	const out: SessionEntry<T>[] = [];
	const at = new Map<string, Extract<SessionEntry<T>, { kind: 'run' }>>();
	for (const row of rows) {
		const run = row.workflow_run;
		if (!run) {
			out.push({ kind: 'session', row });
			continue;
		}
		const have = at.get(run.run_id);
		if (have) {
			have.rows.push(row);
			continue;
		}
		const entry: Extract<SessionEntry<T>, { kind: 'run' }> = { kind: 'run', run, rows: [row] };
		at.set(run.run_id, entry);
		out.push(entry);
	}
	for (const entry of at.values()) entry.rows.sort((a, b) => byStart(a.workflow_run, b.workflow_run));
	return out;
}
