import { ApiError, type Project, type ProjectAccess } from '$lib/api';
import { workflowRunErrorText, workflowRunsRegistry, type WorkflowRun, type WorkflowRunDetail, type WorkflowRunsRegistry } from '$lib/api/workflowRuns';
import type { RunnableProject } from '$lib/components/RunWorkflowDialog.svelte';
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
	/**
	 * IMM-3229: the child runs read for for-each bodies (each shown body's selected item, `watch`), by run id, as last
	 * read. Kept after a child is no longer watched, so switching back shows it at once while it is read again.
	 */
	children = $state<Record<string, WorkflowRunDetail>>({});
	/**
	 * IMM-3229: why a watched child run could not be read, by run id, cleared by its next good read. Apart from `error`,
	 * so the top run's next read does not clear it.
	 */
	childErrors = $state<Record<string, string>>({});

	#registry: (projectID: string) => WorkflowRunsRegistry;
	#pollMs: number;
	#poller: Poller | null = null;
	/** IMM-3229: a poller per watched child run, by id. */
	#kids = new Map<string, Poller>();
	/** Set by `dispose`: the page is gone, so nothing starts reading again. */
	#disposed = false;

	constructor(opts: { registry?: (projectID: string) => WorkflowRunsRegistry; pollMs?: number } = {}) {
		this.#registry = opts.registry ?? ((id) => workflowRunsRegistry(id));
		this.#pollMs = opts.pollMs ?? 3000;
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
		if (kid) this.#kids.get(kid)?.supersede();
		const again = async () => {
			await this.refresh();
			if (kid) await this.#kids.get(kid)?.refresh();
		};
		try {
			const d = await this.#registry(run.project.id).answerGate(target, executionID, body);
			if (!this.#current(run.id)) return null;
			if (kid) this.children = { ...this.children, [kid]: d };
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
	 * IMM-3229: reads these child runs of the current run (the selected items' runs of the bodies shown) and no others:
	 * each new one is read at once and polled as the top run is (a tick skipped while a read is in flight, an older
	 * answer dropped), so a failed first read is tried again; it stops at a final status, or on a 403 or 404 (reading
	 * again will not help). A failed read says why in `childErrors`. One no longer named stops. Naming the same runs
	 * again changes nothing.
	 */
	watch(ids: readonly string[]) {
		const run = this.current;
		const want = new Set(this.#disposed || !run ? [] : ids);
		for (const [id, p] of this.#kids) {
			if (want.has(id)) continue;
			p.stop();
			this.#kids.delete(id);
		}
		if (!run) return;
		const api = this.#registry(run.project.id);
		for (const id of want) {
			if (this.#kids.has(id)) continue;
			const p: Poller = runPoller(
				() => api.get(id),
				(d) => {
					if (this.#kids.get(id) !== p) return;
					this.children = { ...this.children, [id]: d };
					this.#childError(id, '');
					if (isLive(d.status)) p.start();
					else p.stop();
				},
				{
					intervalMs: this.#pollMs,
					onError: (e) => {
						if (this.#kids.get(id) !== p) return;
						this.#childError(id, workflowRunErrorText(e, 'see'));
						if (e instanceof ApiError && (e.status === 403 || e.status === 404)) p.stop();
					}
				}
			);
			this.#kids.set(id, p);
			p.start();
			void p.refresh();
		}
	}

	/** Forgets the run and stops reading it (another workflow loaded, or the page left). */
	reset() {
		this.#poller?.stop();
		this.#poller = null;
		for (const p of this.#kids.values()) p.stop();
		this.#kids.clear();
		this.children = {};
		this.childErrors = {};
		this.current = null;
		this.error = '';
	}

	/** The page is gone: forgets the run, and a later `started` or `refresh` does nothing. */
	dispose() {
		this.#disposed = true;
		this.reset();
	}

	#childError(id: string, why: string) {
		if ((this.childErrors[id] ?? '') === why) return;
		const next = { ...this.childErrors };
		if (why) next[id] = why;
		else delete next[id];
		this.childErrors = next;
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
