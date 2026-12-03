import { describe, expect, it } from 'vitest';
import { filesOfDrop } from './dropFiles';

const f = (name: string, size = 3, type = 'text/plain') => {
	const x = new File(['x'], name, { type });
	Object.defineProperty(x, 'size', { value: size });
	return x;
};
const item = (file: File | null, dir = false, kind = 'file') => ({ kind, getAsFile: () => file, webkitGetAsEntry: () => ({ isDirectory: dir }) });

describe('filesOfDrop', () => {
	it('splits folders from files by webkitGetAsEntry and skips non-file items', () => {
		const a = f('a.txt');
		const r = filesOfDrop({ items: [item(a), item(f('dir', 0, ''), true), item(f('str.txt'), false, 'string')], files: [] } as unknown as DataTransfer);
		expect(r.files).toEqual([a]);
		expect(r.folders).toBe(1);
	});

	it('without an items API a size-0, type-less, extensionless file is a folder', () => {
		const a = f('a.txt');
		const r = filesOfDrop({ files: [a, f('dir', 0, ''), f('empty.txt', 0, 'text/plain'), f('LICENSE', 0, 'text/plain')] } as unknown as DataTransfer);
		expect(r.files.map((x) => x.name)).toEqual(['a.txt', 'empty.txt', 'LICENSE']);
		expect(r.folders).toBe(1);
		expect(filesOfDrop({ files: [f('noext', 0, ''), f('dot.', 0, '')] } as unknown as DataTransfer).folders).toBe(1);
	});

	it('is empty for no drop', () => {
		expect(filesOfDrop(null)).toEqual({ files: [], folders: 0 });
	});
});
