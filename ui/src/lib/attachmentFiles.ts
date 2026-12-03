import { destinationPath } from '$lib/filesManage';
import type { ProjectFileEntry } from '$lib/api';

/**
 * A message's project-file attachments for the log's menu (IMM-2434). The
 * message keeps the path the file had when it was sent and never changes
 * (docs/sessions.md); what the file is now is read from the project's
 * files when the log renders, see attachmentState.
 */
export type ProjectAttachment = {
	path: string;
	name: string;
	size?: number;
	mediaType?: string;
	/** The picture's width and height in pixels as drawn, recorded when the message was accepted (IMM-2852); absent for an old message or a file whose header did not read. */
	width?: number;
	height?: number;
};

/** What a log row draws for an attachment (IMM-2848): the image itself, or a chip with an icon for the kind. */
export type AttachmentKind = 'image' | 'pdf' | 'archive' | 'text' | 'other';

/** The image types the files route answers inline (the API's inlineMediaTypes); an SVG is not one, it would run script. */
const INLINE_IMAGE_EXT = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'avif']);
const INLINE_IMAGE_TYPES = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp', 'image/avif']);
const ARCHIVE_EXT = new Set(['zip', 'tar', 'gz', 'tgz', 'bz2', 'xz', 'zst', '7z', 'rar']);
const TEXT_EXT = new Set([
	'txt', 'md', 'markdown', 'json', 'yaml', 'yml', 'toml', 'csv', 'log', 'xml', 'html', 'css', 'svg', 'sql', 'sh',
	'go', 'ts', 'js', 'jsx', 'tsx', 'py', 'rb', 'rs', 'java', 'c', 'h', 'cpp', 'svelte'
]);

/** The kind of an attachment, from its media type when it has one and its name's extension otherwise. */
export function attachmentKind(name: string, mediaType?: string): AttachmentKind {
	const type = (mediaType ?? '').split(';')[0].trim().toLowerCase();
	const dot = name.lastIndexOf('.');
	const ext = dot < 0 ? '' : name.slice(dot + 1).toLowerCase();
	const untyped = type === '' || type === 'application/octet-stream';
	if (INLINE_IMAGE_TYPES.has(type) || (untyped && INLINE_IMAGE_EXT.has(ext))) return 'image';
	if (type === 'application/pdf' || ext === 'pdf') return 'pdf';
	if (/^application\/(zip|gzip|x-tar|x-7z-compressed|x-xz|x-bzip2|zstd|vnd\.rar|x-rar-compressed)$/.test(type) || ARCHIVE_EXT.has(ext)) return 'archive';
	if (type.startsWith('text/') || type === 'application/json' || TEXT_EXT.has(ext)) return 'text';
	return 'other';
}

/** The most a recorded side may be and still be believed: PNG and JPEG sides are 16 bits or less in practice, and the CSS needs two finite positive numbers. */
const MAX_SIDE = 1_000_000;

/** The recorded size when both sides are positive whole numbers, else none (the thread then draws its fixed box). */
export function recordedSize(w: unknown, h: unknown): { width: number; height: number } | undefined {
	if (typeof w !== 'number' || typeof h !== 'number') return undefined;
	if (!Number.isInteger(w) || !Number.isInteger(h) || w < 1 || h < 1 || w > MAX_SIDE || h > MAX_SIDE) return undefined;
	return { width: w, height: h };
}

function detail(a: unknown): Pick<ProjectAttachment, 'size' | 'mediaType' | 'width' | 'height'> {
	const size = (a as { size_bytes?: unknown }).size_bytes;
	const type = (a as { media_type?: unknown }).media_type;
	return {
		...(typeof size === 'number' && size >= 0 ? { size } : {}),
		...(typeof type === 'string' && type !== '' ? { mediaType: type } : {}),
		...recordedSize((a as { width?: unknown }).width, (a as { height?: unknown }).height)
	};
}

/** Types the thumbnail route makes a thumbnail of (the API's thumbMedia); AVIF and SVG are not, so they are drawn from the original. */
const THUMB_TYPES = new Set(['image/png', 'image/jpeg', 'image/gif', 'image/webp']);
const THUMB_EXT = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp']);

/** Whether the thread should ask the thumbnail route for this attachment (an image kind the server can decode). */
export function thumbnailable(name: string, mediaType?: string): boolean {
	const type = (mediaType ?? '').split(';')[0].trim().toLowerCase();
	const dot = name.lastIndexOf('.');
	const ext = dot < 0 ? '' : name.slice(dot + 1).toLowerCase();
	const untyped = type === '' || type === 'application/octet-stream';
	return THUMB_TYPES.has(type) || (untyped && THUMB_EXT.has(ext));
}

/** The attachments of a stored message that came from the project's files (they carry `project_path`), in order. */
export function projectAttachments(message: unknown): ProjectAttachment[] {
	return messageAttachments(message).filter((a) => a.path !== '');
}

/**
 * Every attachment of a stored message, in order (IMM-2848): a project file has its `path`; one fetched by URL has
 * `path` '' (the message keeps no bytes to show, so the log draws it as a chip with no link or menu).
 */
export function messageAttachments(message: unknown): ProjectAttachment[] {
	const list = (message as { attachments?: unknown } | null | undefined)?.attachments;
	if (!Array.isArray(list)) return [];
	const out: ProjectAttachment[] = [];
	for (const a of list) {
		if (a === null || typeof a !== 'object') continue;
		const given = (a as { name?: unknown }).name;
		const p = (a as { project_path?: unknown }).project_path;
		const path = typeof p === 'string' ? p : '';
		const url = (a as { url?: unknown }).url;
		const fallback = path !== '' ? baseName(path) : typeof url === 'string' ? baseName(url) : '';
		out.push({ path, name: typeof given === 'string' && given !== '' ? given : fallback || 'attachment', ...detail(a) });
	}
	return out;
}

/** The folder part of a path ('' for the project's root). */
export function folderOf(path: string): string {
	const i = path.lastIndexOf('/');
	return i < 0 ? '' : path.slice(0, i);
}

/** The last segment of a path. */
export function baseName(path: string): string {
	return path.slice(path.lastIndexOf('/') + 1);
}

/**
 * What the file is now: present (a regular file of that name is in its
 * folder), folder (the name is a folder: only Open folder applies), missing (the folder or the file is not there:
 * moved or deleted, the log cannot tell which), or unknown (the
 * files could not be read: not permitted, not set up, or an error; the log
 * then offers only what needs no answer from the files).
 */
export type AttachmentState = 'checking' | 'present' | 'folder' | 'missing' | 'unknown';

/** The state from a folder's listing, or from why it could not be listed (the HTTP status, 0 for no response). */
export function attachmentState(path: string, listing: { entries: readonly ProjectFileEntry[] } | { status: number }): AttachmentState {
	if ('status' in listing) return listing.status === 404 ? 'missing' : 'unknown';
	const name = baseName(path);
	const here = listing.entries.find((e) => e.name === name);
	if (here?.kind === 'file') return 'present';
	return here?.kind === 'dir' ? 'folder' : 'missing';
}

/**
 * The destination a person typed for Move, or why it cannot be one: the Files
 * tab's own rules (destinationPath: no leading, trailing or doubled slash, no
 * . or .. part, refused rather than tidied), and it must differ from where the
 * file is.
 */
export function moveTarget(typed: string, from: string): { path: string } | { error: string } {
	const to = destinationPath(typed);
	if ('error' in to) return to;
	if (to.path === from) return { error: 'That is where the file already is.' };
	return to;
}
