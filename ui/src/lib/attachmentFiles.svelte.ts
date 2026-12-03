import { ApiError, listProjectFiles, type ApiClient } from '$lib/api';
import { attachmentState, baseName, folderOf, type AttachmentState } from '$lib/attachmentFiles';

/** How long a folder's listing is reused, so a log of many attachments asks once per folder, not per row. */
export const LISTING_TTL_MS = 20_000;
/** How long a failed listing (not a 404, which is an answer) is reused: short, so "unknown" does not stick. */
export const ERROR_TTL_MS = 2_000;
/** The most folders kept; the least recently used goes first. */
export const CACHE_MAX_FOLDERS = 100;
/** The most listings in flight at once, so a long log does not open a request per folder. */
export const MAX_CONCURRENT_LISTS = 4;

type Listing = Parameters<typeof attachmentState>[1];

/** What a log row shows for one attachment. */
export type Resolved = {
	state: AttachmentState;
	/** Where the file is now: the sent path, or the new one after a move made from this log. */
	path: string;
	/** `moved` or `deleted`: how a missing file went, when this browser did it; otherwise the log cannot tell. */
	how?: 'moved' | 'deleted';
};

const key = (projectID: string, path: string) => `${projectID}\u0000${path}`;

/**
 * What the log knows about its attachments' files (IMM-2434). The message
 * keeps the path it was sent with; this resolves where the file is now by
 * listing its folder, which also catches a move or delete made in the Files
 * tab or by an agent (as "moved or deleted": the project's files keep no
 * history to say which). A move or delete made from the log's own menu is
 * remembered for this page, so the row can say "moved to" or "deleted"; a
 * reload falls back to the listing alone.
 */
export class AttachmentFiles {
	/** Bumped when the cache is dropped, so rows resolve again. */
	version = $state(0);
	private redirects = new Map<string, string>();
	private gone = new Set<string>();
	private cache = new Map<string, { at: number; p: Promise<Listing>; settled: boolean; failed: boolean }>();
	private active = 0;
	private waiting: (() => void)[] = [];

	constructor(private now: () => number = Date.now) {}

	private async slot<T>(run: () => Promise<T>): Promise<T> {
		if (this.active >= MAX_CONCURRENT_LISTS) await new Promise<void>((r) => this.waiting.push(r));
		else this.active++;
		try {
			return await run();
		} finally {
			// Hand the slot to the next waiter, or free it.
			const next = this.waiting.shift();
			if (next) next();
			else this.active--;
		}
	}

	private list(client: ApiClient | undefined, projectID: string, folder: string): Promise<Listing> {
		const k = key(projectID, folder);
		const hit = this.cache.get(k);
		if (hit && (!hit.settled || this.now() - hit.at < (hit.failed ? ERROR_TTL_MS : LISTING_TTL_MS))) {
			// Used now: last in the order, so the oldest-used is the first to go.
			this.cache.delete(k);
			this.cache.set(k, hit);
			return hit.p;
		}
		const entry = { at: this.now(), p: undefined as unknown as Promise<Listing>, settled: false, failed: false };
		entry.p = this.slot(() => listProjectFiles(client, projectID, folder)).then(
			(l): Listing => ({ entries: l.entries ?? [] }),
			(e): Listing => {
				const status = e instanceof ApiError ? e.status : 0;
				entry.failed = status !== 404;
				return { status };
			}
		);
		void entry.p.then(() => {
			entry.settled = true;
			entry.at = this.now();
		});
		this.cache.delete(k);
		this.cache.set(k, entry);
		while (this.cache.size > CACHE_MAX_FOLDERS) this.cache.delete(this.cache.keys().next().value as string);
		return entry.p;
	}

	/** Where the file is now. A file at its sent path is present whatever was moved from it earlier. */
	async resolve(client: ApiClient | undefined, projectID: string, path: string): Promise<Resolved> {
		let at = path;
		let how: Resolved['how'];
		// A chain of moves made from this log is followed, never forever.
		for (let hops = 0; hops < 10; hops++) {
			const state = attachmentState(at, await this.list(client, projectID, folderOf(at)));
			if (state !== 'missing') return { state, path: at, how };
			const next = this.redirects.get(key(projectID, at));
			if (next === undefined) return { state, path: at, how: this.gone.has(key(projectID, at)) ? 'deleted' : how };
			at = next;
			how = 'moved';
		}
		return { state: 'missing', path: at, how };
	}

	/**
	 * Forget the listings of `folders` of a project (all of them when none are
	 * named) and have the rows check again: the rows of other folders get their
	 * cached answer, so an action costs a call per folder it touched.
	 */
	refresh(projectID?: string, folders?: readonly string[]) {
		if (projectID === undefined || folders === undefined) this.cache.clear();
		else for (const f of folders) this.cache.delete(key(projectID, f));
		this.version++;
	}

	/** The menu moved a file. */
	moved(projectID: string, from: string, to: string) {
		this.redirects.set(key(projectID, from), to);
		this.gone.delete(key(projectID, to));
		this.refresh(projectID, [folderOf(from), folderOf(to)]);
	}

	/** The menu deleted a file. */
	deleted(projectID: string, path: string) {
		this.gone.add(key(projectID, path));
		this.refresh(projectID, [folderOf(path)]);
	}
}

/** The one the log uses; a test builds its own. */
export const attachmentFiles = new AttachmentFiles();

/** The name shown for a file: the sent name, or after a move the new last segment. */
export function shownName(sentName: string, sentPath: string, now: string): string {
	return now === sentPath ? sentName : baseName(now);
}
