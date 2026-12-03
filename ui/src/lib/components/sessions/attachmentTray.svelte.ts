import { problemText, type Problem } from '$lib/api';
import { FileActionError, deleteProjectEntry, uploadProjectFile } from '$lib/filesManage';

/**
 * The pending attachments of one composer (IMM-2433). A file is uploaded the moment it is picked or dropped, to
 * `chat_attachments/<uuid>/<original name>` in the session's project (docs/sessions.md, IMM-2432), and the
 * message then names it by `project_path`. One folder per upload, named by a fresh uuid, so two uploads never
 * collide and the POST (which never overwrites) never answers 409.
 */

export const ATTACHMENT_DIR = 'chat_attachments';
/** The server's caps on a message's attachments (docs/sessions.md, Caps). */
export const MAX_FILE_BYTES = 20 * 1024 * 1024;
export const MAX_MESSAGE_BYTES = 32 * 1024 * 1024;
export const MAX_FILES = 20;
const MAX_NAME_BYTES = 255;

export type Pending = {
	id: string;
	file: File;
	/** The name the agent sees. */
	name: string;
	size: number;
	/** An object URL of the image, else null. Revoked when the item goes. */
	preview: string | null;
	/** Where the upload goes, and what the message names. */
	path: string;
	status: 'uploading' | 'done' | 'error';
	error: string | null;
};

export type TrayDeps = {
	fetch?: typeof globalThis.fetch;
	uuid?: () => string;
	createObjectURL?: (f: File) => string;
	revokeObjectURL?: (u: string) => void;
};

/** Mebibytes rounded UP to a tenth, so a file just over a cap never reads as equal to it. */
const mib = (b: number) => `${Math.ceil((b / 1048576) * 10) / 10} MiB`;

/** A file name the server accepts as a path segment: no slash, backslash or control character; never empty. */
export function safeName(raw: string): string {
	// eslint-disable-next-line no-control-regex
	const n = raw.replace(/[\\/\u0000-\u001f\u007f]/g, '_').trim();
	return n === '' || n === '.' || n === '..' ? 'file' : n;
}

/** Why a failed upload failed, in words a person can act on. */
export function uploadFailure(status: number, problem?: Problem): string {
	if (status === 503) return 'File storage is not available right now. Please try again in a moment.';
	if (status === 413) return 'That file is too large to upload.';
	if (status === 403) return 'You do not have permission to upload files to this project.';
	if (status === 408) return 'The upload stalled. Please try again.';
	const text = problemText(problem);
	return text !== '' ? text : 'The upload failed. Please try again.';
}

export class AttachmentTray {
	items: Pending[] = $state([]);
	/** Why files were not added (over a cap), until the next add or clear. */
	notice: string | null = $state(null);

	private readonly deps: Required<TrayDeps>;
	private destroyed = false;
	private readonly aborts = new Map<string, AbortController>();

	constructor(
		private readonly projectID: string,
		deps: TrayDeps = {}
	) {
		this.deps = {
			fetch: deps.fetch ?? ((...a) => globalThis.fetch(...a)),
			uuid: deps.uuid ?? (() => crypto.randomUUID()),
			createObjectURL: deps.createObjectURL ?? ((f) => URL.createObjectURL(f)),
			revokeObjectURL: deps.revokeObjectURL ?? ((u) => URL.revokeObjectURL(u))
		};
	}

	uploading = $derived(this.items.filter((i) => i.status === 'uploading').length);
	failed = $derived(this.items.filter((i) => i.status === 'error').length);
	/** Send waits while any file is still going up or has failed (remove or retry it first). */
	busy = $derived(this.uploading > 0 || this.failed > 0);
	totalBytes = $derived(this.items.reduce((n, i) => n + i.size, 0));
	/** Why Send is held back, or null. */
	hold = $derived(
		this.uploading > 0
			? `Waiting for ${this.uploading} ${this.uploading === 1 ? 'upload' : 'uploads'} to finish.`
			: this.failed > 0
				? 'Retry or remove the file that did not upload.'
				: null
	);

	/** The attachments to send: the uploaded files, by project path. */
	body(): { project_path: string }[] {
		return this.items.filter((i) => i.status === 'done').map((i) => ({ project_path: i.path }));
	}

	/** Takes files (picked or dropped) and starts uploading each. Files over a cap are refused with a notice; `folders` dropped ones are noted. */
	add(files: Iterable<File>, folders = 0) {
		if (this.destroyed) return;
		const refused: string[] = [];
		if (folders > 0) refused.push('Folders cannot be attached; drop files.');
		let total = this.totalBytes;
		for (const file of files) {
			const name = safeName(file.name);
			if (file.size === 0) {
				refused.push(`"${name}" is empty, and the server does not take empty files.`);
			} else if (new TextEncoder().encode(name).length > MAX_NAME_BYTES) {
				refused.push(`"${name.slice(0, 40)}…" has a name over ${MAX_NAME_BYTES} bytes.`);
			} else if (file.size > MAX_FILE_BYTES) {
				refused.push(`"${name}" is ${mib(file.size)}, over the ${mib(MAX_FILE_BYTES)} limit for one file.`);
			} else if (this.items.length >= MAX_FILES) {
				refused.push(`"${name}" was not added: a message takes at most ${MAX_FILES} files.`);
			} else if (total + file.size > MAX_MESSAGE_BYTES) {
				refused.push(`"${name}" was not added: a message takes at most ${mib(MAX_MESSAGE_BYTES)} of files in all.`);
			} else {
				total += file.size;
				const item: Pending = {
					id: this.deps.uuid(),
					file,
					name,
					size: file.size,
					preview: file.type.startsWith('image/') ? this.deps.createObjectURL(file) : null,
					path: '',
					status: 'uploading',
					error: null
				};
				item.path = `${ATTACHMENT_DIR}/${item.id}/${name}`;
				this.items.push(item);
				void this.upload(item.id);
			}
		}
		this.notice = refused.length > 0 ? refused.join(' ') : null;
	}

	/** Tries a failed upload again, into a new folder. */
	retry(id: string) {
		const item = this.items.find((i) => i.id === id);
		if (!item || item.status !== 'error') return;
		item.path = `${ATTACHMENT_DIR}/${this.deps.uuid()}/${item.name}`;
		item.status = 'uploading';
		item.error = null;
		void this.upload(id);
	}

	private async upload(id: string) {
		const item = this.items.find((i) => i.id === id);
		if (!item) return;
		const path = item.path;
		const ctl = new AbortController();
		this.aborts.set(id, ctl);
		try {
			await uploadProjectFile(this.projectID, path, item.file, { parents: true, fetch: this.deps.fetch, signal: ctl.signal });
			const cur = this.items.find((i) => i.id === id);
			if (!cur) {
				// Removed meanwhile (or destroyed): a file that landed anyway is cleaned up.
				void this.dropStaged(path);
				return;
			}
			cur.status = 'done';
		} catch (e) {
			const cur = this.items.find((i) => i.id === id);
			if (!cur) {
				// Aborted by remove or destroy. The broker may have stored it before the cut: best effort, a 404 is fine.
				void this.dropStaged(path);
				return;
			}
			cur.status = 'error';
			cur.error =
				e instanceof FileActionError
					? uploadFailure(e.status, e.problem)
					: 'The upload failed. Check your connection and try again.';
		} finally {
			if (this.aborts.get(id) === ctl) this.aborts.delete(id);
		}
	}

	/**
	 * Takes a pending file out of the message. Its staged copy is deleted too, best effort: nothing else names it,
	 * and left behind it would sit in the project's files unseen. (A file that was sent is never deleted: the log
	 * links to it. That is why sending uses clear(), not remove().)
	 */
	remove(id: string) {
		const i = this.items.findIndex((x) => x.id === id);
		if (i < 0) return;
		const [item] = this.items.splice(i, 1);
		// A file still going up is cut off; if the broker stored it before the cut, upload() deletes the folder when it settles.
		this.aborts.get(id)?.abort();
		this.revoke(item);
		if (item.status === 'done') void this.dropStaged(item.path);
		if (this.items.length === 0) this.notice = null;
	}

	/** Drops every pending file and its staged copy (the draft was abandoned). */
	discard() {
		for (const i of [...this.items]) this.remove(i.id);
		this.notice = null;
	}

	/** Empties the tray after a send: the files now belong to the message, so nothing is deleted. */
	clear() {
		for (const i of this.items) this.revoke(i);
		this.items = [];
		this.notice = null;
	}

	/** The screen is gone: previews are released, staged files stay. */
	destroy() {
		this.destroyed = true;
		for (const c of this.aborts.values()) c.abort();
		this.aborts.clear();
		this.clear();
	}

	private revoke(i: Pending) {
		if (i.preview) this.deps.revokeObjectURL(i.preview);
		i.preview = null;
	}

	private async dropStaged(path: string) {
		const dir = path.slice(0, path.lastIndexOf('/'));
		try {
			await deleteProjectEntry(this.projectID, dir, true, { fetch: this.deps.fetch });
		} catch {
			// Best effort: the user may not hold ProjectFiles: Delete.
		}
	}
}
