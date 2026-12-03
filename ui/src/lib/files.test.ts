import { describe, expect, it } from 'vitest';
import { FRAME_SANDBOX, FRAME_SLOW_MS, decodeText, folderCrumbs, folderPath, formatSize, isFramed, joinPath, sortEntries, viewKind } from './files';
import type { ProjectFileEntry } from '$lib/api';

const e = (name: string, kind: ProjectFileEntry['kind']): ProjectFileEntry => ({ name, kind, size: 0, mod_time: '2026-11-19T00:00:00Z' });

describe('folderPath', () => {
	it('drops empty, dot and dot-dot segments', () => {
		expect(folderPath('')).toBe('');
		expect(folderPath('/a//b/')).toBe('a/b');
		expect(folderPath('a/./b/../c')).toBe('a/b/c');
		expect(folderPath('..')).toBe('');
	});
});

describe('joinPath and folderCrumbs', () => {
	it('joins at the root and below', () => {
		expect(joinPath('', 'x')).toBe('x');
		expect(joinPath('a/b', 'x')).toBe('a/b/x');
	});
	it('makes one crumb per segment with the path up to it', () => {
		expect(folderCrumbs('')).toEqual([]);
		expect(folderCrumbs('a/b')).toEqual([
			{ name: 'a', path: 'a' },
			{ name: 'b', path: 'a/b' }
		]);
	});
});

describe('sortEntries', () => {
	it('puts folders first, keeping the order within each group', () => {
		expect(sortEntries([e('a.txt', 'file'), e('z', 'dir'), e('b', 'dir'), e('c.txt', 'file')]).map((x) => x.name)).toEqual(['z', 'b', 'a.txt', 'c.txt']);
	});
});

describe('formatSize', () => {
	it('reads in B, KB, MB, GB', () => {
		expect(formatSize(0)).toBe('0 B');
		expect(formatSize(1023)).toBe('1023 B');
		expect(formatSize(1536)).toBe('1.5 KB');
		expect(formatSize(20 * 1024)).toBe('20 KB');
		expect(formatSize(3.2 * 1024 * 1024)).toBe('3.2 MB');
		expect(formatSize(5 * 1024 ** 4)).toBe('5120 GB');
		expect(formatSize(-1)).toBe('');
		expect(formatSize(NaN)).toBe('');
	});
});

describe('viewKind', () => {
	it.each([
		['a.png', 'image'], ['A.JPG', 'image'], ['a.jpeg', 'image'], ['a.gif', 'image'], ['a.webp', 'image'], ['a.avif', 'image'],
		['README.md', 'markdown'], ['x.markdown', 'markdown'], ['p.PDF', 'pdf'],
		['a.svg', 'source'], ['a.zip', 'source'], ['a.WASM', 'source'], ['d.xml', 'text'], ['t.csv', 'text'], ['c.yaml', 'text'], ['x.weird', 'text'], ['a.json', 'text'], ['a.html', 'html'], ['a.HTM', 'html'], ['a.xhtml', 'text'], ['noext', 'text'], ['.png', 'image'], ['png', 'text'], ['a.txt', 'text']
	] as const)('%s is %s', (name, kind) => {
		expect(viewKind(name)).toBe(kind);
	});
});

describe('decodeText', () => {
	const u = (...n: number[]) => new Uint8Array(n);
	it('decodes UTF-8 and drops a byte-order mark', () => {
		expect(decodeText(new TextEncoder().encode('héllo ✓'))).toBe('héllo ✓');
		expect(decodeText(u(0xef, 0xbb, 0xbf, 0x61))).toBe('a');
		expect(decodeText(u())).toBe('');
	});
	it('is null for a NUL in the first 8000 bytes, but not after', () => {
		expect(decodeText(u(0x61, 0, 0x62))).toBeNull();
		const late = new Uint8Array(8001).fill(65);
		late[8000] = 0;
		expect(decodeText(late)).not.toBeNull();
		const early = new Uint8Array(8001).fill(65);
		early[7999] = 0;
		expect(decodeText(early)).toBeNull();
	});
	it('is null for invalid UTF-8', () => {
		expect(decodeText(u(0xff, 0xfe))).toBeNull();
	});
});

describe('the view frame', () => {
	it('pins the sandbox literal: scripts and popups, never same-origin', () => {
		expect(FRAME_SANDBOX).toBe('allow-scripts allow-popups');
		expect(FRAME_SANDBOX.split(' ')).not.toContain('allow-same-origin');
		expect(FRAME_SLOW_MS).toBe(15000);
	});

	it.each([
		['markdown', true], ['html', true], ['text', true], ['source', false], ['image', false], ['pdf', false]
	] as const)('isFramed(%s) is %s', (kind, framed) => {
		expect(isFramed(kind)).toBe(framed);
	});
});
