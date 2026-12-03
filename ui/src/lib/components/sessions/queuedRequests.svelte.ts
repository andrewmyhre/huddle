import { listRequests, type ApiClient, type RequestItem } from '$lib/api';

/**
 * The queue flags of the open session's requests (IMM-2404): GET
 * /api/v1/requests filtered to the session, kept apart from the
 * session poll so replacing that poll does not touch it. Each read takes
 * a number and only the latest may write, and a read for a session that
 * is no longer the open one is dropped.
 */
export class QueuedRequests {
	items: RequestItem[] = $state([]);
	private seq = 0;

	constructor(private readonly client: ApiClient | undefined) {}

	/** The request row of message n of the session, when the caller may see it. */
	of(sessionID: string, n: number): RequestItem | undefined {
		return this.items.find((r) => r.session_id === sessionID && r.n === n);
	}

	/** Read the session's requests; a failure keeps what was shown (the next read retries). */
	reload = async (sessionID: string): Promise<void> => {
		const mine = ++this.seq;
		try {
			const list = await listRequests(this.client, { session_id: sessionID });
			if (mine === this.seq) this.items = list.requests;
		} catch {
			// A 403 (no Requests: Read) or a network error: no actions are offered, or the old ones stay until the next read.
		}
	};

	/** Forget everything: the session was closed or replaced. */
	clear() {
		this.seq++;
		this.items = [];
	}
}
