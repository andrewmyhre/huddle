/**
 * IMM-3212: a light poller for a run, as WorkflowRunView reads its run: every `intervalMs` while started, a tick is
 * skipped while a read is in flight, and only the newest read's answer is applied, so a slow older answer never
 * overwrites a newer one (a final status above all). IMM-3213 reuses it for the steps' state on the graph.
 */
export type Poller = {
	/** Reads now; the answer is applied unless a newer read or `supersede` came after it. */
	refresh(): Promise<void>;
	/** Drops the answer of any read in flight: call before applying a value from elsewhere (a cancel's answer). */
	supersede(): void;
	/** Polls every interval until `stop`; starting a started poller changes nothing. */
	start(): void;
	stop(): void;
	readonly polling: boolean;
};

export function runPoller<T>(read: () => Promise<T>, apply: (value: T) => void, opts: { intervalMs?: number; onError?: (e: unknown) => void } = {}): Poller {
	const intervalMs = opts.intervalMs ?? 3000;
	let seq = 0;
	let inFlight = false;
	let timer: ReturnType<typeof setInterval> | null = null;

	async function refresh() {
		const mine = ++seq;
		inFlight = true;
		try {
			const value = await read();
			if (mine === seq) apply(value);
		} catch (e) {
			if (mine === seq) opts.onError?.(e);
		} finally {
			if (mine === seq) inFlight = false;
		}
	}

	return {
		refresh,
		supersede() {
			seq++;
			inFlight = false;
		},
		start() {
			if (timer !== null) return;
			timer = setInterval(() => {
				if (!inFlight) void refresh();
			}, intervalMs);
		},
		stop() {
			if (timer !== null) clearInterval(timer);
			timer = null;
		},
		get polling() {
			return timer !== null;
		}
	};
}
