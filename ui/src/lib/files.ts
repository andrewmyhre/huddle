import type { ProjectFileEntry } from '$lib/api';

/**
 * A folder path from the URL's `?path=` made into the API's form: segments
 * joined by `/`, no leading, trailing or doubled slashes, and `.`/`..`
 * segments dropped (the API confines paths anyway; this keeps the UI's own
 * links and breadcrumb honest).
 */
export function folderPath(raw: string): string {
	return raw
		.split('/')
		.filter((s) => s !== '' && s !== '.' && s !== '..')
		.join('/');
}

/** `dir` and `name` as one path ('' dir is the root). */
export function joinPath(dir: string, name: string): string {
	return dir === '' ? name : `${dir}/${name}`;
}

/** The breadcrumb of a folder: one crumb per segment, each with the path up to it. The root is not a crumb. */
export function folderCrumbs(dir: string): { name: string; path: string }[] {
	if (dir === '') return [];
	const segments = dir.split('/');
	return segments.map((name, i) => ({ name, path: segments.slice(0, i + 1).join('/') }));
}

/** Folders first, then the rest, each keeping the API's order (sorted by name). */
export function sortEntries(entries: readonly ProjectFileEntry[]): ProjectFileEntry[] {
	return [...entries.filter((e) => e.kind === 'dir'), ...entries.filter((e) => e.kind !== 'dir')];
}

/** A byte count as people read it: 0 B, 1.5 KB, 3.2 MB (1024-based). */
export function formatSize(bytes: number): string {
	if (!Number.isFinite(bytes) || bytes < 0) return '';
	if (bytes < 1024) return `${bytes} B`;
	const units = ['KB', 'MB', 'GB'];
	let v = bytes / 1024;
	let i = 0;
	while (v >= 1024 && i < units.length - 1) {
		v /= 1024;
		i++;
	}
	return `${v < 10 ? v.toFixed(1) : Math.round(v)} ${units[i]}`;
}

/** What the viewer does with a file, decided by its name (the API's own inline list is the same set of images). */
export type ViewKind = 'image' | 'markdown' | 'html' | 'source' | 'pdf' | 'text';

const IMAGE_EXT = new Set(['png', 'jpg', 'jpeg', 'gif', 'webp', 'avif']);
const MARKDOWN_EXT = new Set(['md', 'markdown']);
/**
 * Extensions whose type the view route refuses (415: it serves every text/*
 * and the common textual application/* types as text, see
 * server.viewContentType, but not archives, executables and other binary
 * types). They stay on the <pre> source view, as a binary file would after
 * the read. SVG is here by choice, not refusal: its source is shown, not run.
 */
const SOURCE_ONLY_EXT = new Set(['zip', 'gz', 'tgz', 'tar', 'bz2', 'xz', '7z', 'rar', 'exe', 'dll', 'so', 'dylib', 'bin', 'dat', 'class', 'jar', 'wasm']);
const HTML_EXT = new Set(['html', 'htm']);

/**
 * image: drawn by <img> from the content route (the API answers inline only for
 * these types, so an SVG is never one). markdown, html and text: shown in the
 * sandboxed view frame (see `FRAME_SANDBOX`). source: tried as text and shown as
 * SOURCE (SVG, which is never run, and types the view route refuses). pdf: offered as a download.
 */
export function viewKind(name: string): ViewKind {
	const dot = name.lastIndexOf('.');
	const ext = dot < 0 ? '' : name.slice(dot + 1).toLowerCase();
	if (IMAGE_EXT.has(ext)) return 'image';
	if (MARKDOWN_EXT.has(ext)) return 'markdown';
	if (HTML_EXT.has(ext)) return 'html';
	if (ext === 'svg' || SOURCE_ONLY_EXT.has(ext)) return 'source';
	if (ext === 'pdf') return 'pdf';
	return 'text';
}

/** The most bytes the viewer loads into the page; a bigger file is offered as a download. */
export const VIEW_CAP_BYTES = 1024 * 1024;

/** How much of the start of a file is searched for a NUL byte. */
const SNIFF_BYTES = 8000;

/**
 * Text, or null when the bytes are binary: a NUL byte near the start, or
 * anything that is not valid UTF-8. A leading byte-order mark is dropped (by the decoder: ignoreBOM false).
 */
export function decodeText(bytes: Uint8Array): string | null {
	const head = bytes.length > SNIFF_BYTES ? bytes.subarray(0, SNIFF_BYTES) : bytes;
	if (head.includes(0)) return null;
	try {
		return new TextDecoder('utf-8', { fatal: true, ignoreBOM: false }).decode(bytes).replace(/^﻿/, '');
	} catch {
		return null;
	}
}

/**
 * The sandbox attribute of the view frame (IMM-2687). Scripts run and links open
 * in a new tab; `allow-same-origin` is NEVER granted, so the page has an opaque
 * origin and cannot reach the app's cookies, storage or API as the viewer. The
 * server's own CSP `sandbox` (server.ViewSandboxFlags) says the same.
 */
export const FRAME_SANDBOX = 'allow-scripts allow-popups';

/** How long the frame may take to load before the viewer offers the page in its own tab. */
export const FRAME_SLOW_MS = 15000;

/**
 * True for the kinds shown in the view frame: Markdown, HTML and text. SVG is
 * left out on purpose (its source is shown; `viewKind` calls it 'source'), as are images and PDFs.
 */
export function isFramed(kind: ViewKind): boolean {
	return kind === 'markdown' || kind === 'html' || kind === 'text';
}

/**
 * Merges a fresh listing into the one on screen by name (IMM-2563): an entry
 * that did not change is the SAME object, so nothing downstream re-renders it;
 * a changed one is replaced, a new one inserted, a gone one dropped. When
 * nothing differs the very same array comes back.
 */
export function mergeEntries(current: readonly ProjectFileEntry[], incoming: readonly ProjectFileEntry[]): readonly ProjectFileEntry[] {
	const byName = new Map(current.map((e) => [e.name, e]));
	const next = incoming.map((e) => {
		const old = byName.get(e.name);
		return old && old.kind === e.kind && old.size === e.size && old.mod_time === e.mod_time ? old : e;
	});
	return next.length === current.length && next.every((e, i) => e === current[i]) ? current : next;
}
