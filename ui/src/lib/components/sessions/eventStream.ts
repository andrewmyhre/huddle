import type { Session, SessionMessage, LabEvent, LabView } from '$lib/api';

/** The part of EventSource this module uses, so a test can supply a fake. */
export interface EventSourceLike {
	addEventListener(type: string, listener: (ev: Event) => void): void;
	close(): void;
}

/** The server's reconnect delay (`retry: 2000`), which doubles per failure in a row. */
export const STREAM_RETRY_MS = 2000;
/** Failures in a row (no connection opened between them) after which the stream is given up for polling. */
export const STREAM_MAX_FAILURES = 3;

/** At most this many resyncs within RESYNC_WINDOW_MS reopen at once; the next goes through reconnect()'s backoff. */
export const RESYNC_MAX = 3;
export const RESYNC_WINDOW_MS = 10_000;

export interface EventStreamOptions {
	/** The stream URL resuming after the given seq. */
	url: (afterSeq: number) => string;
	/** The last seq the owner has applied; read at every (re)connect. */
	afterSeq: () => number;
	onEvent: (e: LabEvent) => void;
	/** A stored event the server could not decode: the owner moves its cursor past seq. */
	onSkipped: (seq: number) => void;
	/** `event: end`: the session is no longer live. The stream is closed. */
	onEnd: () => void;
	/** `event: error` with retry false (unauthorized): the stream is closed and not reopened. */
	onDenied: () => void;
	/** The stream failed too often (or cannot be built): the owner polls instead. The stream is closed. */
	onGiveUp: () => void;
	/** `event: session` (IMM-2648): the row and the live agent tree, as the session read returns them. */
	onSession?: (d: { session: Session; view: LabView | null }) => void;
	/** `event: messages`: every message of the session, with the stream's message version v (absent from a server that sends none). */
	onMessages?: (messages: SessionMessage[], v: number | null) => void;
	/**
	 * `event: messages_delta` (IMM-2658, with `delta=true` in the URL): only the messages that changed, the version
	 * v it makes and the version prev it applies to. The owner merges it with applyMessageDelta and calls resync()
	 * when that reports a gap.
	 */
	onMessagesDelta?: (d: MessagesDelta) => void;
	/** `event: queue`: the queue changed, so its action flags are read once (they depend on who asks). */
	onQueue?: () => void;
	/** A connection opened. */
	onOpen?: () => void;
	create?: (url: string) => EventSourceLike;
}

/** A messages_delta frame. */
export interface MessagesDelta {
	v: number;
	prev: number;
	messages: SessionMessage[];
}

/**
 * Merge a delta into the held messages (IMM-2658). `held` is the version of the last messages frame applied.
 * Returns the new list and version; `duplicate` when the delta is not newer than held (a repeat: ignored);
 * `gap` when it does not apply to the held version (a missed frame: the owner resyncs, and the stream's next
 * full frame replaces the list). The merge replaces messages by `n` and keeps the list in n order.
 */
export function applyMessageDelta(
	messages: SessionMessage[],
	held: number,
	d: MessagesDelta
): { messages: SessionMessage[]; v: number } | 'duplicate' | 'gap' {
	if (d.v <= held) return 'duplicate';
	if (d.prev !== held) return 'gap';
	const byN = new Map(messages.map((m) => [m.n, m]));
	for (const m of d.messages) byN.set(m.n, m);
	return { messages: [...byN.values()].sort((a, b) => a.n - b.n), v: d.v };
}

/** Whether this browser can open a stream at all. */
export function streamSupported(): boolean {
	return typeof EventSource !== 'undefined';
}

/**
 * One session's server-sent event stream (IMM-2408), with the reconnect
 * logic around EventSource. It reconnects itself from the owner's last seq
 * (after_seq in the URL, so no dependence on the browser's Last-Event-ID) and
 * stops for good on end, a denial, a give-up or close(). Callbacks of a
 * replaced source are ignored.
 */
export class SessionEventStream {
	private source: EventSourceLike | null = null;
	private timer: ReturnType<typeof setTimeout> | null = null;
	private failures = 0;
	private closed = false;
	private resyncs: number[] = [];

	constructor(private readonly o: EventStreamOptions) {}

	get active(): boolean {
		return !this.closed;
	}

	start() {
		this.connect();
	}

	close() {
		this.closed = true;
		if (this.timer) clearTimeout(this.timer);
		this.timer = null;
		this.source?.close();
		this.source = null;
	}

	private connect() {
		if (this.closed) return;
		let src: EventSourceLike;
		try {
			src = (this.o.create ?? ((u) => new EventSource(u)))(this.o.url(this.o.afterSeq()));
		} catch {
			this.giveUp();
			return;
		}
		this.source = src;
		const mine = () => !this.closed && this.source === src;
		src.addEventListener('open', () => {
			if (!mine()) return;
			this.failures = 0;
			this.o.onOpen?.();
		});
		src.addEventListener('message', (ev) => {
			if (!mine()) return;
			let e: LabEvent;
			try {
				e = JSON.parse((ev as MessageEvent).data) as LabEvent;
			} catch {
				return;
			}
			this.o.onEvent(e);
		});
		src.addEventListener('skipped', (ev) => {
			if (!mine()) return;
			const d = frame<{ seq?: number }>(ev);
			if (typeof d?.seq === 'number') this.o.onSkipped(d.seq);
		});
		src.addEventListener('session', (ev) => {
			if (!mine()) return;
			const d = frame<{ session?: Session; view?: LabView | null }>(ev);
			if (d?.session) this.o.onSession?.({ session: d.session, view: d.view ?? null });
		});
		src.addEventListener('messages', (ev) => {
			if (!mine()) return;
			const d = frame<{ messages?: SessionMessage[]; v?: number }>(ev);
			if (Array.isArray(d?.messages)) this.o.onMessages?.(d.messages, typeof d.v === 'number' ? d.v : null);
		});
		src.addEventListener('messages_delta', (ev) => {
			if (!mine()) return;
			const d = frame<Partial<MessagesDelta>>(ev);
			if (d && Array.isArray(d.messages) && typeof d.v === 'number' && typeof d.prev === 'number') {
				this.o.onMessagesDelta?.({ v: d.v, prev: d.prev, messages: d.messages });
			}
		});
		src.addEventListener('queue', () => {
			if (!mine()) return;
			this.o.onQueue?.();
		});
		src.addEventListener('end', () => {
			if (!mine()) return;
			this.close();
			this.o.onEnd();
		});
		// A named `event: error` frame and the browser's own connection error share
		// the type 'error'; only the frame carries a string payload.
		src.addEventListener('error', (ev) => {
			if (!mine()) return;
			if (typeof (ev as MessageEvent).data === 'string') {
				const d = frame<{ retry?: boolean }>(ev);
				if (d?.retry === true) this.reconnect();
				else {
					this.close();
					this.o.onDenied();
				}
				return;
			}
			this.reconnect();
		});
	}

	/**
	 * Reopen the stream now, from the owner's last seq: a connect sends every message in full, which is how a
	 * client that missed a delta recovers (IMM-2658). It is not a failure, so it does not count toward giving up.
	 */
	resync() {
		if (this.closed) return;
		// A gap that persists would reconnect in a tight loop: past the cap, take the backoff path.
		const now = Date.now();
		this.resyncs = this.resyncs.filter((t) => now - t < RESYNC_WINDOW_MS);
		this.resyncs.push(now);
		if (this.resyncs.length > RESYNC_MAX) {
			this.reconnect();
			return;
		}
		this.source?.close();
		this.source = null;
		if (this.timer) clearTimeout(this.timer);
		this.timer = null;
		this.connect();
	}

	/** Drop the source and reopen after the delay, or give up after too many failures in a row. */
	private reconnect() {
		this.source?.close();
		this.source = null;
		this.failures++;
		if (this.failures >= STREAM_MAX_FAILURES) {
			this.giveUp();
			return;
		}
		this.timer = setTimeout(() => {
			this.timer = null;
			this.connect();
		}, STREAM_RETRY_MS * 2 ** (this.failures - 1));
	}

	private giveUp() {
		this.close();
		this.o.onGiveUp();
	}
}

function frame<T>(ev: Event): T | null {
	try {
		return JSON.parse((ev as MessageEvent).data) as T;
	} catch {
		return null;
	}
}
