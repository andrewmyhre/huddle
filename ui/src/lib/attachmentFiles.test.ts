import { describe, expect, it } from 'vitest';
import { attachmentKind, baseName, attachmentState, folderOf, messageAttachments, moveTarget, projectAttachments, thumbnailable } from './attachmentFiles';
import type { ProjectFileEntry } from '$lib/api';

// The pure parts of the log's attachment menu (IMM-2434).

const e = (name: string, kind: ProjectFileEntry['kind'] = 'file'): ProjectFileEntry => ({ name, kind, size: 1, mod_time: '2026-11-19T00:00:00Z' });

describe('projectAttachments', () => {
	it('keeps only attachments with a project_path, named by their name or the last segment', () => {
		const m = {
			attachments: [
				{ url: 'https://x/y.png', name: 'y.png' },
				{ project_path: 'chat_attachments/u1/a.txt', name: 'A.txt' },
				{ project_path: 'b/c.md', name: '' },
				{ project_path: '' }
			]
		};
		expect(projectAttachments(m)).toEqual([
			{ path: 'chat_attachments/u1/a.txt', name: 'A.txt' },
			{ path: 'b/c.md', name: 'c.md' }
		]);
	});
	it('is empty for no attachments, a non-list and non-messages', () => {
		expect(projectAttachments({})).toEqual([]);
		expect(projectAttachments({ attachments: 'x' })).toEqual([]);
		expect(projectAttachments(null)).toEqual([]);
		expect(projectAttachments(undefined)).toEqual([]);
	});
});

describe('paths', () => {
	it('splits a path into folder and name', () => {
		expect(folderOf('a/b/c.txt')).toBe('a/b');
		expect(folderOf('c.txt')).toBe('');
		expect(baseName('a/b/c.txt')).toBe('c.txt');
		expect(baseName('c.txt')).toBe('c.txt');
	});
});

describe('attachmentState', () => {
	it('is present for a regular file of that name', () => {
		expect(attachmentState('d/a.txt', { entries: [e('b.txt'), e('a.txt')] })).toBe('present');
	});
	it('is folder when the name is a folder, missing when absent or a link', () => {
		expect(attachmentState('d/a.txt', { entries: [e('b.txt')] })).toBe('missing');
		expect(attachmentState('d/a.txt', { entries: [e('a.txt', 'dir')] })).toBe('folder');
		expect(attachmentState('d/a.txt', { entries: [e('a.txt', 'symlink')] })).toBe('missing');
		expect(attachmentState('d/a.txt', { entries: [] })).toBe('missing');
	});
	it('is missing for an unlisted folder (404) and unknown for any other failure', () => {
		expect(attachmentState('d/a.txt', { status: 404 })).toBe('missing');
		for (const status of [0, 403, 500, 503]) expect(attachmentState('d/a.txt', { status })).toBe('unknown');
	});
});

describe('moveTarget', () => {
	it('takes a clean path as typed, trimmed', () => {
		expect(moveTarget('  docs/new.txt ', 'a.txt')).toEqual({ path: 'docs/new.txt' });
	});
	it('refuses, rather than tidies, what is not a clean path, and no change', () => {
		for (const bad of ['', '   ', '/', '/docs/new.txt', 'docs/', 'docs//new.txt', 'a/../b', './b', 'a\\b']) expect('error' in moveTarget(bad, 'a.txt'), bad).toBe(true);
		expect(moveTarget('d/a.txt', 'd/a.txt')).toEqual({ error: 'That is where the file already is.' });
	});
});

describe('attachmentKind (IMM-2848)', () => {
	it.each([
		['a.png', 'image/png', 'image'],
		['a.bin', 'image/webp', 'image'],
		['A.JPG', undefined, 'image'],
		['a.png', 'application/octet-stream', 'image'],
		['a.png', 'text/plain', 'text'],
		['logo.svg', 'image/svg+xml', 'text'],
		['logo.svg', undefined, 'text'],
		['a.pdf', undefined, 'pdf'],
		['x', 'application/pdf', 'pdf'],
		['a.tar.gz', undefined, 'archive'],
		['x', 'application/zip', 'archive'],
		['main.go', undefined, 'text'],
		['x', 'text/csv; charset=utf-8', 'text'],
		['x', 'application/json', 'text'],
		['a.docx', 'application/vnd.openxmlformats', 'other'],
		['noext', undefined, 'other']
	])('%s (%s) is %s', (name, type, kind) => {
		expect(attachmentKind(name, type)).toBe(kind);
	});
});

describe('messageAttachments (IMM-2848)', () => {
	it('keeps every attachment in order, with its size and type, a URL one having no path', () => {
		const m = {
			attachments: [
				{ url: 'https://x/y/z.png', name: '', media_type: 'image/png', size_bytes: 5 },
				{ project_path: 'a/b.txt', name: 'B', media_type: 'text/plain', size_bytes: 0 },
				null,
				{ size_bytes: -1, media_type: '' }
			]
		};
		expect(messageAttachments(m)).toEqual([
			{ path: '', name: 'z.png', size: 5, mediaType: 'image/png' },
			{ path: 'a/b.txt', name: 'B', size: 0, mediaType: 'text/plain' },
			{ path: '', name: 'attachment' }
		]);
	});
	it('is empty for a message without a list', () => {
		expect(messageAttachments({})).toEqual([]);
		expect(messageAttachments(null)).toEqual([]);
	});
});

describe('recorded image sizes and thumbnails (IMM-2852)', () => {
	it('reads width and height from a stored attachment, only when both are whole positive numbers', () => {
		const one = (extra: object) => messageAttachments({ attachments: [{ project_path: 'a/b.png', name: 'b.png', ...extra }] })[0];
		expect(one({ width: 1080, height: 1920 })).toMatchObject({ width: 1080, height: 1920 });
		for (const bad of [{}, { width: 5 }, { width: 0, height: 5 }, { width: 5.5, height: 5 }, { width: '5', height: 5 }, { width: -1, height: 5 }, { width: 5, height: 2_000_000 }]) {
			const a = one(bad);
			expect(a.width, JSON.stringify(bad)).toBeUndefined();
			expect(a.height, JSON.stringify(bad)).toBeUndefined();
		}
	});

	it('asks for a thumbnail of the four types the server decodes, by type or by extension when untyped, and of no other', () => {
		for (const [name, type] of [['a.bin', 'image/png'], ['a.bin', 'image/jpeg'], ['a.bin', 'image/gif'], ['a.bin', 'image/webp'], ['x.PNG', undefined], ['x.jpeg', ''], ['x.webp', 'application/octet-stream']] as const) {
			expect(thumbnailable(name, type), `${name} ${type}`).toBe(true);
		}
		for (const [name, type] of [['a.png', 'image/avif'], ['a.avif', undefined], ['a.svg', 'image/svg+xml'], ['a.svg', undefined], ['a.pdf', 'application/pdf'], ['a.png', 'text/plain'], ['noext', undefined]] as const) {
			expect(thumbnailable(name, type), `${name} ${type}`).toBe(false);
		}
	});
});
