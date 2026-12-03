import { ApiError, projectPath, type Problem } from '$lib/api';

/**
 * The write side of the Files tab (IMM-2431): upload, new folder, move,
 * delete and the zip. Plain fetch against the project's id (no organization
 * header needed). Errors are ApiError with the status and, when the API sent
 * one, the problem body; `retryAfter` is the Retry-After seconds of a 503.
 */

/** The most one upload may be (the broker's cap, 25 MiB). */
export const MAX_UPLOAD_BYTES = 25 * 1024 * 1024;

export class FileActionError extends ApiError {
	constructor(
		status: number,
		operation: string,
		problem: Problem | undefined,
		readonly retryAfter: number | null
	) {
		super(status, operation, problem);
		this.name = 'FileActionError';
	}
}

type F = typeof globalThis.fetch;

async function check(res: Response, operation: string): Promise<Response> {
	if (res.ok) return res;
	let problem: Problem | undefined;
	try {
		const body = await res.json();
		problem = body && typeof body === 'object' ? (body as Problem) : undefined;
	} catch {
		problem = undefined;
	}
	const ra = Number(res.headers.get('Retry-After'));
	throw new FileActionError(res.status, operation, problem, Number.isFinite(ra) && ra > 0 ? ra : null);
}

const files = (projectID: string) => `${projectPath(projectID)}/files`;
const q = (params: Record<string, string>) =>
	Object.entries(params)
		.map(([k, v]) => `${k}=${encodeURIComponent(v)}`)
		.join('&');

/**
 * Uploads `file` to `path`. The File itself is the body, so the browser
 * streams it from disk with a Content-Length and nothing is read into memory.
 * A file over the cap is refused here, before anything is sent. `parents` creates missing folders (IMM-2433). `replace`
 * uses PUT with overwrite=true; without it a name that exists is a 409.
 */
export async function uploadProjectFile(projectID: string, path: string, file: File, opts: { replace?: boolean; parents?: boolean; fetch?: F; signal?: AbortSignal } = {}): Promise<void> {
	const op = `${opts.replace ? 'PUT' : 'POST'} ${files(projectID)}/content`;
	if (file.size > MAX_UPLOAD_BYTES) throw new FileActionError(413, op, undefined, null);
	const query = (opts.replace ? q({ path, overwrite: 'true' }) : q({ path })) + (opts.parents ? '&parents=true' : '');
	const res = await (opts.fetch ?? globalThis.fetch)(`${files(projectID)}/content?${query}`, {
		method: opts.replace ? 'PUT' : 'POST',
		body: file,
		headers: { 'Content-Type': 'application/octet-stream' },
		signal: opts.signal
	});
	await check(res, op);
}

export async function makeProjectFolder(projectID: string, path: string, opts: { fetch?: F } = {}): Promise<void> {
	const op = `POST ${files(projectID)}/mkdir`;
	await check(await (opts.fetch ?? globalThis.fetch)(`${files(projectID)}/mkdir?${q({ path })}`, { method: 'POST' }), op);
}

export async function moveProjectFile(projectID: string, from: string, to: string, opts: { fetch?: F; signal?: AbortSignal } = {}): Promise<void> {
	const op = `POST ${files(projectID)}/move`;
	await check(await (opts.fetch ?? globalThis.fetch)(`${files(projectID)}/move?${q({ from, to })}`, { method: 'POST', signal: opts.signal }), op);
}

/** Deletes an entry; a folder (with everything in it) needs `recursive`. */
export async function deleteProjectEntry(projectID: string, path: string, recursive: boolean, opts: { fetch?: F; signal?: AbortSignal } = {}): Promise<void> {
	const op = `DELETE ${files(projectID)}/entry`;
	const query = recursive ? q({ path, recursive: 'true' }) : q({ path });
	await check(await (opts.fetch ?? globalThis.fetch)(`${files(projectID)}/entry?${query}`, { method: 'DELETE', signal: opts.signal }), op);
}

export type ZipPreflight = { files: number; dirs: number; bytes: number; skipped: number; exceeded: boolean; max_bytes: number; max_entries: number };

const pathsQuery = (paths: readonly string[]) => paths.map((p) => `path=${encodeURIComponent(p)}`).join('&');

/** What a zip of these paths ('.' is the whole project) would hold. 200 also when over a cap: see `exceeded`. */
export async function zipPreflight(projectID: string, paths: readonly string[], opts: { fetch?: F; signal?: AbortSignal } = {}): Promise<ZipPreflight> {
	const op = `GET ${files(projectID)}/zip/preflight`;
	const res = await check(await (opts.fetch ?? globalThis.fetch)(`${files(projectID)}/zip/preflight?${pathsQuery(paths)}`, { signal: opts.signal }), op);
	return (await res.json()) as ZipPreflight;
}

/** The zip's URL; navigating to it downloads (an attachment). */
export function zipUrl(projectID: string, paths: readonly string[]): string {
	return `${files(projectID)}/zip?${pathsQuery(paths)}`;
}

/** The last segment of a path, and its folder. */
export function splitPath(p: string): { dir: string; name: string } {
	const i = p.lastIndexOf('/');
	return i < 0 ? { dir: '', name: p } : { dir: p.slice(0, i), name: p.slice(i + 1) };
}

/**
 * A name typed for a new file or folder: one segment. Returns an error text,
 * or '' when fine. (The API checks again; this saves a round trip.)
 */
export function nameProblem(name: string): string {
	if (name.trim() === '') return 'Enter a name.';
	if (name.includes('/') || name.includes('\\')) return 'A name cannot contain a slash.';
	if (name === '.' || name === '..') return 'That name is not allowed.';
	return '';
}

/**
 * A destination typed for a move: a path inside the project, written with
 * slashes, no leading or trailing slash (refused, not stripped), no '.' or '..' segment. Returns the
 * cleaned path or an error.
 */
export function destinationPath(raw: string): { path: string } | { error: string } {
	const t = raw.trim();
	if (t === '') return { error: 'Enter a path.' };
	if (t.startsWith('/') || t.endsWith('/')) return { error: 'Do not start or end the path with a slash.' };
	if (t.includes('\\')) return { error: 'Use / between folders.' };
	const segs = t.split('/');
	if (segs.some((s) => s === '' || s === '.' || s === '..')) return { error: 'The path stays inside the project: no empty, . or .. parts.' };
	return { path: t };
}

/** The sentence for a failed file action, by status. `what` is the verb phrase ("upload a.txt"). */
export function actionErrorText(e: unknown, what: string): string {
	if (!(e instanceof ApiError)) return `Could not ${what}. Please try again.`;
	const retry = e instanceof FileActionError && e.retryAfter ? ` Try again in ${e.retryAfter} second${e.retryAfter === 1 ? '' : 's'}.` : '';
	switch (e.status) {
		case 403:
			return `You do not have permission to ${what}.`;
		case 404:
			return `Could not ${what}: it no longer exists, or this project's files are not set up yet.`;
		case 409:
			return `Could not ${what}: that name is already in use, or the folder is not empty.`;
		case 413:
			return `Could not ${what}: the file is over the 25 MB limit.`;
		case 422:
			return `Could not ${what}: the request was not accepted.`;
		case 503:
			return `Files are not available right now (not set up yet, or busy).${retry || ' Please try again shortly.'}`;
		default:
			return `Could not ${what}. Please try again.`;
	}
}
