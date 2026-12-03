import { describe, it, expect, beforeEach, vi } from 'vitest';
import { orderSessions, sortBy, storedSessionSort, storeSessionSort, SORT_KEY_PREFIX } from './sessionSort';
import { sessionRow as row } from '$lib/testing/sessionFixtures';

const NOW = Date.parse('2026-11-28T12:00:00Z');
const ago = (h: number) => new Date(NOW - h * 3600_000).toISOString();
const ids = (rs: { id: string }[]) => rs.map((r) => r.id);

describe('sortBy', () => {
	const rows = [
		row({ id: 'i-old', title: 'beta', status: 'idle', state: 'idle', updated_at: ago(5) }),
		row({ id: 'u', title: 'Gamma', status: 'idle', state: 'idle', unread: true, updated_at: ago(4) }),
		row({ id: 'w-old', title: 'alpha', updated_at: ago(3) }),
		row({ id: 'n', title: 'Delta', state: 'waiting', waiting: true, updated_at: ago(6) }),
		row({ id: 'i-new', title: 'Epsilon', status: 'idle', state: 'idle', updated_at: ago(1) }),
		row({ id: 'w-new', title: 'zeta', updated_at: ago(2) })
	];

	it('Last update is newest first', () => {
		expect(ids(sortBy(rows, 'updated'))).toEqual(['i-new', 'w-new', 'w-old', 'u', 'i-old', 'n']);
	});

	it('Name is A to Z, ignoring case', () => {
		expect(ids(sortBy(rows, 'name'))).toEqual(['w-old', 'i-old', 'n', 'i-new', 'u', 'w-new']);
	});

	it('Auto is needs input, working, idle with unread, idle, each group newest first', () => {
		expect(ids(sortBy(rows, 'auto'))).toEqual(['n', 'w-new', 'w-old', 'u', 'i-new', 'i-old']);
	});

	it('Auto puts a failed session after the idle ones', () => {
		const f = row({ id: 'f', status: 'failed', state: 'failed', updated_at: ago(0.1) });
		expect(ids(sortBy([f, ...rows], 'auto')).at(-1)).toBe('f');
	});
});

// IMM-2918: one flat list; what needs the person first, across every organization.
describe('orderSessions', () => {
	const bolt = { id: 'o-2', slug: 'bolt', name: 'Bolt' };

	it('puts a waiting session of another organization above running and idle ones, for every sort', () => {
		const rows = [
			row({ id: 'idle', status: 'idle', state: 'idle', updated_at: ago(0.1) }),
			row({ id: 'run', updated_at: ago(0.2) }),
			row({ id: 'wait', organization: bolt, state: 'waiting', waiting: true, updated_at: ago(9) })
		];
		for (const sort of ['auto', 'updated', 'name'] as const) expect(ids(orderSessions(rows, sort))[0], sort).toBe('wait');
	});

	it('puts a running session above an idle or unread one, and starting counts as running', () => {
		const rows = [
			row({ id: 'idle', status: 'idle', state: 'idle', updated_at: ago(0.1) }),
			row({ id: 'unread', status: 'idle', state: 'idle', unread: true, updated_at: ago(0.2) }),
			row({ id: 'start', state: 'starting', updated_at: ago(8) }),
			row({ id: 'run', updated_at: ago(9) })
		];
		expect(ids(orderSessions(rows, 'updated')).slice(0, 2)).toEqual(['start', 'run']);
	});

	it('applies the chosen sort inside a tier, keeping the id as the stable tie-break', () => {
		const rows = [
			row({ id: 'b', title: 'same', updated_at: ago(1) }),
			row({ id: 'a', title: 'same', updated_at: ago(1) }),
			row({ id: 'z', title: 'Zed', organization: bolt, updated_at: ago(2) })
		];
		expect(ids(orderSessions(rows, 'updated'))).toEqual(['a', 'b', 'z']);
		expect(ids(orderSessions(rows, 'name'))).toEqual(['a', 'b', 'z']);
		expect(ids(orderSessions([...rows].reverse(), 'name'))).toEqual(['a', 'b', 'z']);
	});

	it('keeps every row it is given (the server decides what is listed), ranking failed and stopped ones after idle in auto', () => {
		const rows = [
			row({ id: 'gone', status: 'stopped', state: 'stopped', updated_at: ago(0.05) }),
			row({ id: 'f', status: 'failed', state: 'failed', updated_at: ago(0.1) }),
			row({ id: 'i', status: 'idle', state: 'idle', updated_at: ago(5) })
		];
		expect(ids(orderSessions(rows, 'auto'))).toEqual(['i', 'f', 'gone']);
	});
});

// IMM-2926: an idle session whose turn ended with background work live sorts with the working ones.
describe('orderSessions and sortBy with background tasks', () => {
	const shell = [{ id: 't1', kind: 'shell', description: 'gh pr checks --watch', started_at: ago(1) }] as const;
	const bg = (id: string, over: Record<string, unknown> = {}) =>
		row({ id, status: 'idle', state: 'idle', background_tasks: [...shell], ...over } as never);

	it('puts an idle session with a task live in the working tier, above idle and unread ones, below a waiting one', () => {
		const rows = [
			row({ id: 'idle', status: 'idle', state: 'idle', updated_at: ago(0.1) }),
			row({ id: 'unread', status: 'idle', state: 'idle', unread: true, updated_at: ago(0.2) }),
			bg('bg', { updated_at: ago(9) }),
			row({ id: 'wait', state: 'waiting', waiting: true, updated_at: ago(10) })
		];
		for (const sort of ['auto', 'updated', 'name'] as const) expect(ids(orderSessions(rows, sort)).slice(0, 2), sort).toEqual(['wait', 'bg']);
	});

	it('orders it among the working ones by the chosen sort', () => {
		const rows = [bg('bg', { updated_at: ago(5) }), row({ id: 'run-new', updated_at: ago(1) }), row({ id: 'run-old', updated_at: ago(9) })];
		expect(ids(orderSessions(rows, 'updated'))).toEqual(['run-new', 'bg', 'run-old']);
	});

	it('is in the working group of Auto, not the unread or idle one', () => {
		const rows = [row({ id: 'u', status: 'idle', state: 'idle', unread: true, updated_at: ago(0.1) }), bg('bg', { updated_at: ago(8) }), row({ id: 'run', updated_at: ago(7) })];
		expect(ids(sortBy(rows, 'auto'))).toEqual(['run', 'bg', 'u']);
	});

	it('does not move an idle session that has no task, or an empty list', () => {
		const rows = [bg('none', { background_tasks: [], updated_at: ago(0.1) }), row({ id: 'run', updated_at: ago(9) })];
		expect(ids(orderSessions(rows, 'updated'))).toEqual(['run', 'none']);
	});

	it('leaves a working session with tasks where it was, and a needs-input one first', () => {
		const rows = [
			row({ id: 'run', updated_at: ago(2), background_tasks: [...shell] } as never),
			row({ id: 'wait', state: 'waiting', waiting: true, updated_at: ago(9), background_tasks: [...shell] } as never)
		];
		expect(ids(orderSessions(rows, 'updated'))).toEqual(['wait', 'run']);
	});
});

describe('the remembered sort', () => {
	beforeEach(() => localStorage.clear());

	it('is kept per viewer', () => {
		storeSessionSort('u-1', 'name');
		storeSessionSort('u-2', 'updated');
		expect(storedSessionSort('u-1')).toBe('name');
		expect(storedSessionSort('u-2')).toBe('updated');
		expect(storedSessionSort('u-3')).toBeNull();
		expect(localStorage.getItem(SORT_KEY_PREFIX + 'u-1')).toBe('name');
	});

	it('ignores a stored value it does not know, a missing viewer and a blocked store', () => {
		localStorage.setItem(SORT_KEY_PREFIX + 'u-1', 'bogus');
		expect(storedSessionSort('u-1')).toBeNull();
		expect(storedSessionSort(null)).toBeNull();
		storeSessionSort(null, 'name');
		expect(localStorage.length).toBe(1);
		vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		expect(storedSessionSort('u-1')).toBeNull();
		expect(() => storeSessionSort('u-1', 'name')).not.toThrow();
		vi.restoreAllMocks();
	});
});
