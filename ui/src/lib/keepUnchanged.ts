/**
 * Rows that did not change keep their object (IMM-2823). The thread is derived again from every event held each time
 * events arrive, so every row comes back as a new object; a keyed `{#each}` then re-runs every row's effects (each
 * formats its time, reads its fields), which made one arrival cost O(rows held) in DOM work. A row equal in value to
 * the one shown under its key is handed back as that same object, so only new and changed rows are touched.
 *
 * `shown` is the previous call's rows by key and is replaced with this call's.
 */
export function keepUnchanged<T extends { key: string }>(shown: Map<string, T>, next: T[]): T[] {
	const out = next.map((x) => {
		const was = shown.get(x.key);
		return was !== undefined && same(was, x, 0) ? was : x;
	});
	shown.clear();
	for (const x of out) shown.set(x.key, x);
	return out;
}

/** Deeper than this counts as changed, which only costs a re-render. */
const MAX_DEPTH = 8;

/** Equal in value: the same primitives, arrays of equal items, plain objects with the same keys and equal values. */
export function same(a: unknown, b: unknown, depth: number): boolean {
	if (a === b) return true;
	if (typeof a !== 'object' || typeof b !== 'object' || a === null || b === null || depth >= MAX_DEPTH) return false;
	if (Array.isArray(a) !== Array.isArray(b)) return false;
	if (Array.isArray(a)) {
		const bb = b as unknown[];
		if (a.length !== bb.length) return false;
		for (let i = 0; i < a.length; i++) if (!same(a[i], bb[i], depth + 1)) return false;
		return true;
	}
	if (Object.getPrototypeOf(a) !== Object.getPrototypeOf(b)) return false;
	const ka = Object.keys(a);
	if (ka.length !== Object.keys(b).length) return false;
	for (const k of ka) {
		if (!Object.prototype.hasOwnProperty.call(b, k)) return false;
		if (!same((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k], depth + 1)) return false;
	}
	return true;
}
