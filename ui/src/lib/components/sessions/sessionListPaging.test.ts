import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError, listSessionPage, listProjectProviders, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn()
	};
});

const pageMock = listSessionPage as ReturnType<typeof vi.fn>;
const providersMock = listProjectProviders as ReturnType<typeof vi.fn>;

function conv(id: string, status = 'idle'): Session {
	return { id, title: id, status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}

/** A promise the test resolves by hand, to order responses. */
function deferred<T>() {
	let resolve!: (v: T) => void;
	let reject!: (e: unknown) => void;
	const promise = new Promise<T>((res, rej) => ((resolve = res), (reject = rej)));
	return { promise, resolve, reject };
}

beforeEach(() => {
	pageMock.mockReset();
	providersMock.mockReset();
	providersMock.mockResolvedValue({ providers: [], default: null });
});

describe('saved session list paging and filter (IMM-2406)', () => {
	it('asks for a page of 50 with no status and no cursor first', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')] });
		const ctrl = new SessionController('p');
		await ctrl.load();
		expect(pageMock).toHaveBeenCalledWith(undefined, 'p', { limit: 50, status: undefined });
		expect(ctrl.saved.map((c) => c.id)).toEqual(['a']);
		expect(ctrl.nextCursor).toBeNull();
	});

	it('loadMore appends the next page, passing the cursor and the current status', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		const ctrl = new SessionController('p');
		await ctrl.load();
		expect(ctrl.nextCursor).toBe('c1');

		pageMock.mockResolvedValueOnce({ sessions: [conv('b')] });
		await ctrl.loadMore();
		expect(pageMock).toHaveBeenLastCalledWith(undefined, 'p', { limit: 50, status: undefined, cursor: 'c1' });
		expect(ctrl.saved.map((c) => c.id)).toEqual(['a', 'b']);
		expect(ctrl.nextCursor).toBeNull();
	});

	it('loadMore does nothing when the list is complete', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')] });
		const ctrl = new SessionController('p');
		await ctrl.load();
		await ctrl.loadMore();
		expect(pageMock).toHaveBeenCalledTimes(1);
	});

	it('a second loadMore while one is in flight is ignored', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		const ctrl = new SessionController('p');
		await ctrl.load();
		const next = deferred<{ sessions: Session[] }>();
		pageMock.mockReturnValueOnce(next.promise);
		const first = ctrl.loadMore();
		await ctrl.loadMore();
		expect(pageMock).toHaveBeenCalledTimes(2);
		next.resolve({ sessions: [conv('b')] });
		await first;
		expect(ctrl.saved.map((c) => c.id)).toEqual(['a', 'b']);
	});

	it('changing the status filter restarts from the first page with that status', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		const ctrl = new SessionController('p');
		await ctrl.load();

		pageMock.mockResolvedValueOnce({ sessions: [conv('f1', 'failed')] });
		await ctrl.setStatusFilter('failed');
		expect(pageMock).toHaveBeenLastCalledWith(undefined, 'p', { limit: 50, status: 'failed' });
		expect(ctrl.statusFilter).toBe('failed');
		expect(ctrl.saved.map((c) => c.id)).toEqual(['f1']);
		expect(ctrl.nextCursor).toBeNull();
	});

	it('choosing the status already shown does not refetch', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [] });
		const ctrl = new SessionController('p');
		await ctrl.load();
		await ctrl.setStatusFilter('');
		expect(pageMock).toHaveBeenCalledTimes(1);
	});

	it('a page answered for an earlier filter does not replace the list of the later one', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [] });
		const ctrl = new SessionController('p');
		await ctrl.load();

		const slow = deferred<{ sessions: Session[] }>();
		pageMock.mockReturnValueOnce(slow.promise);
		pageMock.mockResolvedValueOnce({ sessions: [conv('r1', 'running')] });
		const stale = ctrl.setStatusFilter('idle');
		await ctrl.setStatusFilter('running');
		slow.resolve({ sessions: [conv('i1', 'idle')] });
		await stale;
		expect(ctrl.statusFilter).toBe('running');
		expect(ctrl.saved.map((c) => c.id)).toEqual(['r1']);
	});

	it('a reload while a page is loading drops that page and does not leave Load more stuck', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		const ctrl = new SessionController('p');
		await ctrl.load();
		const more = deferred<{ sessions: Session[] }>();
		pageMock.mockReturnValueOnce(more.promise);
		const pending = ctrl.loadMore();
		expect(ctrl.loadingMore).toBe(true);
		pageMock.mockResolvedValueOnce({ sessions: [conv('r')] });
		await ctrl.loadSaved();
		expect(ctrl.loadingMore).toBe(false);
		more.resolve({ sessions: [conv('b')] });
		await pending;
		expect(ctrl.saved.map((c) => c.id)).toEqual(['r']);
		expect(ctrl.loadingMore).toBe(false);
	});

	it('a failed loadMore keeps the rows and the cursor, and says so', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		const ctrl = new SessionController('p');
		await ctrl.load();
		pageMock.mockRejectedValueOnce(new Error('boom'));
		await ctrl.loadMore();
		expect(ctrl.saved.map((c) => c.id)).toEqual(['a']);
		expect(ctrl.nextCursor).toBe('c1');
		expect(ctrl.moreError).not.toBeNull();
		expect(ctrl.loadingMore).toBe(false);
	});

	it('a failed filter change keeps the previous rows and goes back to the previous status', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')] });
		const ctrl = new SessionController('p');
		await ctrl.load();
		pageMock.mockRejectedValueOnce(new Error('boom'));
		await ctrl.setStatusFilter('failed');
		expect(ctrl.statusFilter).toBe('');
		expect(ctrl.saved.map((c) => c.id)).toEqual(['a']);
		expect(ctrl.refreshError).not.toBeNull();
		expect(ctrl.listError).toBeNull();
	});

	it('a failed reload keeps the rows shown and says why', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')] });
		const ctrl = new SessionController('p');
		await ctrl.load();
		pageMock.mockRejectedValueOnce(new Error('boom'));
		await ctrl.loadSaved();
		expect(ctrl.saved.map((c) => c.id)).toEqual(['a']);
		expect(ctrl.refreshError).not.toBeNull();
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')] });
		await ctrl.loadSaved();
		expect(ctrl.refreshError).toBeNull();
	});

	it('a reload keeps every row a reader loaded, not just the first page', async () => {
		const all = Array.from({ length: 300 }, (_, i) => conv(`x${i}`));
		pageMock.mockImplementation(async (_c: unknown, _p: unknown, q: { cursor?: string }) => {
			const start = q.cursor ? Number(q.cursor.slice(1)) : 0;
			const end = start + 50;
			return { sessions: all.slice(start, end), next_cursor: end < all.length ? `c${end}` : undefined };
		});
		const ctrl = new SessionController('p');
		await ctrl.load();
		while (ctrl.nextCursor !== null) await ctrl.loadMore();
		expect(ctrl.saved).toHaveLength(300);

		pageMock.mockClear();
		await ctrl.loadSaved();
		expect(ctrl.saved.map((c) => c.id)).toEqual(all.map((c) => c.id));
		expect(pageMock).toHaveBeenCalledTimes(6);
		expect(ctrl.nextCursor).toBeNull();
	});

	it('a reload of a short list reads one page and keeps its cursor', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		const ctrl = new SessionController('p');
		await ctrl.load();
		pageMock.mockClear();
		pageMock.mockResolvedValueOnce({ sessions: [conv('a')], next_cursor: 'c1' });
		await ctrl.loadSaved();
		expect(pageMock).toHaveBeenCalledTimes(1);
		expect(ctrl.nextCursor).toBe('c1');
	});

	it('a filter change reads one page of the new status, not the window of the old list', async () => {
		const all = Array.from({ length: 300 }, (_, i) => conv(`x${i}`));
		pageMock.mockImplementation(async (_c: unknown, _p: unknown, q: { cursor?: string }) => {
			const start = q.cursor ? Number(q.cursor.slice(1)) : 0;
			const end = start + 50;
			return { sessions: all.slice(start, end), next_cursor: end < all.length ? `c${end}` : undefined };
		});
		const ctrl = new SessionController('p');
		await ctrl.load();
		while (ctrl.nextCursor !== null) await ctrl.loadMore();
		pageMock.mockClear();
		await ctrl.setStatusFilter('idle');
		expect(pageMock).toHaveBeenCalledTimes(1);
		expect(ctrl.saved).toHaveLength(50);
	});

	it('a read superseded while it is in flight does not write its rows', async () => {
		pageMock.mockResolvedValueOnce({ sessions: [] });
		const ctrl = new SessionController('p');
		await ctrl.load();
		const slow = deferred<{ sessions: Session[] }>();
		pageMock.mockReturnValueOnce(slow.promise);
		pageMock.mockResolvedValueOnce({ sessions: [conv('new')] });
		const first = ctrl.setStatusFilter('idle');
		await ctrl.setStatusFilter('running');
		slow.resolve({ sessions: [conv('old')] });
		await first;
		expect(ctrl.saved.map((c) => c.id)).toEqual(['new']);
	});

	it('a mount read still in flight does not overwrite a filter change made meanwhile', async () => {
		const mount = deferred<{ sessions: Session[] }>();
		pageMock.mockReturnValueOnce(mount.promise);
		const ctrl = new SessionController('p');
		const loading = ctrl.load();
		pageMock.mockResolvedValueOnce({ sessions: [conv('f1', 'failed')] });
		await ctrl.setStatusFilter('failed');
		mount.resolve({ sessions: [conv('all')] });
		await loading;
		expect(ctrl.saved.map((c) => c.id)).toEqual(['f1']);
		expect(ctrl.statusFilter).toBe('failed');
		expect(ctrl.loading).toBe(false);
	});

	it('a failed mount read sets the list error, not the refresh error, and stops loading', async () => {
		pageMock.mockRejectedValueOnce(new ApiError(403, 'GET'));
		const ctrl = new SessionController('p');
		await ctrl.load();
		expect(ctrl.listError).toContain('permission');
		expect(ctrl.refreshError).toBeNull();
		expect(ctrl.loading).toBe(false);
		expect(providersMock).not.toHaveBeenCalled();
	});
});
