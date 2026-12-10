/**
 * A parallel branch's path as the run read has it (IMM-3165), in plain words (IMM-3181). The path is the split's
 * execution number and the link's place, `/`-separated from the outside in: `9.0` is the first branch of the split
 * that was the tenth execution; `4.1/9.0` is that, inside the second branch of the fifth. The root branch is empty.
 *
 *   9.0      Branch 1 (split 10)
 *   4.1/9.0  Branch 1 (split 10) in branch 2 (split 5)
 *
 * A path this does not understand comes back as it was.
 */
export function branchName(path: string): string {
	if (path === '') return '';
	const parts = path.split('/');
	const named: string[] = [];
	for (const p of parts) {
		const m = /^(\d+)\.(\d+)$/.exec(p);
		if (!m) return path;
		named.push(`${Number(m[2]) + 1} (split ${Number(m[1]) + 1})`);
	}
	return named.reverse().map((n, i) => (i === 0 ? `Branch ${n}` : `branch ${n}`)).join(' in ');
}
