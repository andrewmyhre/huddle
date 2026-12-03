import type { ProjectFileListing } from '$lib/api';

/** The part of EventSource this module uses, so a test can supply a fake. */
export interface FilesSourceLike {
	addEventListener(type: string, listener: (ev: Event) => void): void;
	close(): void;
	/** EventSource's: 2 (CLOSED) means the browser gave up, for example a non-200 on a reconnect. */
	readyState?: number;
}

/** What of the page this module watches. */
export interface VisibilityDoc {
	readonly visibilityState: string;
	addEventListener(type: 'visibilitychange', listener: () => void): void;
	removeEventListener(type: 'visibilitychange', listener: () => void): void;
}

export interface FilesStreamOptions {
	/** The listing now (the first one, then each change). */
	onListing: (l: ProjectFileListing) => void;
	/** The folder no longer exists. */
	onGone: () => void;
	/** The stream is down (true) or back (false): the owner shows a quiet note while it is down. */
	onStale?: (stale: boolean) => void;
	/** A one-off reload of the folder, asked when the stream is given up on, so the list does not go silently stale. */
	reload?: () => void;
	create?: (url: string) => FilesSourceLike;
	/** The page whose visibility is watched; the stream is closed while it is hidden. */
	doc?: VisibilityDoc;
	/** Reconnect delays: the first, and the longest (it doubles per failure). */
	retryMs?: number;
	maxRetryMs?: number;
}

/** The stream URL of a folder's live listing (IMM-2563). */
export function filesStreamUrl(projectID: string, path: string): string {
	return `/api/v1/projects/${encodeURIComponent(projectID)}/files/stream${path === '' ? '' : `?path=${encodeURIComponent(path)}`}`;
}

const CLOSED = 2;

/**
 * Subscribes to a folder's listing as server-sent events and keeps it alive.
 * - EventSource reconnects by itself while it is connecting (the server ends a stream every few minutes on purpose).
 * - When the browser gives up (readyState CLOSED, e.g. a 429 or 5xx on a reconnect) the stream is reopened with a
 *   doubling delay, one reload is asked for, and onStale(true) tells the owner to show a note until a listing arrives.
 * - A server `error` frame that says retry:false (access withdrawn) is final: no reopening, the note stays.
 * - While the tab is hidden the stream is closed; when it shows again the stream is reopened (and a reload asked for).
 * Returns the close function; a browser without EventSource gets a no-op.
 */
export function openFilesStream(projectID: string, path: string, o: FilesStreamOptions): () => void {
	const create = o.create ?? (typeof EventSource !== 'undefined' ? (u: string) => new EventSource(u) : undefined);
	if (!create) return () => {};
	const doc = o.doc ?? (typeof document !== 'undefined' ? document : undefined);
	const first = o.retryMs ?? 2000;
	const longest = o.maxRetryMs ?? 30000;
	let src: FilesSourceLike | null = null;
	let timer: ReturnType<typeof setTimeout> | null = null;
	let failures = 0;
	let finished = false;
	let stale = false;

	const setStale = (v: boolean) => {
		if (stale !== v) o.onStale?.((stale = v));
	};
	const stop = () => {
		if (timer) clearTimeout(timer);
		timer = null;
		src?.close();
		src = null;
	};
	const connect = () => {
		stop();
		const s = create(filesStreamUrl(projectID, path));
		src = s;
		s.addEventListener('listing', (ev) => {
			if (src !== s) return;
			failures = 0;
			setStale(false);
			try {
				o.onListing(JSON.parse((ev as MessageEvent).data) as ProjectFileListing);
			} catch {
				/* a frame that is not JSON is ignored */
			}
		});
		s.addEventListener('gone', () => {
			if (src !== s) return;
			finished = true;
			stop();
			o.onGone();
		});
		s.addEventListener('error', (ev) => {
			if (src !== s) return;
			const data = (ev as MessageEvent).data;
			if (typeof data === 'string' && data !== '') {
				// The server's own error frame.
				let retry = false;
				try {
					retry = (JSON.parse(data) as { retry?: boolean }).retry === true;
				} catch {
					/* treated as final */
				}
				if (!retry) {
					finished = true;
					stop();
					setStale(true);
					return;
				}
			} else if (s.readyState !== CLOSED) {
				return; // the browser is reconnecting by itself
			}
			// Given up: reopen later, back off, and ask for one reload so the list is not silently stale.
			setStale(true);
			stop();
			if (failures === 0) o.reload?.();
			timer = setTimeout(connect, Math.min(longest, first * 2 ** failures));
			failures++;
		});
	};
	const onVisibility = () => {
		if (finished || !doc) return;
		if (doc.visibilityState === 'hidden') stop();
		else if (src === null) {
			failures = 0;
			o.reload?.();
			connect();
		}
	};

	if (!doc || doc.visibilityState !== 'hidden') connect();
	doc?.addEventListener('visibilitychange', onVisibility);
	return () => {
		finished = true;
		stop();
		doc?.removeEventListener('visibilitychange', onVisibility);
	};
}
