import { ApiError } from '$lib/api';
import { workflowRunErrorText, type WorkflowRunDetail, type WorkflowRun } from '$lib/api/workflowRuns';
import { runPoller, type Poller } from './runPoller';

const LIVE: readonly WorkflowRun['status'][] = ['pending', 'running', 'waiting'];
const isLive = (status: WorkflowRun['status']) => LIVE.includes(status);

/**
 * IMM-3229, shared with the run page by IMM-3248: the child runs read for for-each bodies (each shown body's selected
 * item), by run id, as last read, each polled while live. The editor page (EditorRunState) and the project run page
 * (WorkflowRunGraph) both draw a for-each body from its item's child run, so both use this to read them.
 */
export class ChildRuns {
	/** Kept after a child is no longer watched, so switching back shows it at once while it is read again. */
	children = $state<Record<string, WorkflowRunDetail>>({});
	/** Why a watched child run could not be read, by run id, cleared by its next good read. */
	errors = $state<Record<string, string>>({});

	#read: (id: string) => Promise<WorkflowRunDetail>;
	#pollMs: number;
	/** A poller per watched child run, by id. */
	#kids = new Map<string, Poller>();

	constructor(read: (id: string) => Promise<WorkflowRunDetail>, pollMs = 3000) {
		this.#read = read;
		this.#pollMs = pollMs;
	}

	/**
	 * Reads these child runs and no others: each new one is read at once and polled as a top run is (a tick skipped while
	 * a read is in flight, an older answer dropped), so a failed first read is tried again; it stops at a final status,
	 * or on a 403 or 404 (reading again will not help). A failed read says why in `errors`. One no longer named stops.
	 * Naming the same runs again changes nothing.
	 */
	watch(ids: readonly string[]) {
		const want = new Set(ids);
		for (const [id, p] of this.#kids) {
			if (want.has(id)) continue;
			p.stop();
			this.#kids.delete(id);
		}
		for (const id of want) {
			if (this.#kids.has(id)) continue;
			const p: Poller = runPoller(
				() => this.#read(id),
				(d) => {
					if (this.#kids.get(id) !== p) return;
					this.children = { ...this.children, [id]: d };
					this.#error(id, '');
					if (isLive(d.status)) p.start();
					else p.stop();
				},
				{
					intervalMs: this.#pollMs,
					onError: (e) => {
						if (this.#kids.get(id) !== p) return;
						this.#error(id, workflowRunErrorText(e, 'see'));
						if (e instanceof ApiError && (e.status === 403 || e.status === 404)) p.stop();
					}
				}
			);
			this.#kids.set(id, p);
			p.start();
			void p.refresh();
		}
	}

	/** A child run's answer from elsewhere (a gate's answer): stored now, and a read in flight is dropped. */
	set(id: string, detail: WorkflowRunDetail) {
		this.#kids.get(id)?.supersede();
		this.children = { ...this.children, [id]: detail };
	}

	/** Drops the answer of a read of this child in flight (before a gate's answer). */
	supersede(id: string) {
		this.#kids.get(id)?.supersede();
	}

	/** Reads this child again now, if it is watched. */
	async refresh(id: string) {
		await this.#kids.get(id)?.refresh();
	}

	/** Forgets every child and stops reading them. */
	reset() {
		for (const p of this.#kids.values()) p.stop();
		this.#kids.clear();
		this.children = {};
		this.errors = {};
	}

	#error(id: string, why: string) {
		if ((this.errors[id] ?? '') === why) return;
		const next = { ...this.errors };
		if (why) next[id] = why;
		else delete next[id];
		this.errors = next;
	}
}
