import { ApiError, type Project, type ProjectAccess } from '$lib/api';
import { workflowRunErrorText, workflowRunsRegistry, type WorkflowRun, type WorkflowRunDetail, type WorkflowRunsRegistry } from '$lib/api/workflowRuns';
import type { RunnableProject } from '$lib/components/RunWorkflowDialog.svelte';
import { ChildRuns } from './childRuns.svelte';
import { runPoller, type Poller } from './runPoller';

export type RunStatus = WorkflowRun['status'];

/**
 * IMM-3212: the run started from the editor: its id, the project it runs in, its status, and the run as last read.
 * IMM-3213 draws the steps' state from `detail` and IMM-3214 opens a step's session from it.
 */
export type EditorRun = { id: string; project: RunnableProject; status: RunStatus; detail: WorkflowRunDetail };

/** IMM-3212: a run in these may still change: the editor shows Stop and keeps reading it. */
export const LIVE_STATUSES: readonly RunStatus[] = ['pending', 'running', 'waiting'];
export const isLive = (status: RunStatus | undefined): boolean => status !== undefined && LIVE_STATUSES.includes(status);

/**
 * IMM-3212: the projects the editor's Run offers: those of the workflow's organization where the person may run
 * workflows (as the home page's Run workflow, IMM-3172) and read runs (WorkflowRuns: Read), so the run can be followed.
 */
export function runnableProjects(
	projects: readonly Project[],
	organizationID: string,
	access: Pick<ProjectAccess, 'canRunWorkflows' | 'canReadWorkflowRuns' | 'canReadPermissionRules' | 'canCreatePermissionRules'>
): RunnableProject[] {
	// IMM-3236: each with the rights the run form's Permission mode choice reads.
	return projects
		.filter((p) => p.organization_id === organizationID && access.canRunWorkflows(p.id, p.organization_id) && access.canReadWorkflowRuns(p.id, p.organization_id))
		.map((p) => ({
			id: p.id,
			name: p.name,
			slug: p.slug,
			organization_slug: p.organization_slug,
			canReadMode: access.canReadPermissionRules(p.id, p.organization_id),
			canChooseMode: access.canCreatePermissionRules(p.id, p.organization_id)
		}));
}

/**
 * IMM-3212: the editor page's run state. `started` stores a run and reads it every `pollMs` while it is live;
 * `stop` cancels it. A read or a cancel that fails says so in `error`; the run stays as last known.
 */
export class EditorRunState {
	current = $state<EditorRun | null>(null);
	error = $state('');
	/** A cancel in flight. */
	stopping = $state(false);
	readonly live = $derived(isLive(this.current?.status));
	/** IMM-3229: the child runs read for for-each bodies, read in the current run's project (IMM-3248: ChildRuns). */
	readonly #kids: ChildRuns;
	/** The child runs read so far, by run id, as last read. */
	get children(): Record<string, WorkflowRunDetail> {
		return this.#kids.children;
	}
	/** IMM-3229: why a watched child run could not be read, by run id, cleared by its next good read. */
	get childErrors(): Record<string, string> {
		return this.#kids.errors;
	}

	#registry: (projectID: string) => WorkflowRunsRegistry;
	#pollMs: number;
	#poller: Poller | null = null;
	/** Set by `dispose`: the page is gone, so nothing starts reading again. */
	#disposed = false;

	constructor(opts: { registry?: (projectID: string) => WorkflowRunsRegistry; pollMs?: number } = {}) {
		this.#registry = opts.registry ?? ((id) => workflowRunsRegistry(id));
		this.#pollMs = opts.pollMs ?? 3000;
		this.#kids = new ChildRuns((id) => {
			if (!this.current) throw new Error('No run is shown.');
			return this.#registry(this.current.project.id).get(id);
		}, this.#pollMs);
	}

	/** A run the dialog started: stored, read again at once, and polled while live. */
	started(project: RunnableProject, detail: WorkflowRunDetail) {
		// A start that answers after the page left polls nothing.
		if (this.#disposed) return;
		this.reset();
		this.#set(project, detail);
		const api = this.#registry(project.id);
		const id = detail.id;
		this.#poller = runPoller(
			() => api.get(id),
			(d) => this.#current(id) && this.#set(project, d),
			{ intervalMs: this.#pollMs, onError: (e) => this.#current(id) && (this.error = workflowRunErrorText(e, 'see')) }
		);
		void this.refresh();
	}

	/** Reads the run now (after start and after stop). */
	async refresh() {
		if (this.#disposed) return;
		await this.#poller?.refresh();
		this.#follow();
	}

	/** Cancels the live run. Null once cancelled, else why not (a 409 reads the run again: it has ended). */
	async stop(): Promise<string | null> {
		const run = this.current;
		if (!run || this.stopping) return null;
		this.stopping = true;
		this.error = '';
		// A poll answer from before the cancel must not overwrite the cancelled run.
		this.#poller?.supersede();
		try {
			const d = await this.#registry(run.project.id).cancel(run.id);
			if (this.#current(run.id)) this.#set(run.project, d);
			await this.refresh();
			return null;
		} catch (e) {
			const why = workflowRunErrorText(e, 'cancel');
			if (e instanceof ApiError && e.status === 409) await this.refresh();
			return why;
		} finally {
			this.stopping = false;
		}
	}

	/**
	 * IMM-3213: answers a waiting gate of the run (the gate answer route). Null once answered (the run read again), else
	 * why not. A 409 means someone answered it first, or the run ended: "Already answered.", and the run is read again.
	 * IMM-3229: `runID` names a child run of the current one (a gate in a for-each body's item), answered on that run;
	 * then both it and the top run are read again.
	 */
	async answer(executionID: string, body: { answer_id: string; comment?: string; output?: Record<string, unknown> }, runID?: string): Promise<string | null> {
		const run = this.current;
		if (!run || this.#disposed) return null;
		const target = runID ?? run.id;
		const kid = target === run.id ? undefined : target;
		// A poll answer from before the gate's answer must not show it waiting again.
		this.#poller?.supersede();
		if (kid) this.#kids.supersede(kid);
		const again = async () => {
			await this.refresh();
			if (kid) await this.#kids.refresh(kid);
		};
		try {
			const d = await this.#registry(run.project.id).answerGate(target, executionID, body);
			if (!this.#current(run.id)) return null;
			if (kid) this.#kids.set(kid, d);
			else this.#set(run.project, d);
			await again();
			return null;
		} catch (e) {
			if (e instanceof ApiError && e.status === 409) {
				await again();
				return 'Already answered.';
			}
			return workflowRunErrorText(e, 'answer');
		}
	}

	/**
	 * IMM-3229: reads these child runs of the current run (the selected items' runs of the bodies shown) and no others
	 * (ChildRuns.watch); none once the page is gone or no run is shown.
	 */
	watch(ids: readonly string[]) {
		this.#kids.watch(this.#disposed || !this.current ? [] : ids);
	}

	/** Forgets the run and stops reading it (another workflow loaded, or the page left). */
	reset() {
		this.#poller?.stop();
		this.#poller = null;
		this.#kids.reset();
		this.current = null;
		this.error = '';
	}

	/** The page is gone: forgets the run, and a later `started` or `refresh` does nothing. */
	dispose() {
		this.#disposed = true;
		this.reset();
	}

	#current(id: string) {
		return this.current?.id === id;
	}

	#set(project: RunnableProject, detail: WorkflowRunDetail) {
		this.current = { id: detail.id, project, status: detail.status, detail };
		this.error = '';
		this.#follow();
	}

	/** Polls while the run is live, and not after. */
	#follow() {
		if (!this.#poller) return;
		if (this.live) this.#poller.start();
		else this.#poller.stop();
	}
}
