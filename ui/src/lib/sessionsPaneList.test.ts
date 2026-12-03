import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ActivityQuery } from '$lib/api';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import { controlFeed } from '$lib/testing/tickFeed';
import { PANE_OPEN, PANE_PAGE, SessionsPaneList, paneCountsQuery, paneReads, type PaneSpec } from './sessionsPaneList.svelte';
import type { Chip } from '$lib/activity';

const NOW = Date.parse('2026-11-20T12:00:00Z');
const DAY = 24 * 3600_000;
const spec = (o: Partial<PaneSpec> = {}): PaneSpec => ({ mine: true, chips: null, orgID: '', projectID: '', model: '', updated: '', ...o });
const chips = (...c: Chip[]) => new Set<Chip>(c);

// IMM-2947: what the pane asks the server for. Each term of the query has its own assertion, so deleting one fails one.
describe('paneReads: the default view (no state filter)', () => {
	it('reads the open sessions, and the failed and interrupted ones of the last day that nobody moved to History', () => {
		const r = paneReads(spec(), NOW, PANE_PAGE);
		expect(r.open).toEqual({ mine: true, status: ['running', 'queued', 'idle'], limit: PANE_OPEN });
		expect(r.ended).toEqual([{ mine: true, status: ['failed', 'interrupted'], dismissed: 'false', updated_since: new Date(NOW - DAY).toISOString(), limit: PANE_PAGE, offset: 0 }]);
	});
});

describe('paneReads: the scope', () => {
	it('is mine: true for Mine, and no mine at all for everyone the caller may read, in both reads', () => {
		const mine = paneReads(spec({ mine: true }), NOW, PANE_PAGE);
		expect(mine.open).toMatchObject({ mine: true });
		expect(mine.ended[0]).toMatchObject({ mine: true });
		const all = paneReads(spec({ mine: false }), NOW, PANE_PAGE);
		expect(all.open).not.toHaveProperty('mine');
		expect(all.ended[0]).not.toHaveProperty('mine');
		expect(paneCountsQuery(spec({ mine: false }), NOW)).not.toHaveProperty('mine');
		expect(paneCountsQuery(spec({ mine: true }), NOW)).toMatchObject({ mine: true });
	});
});

describe('paneReads: the state', () => {
	it('asks for the stored statuses the states need: stopped history is its own ended read, with no day cut and no dismissed filter', () => {
		const r = paneReads(spec({ chips: chips('stopped') }), NOW, PANE_PAGE);
		expect(r.open).toBeNull();
		expect(r.ended).toEqual([{ mine: true, status: ['stopped'], limit: PANE_PAGE, offset: 0 }]);
		expect(r.ended[0]).not.toHaveProperty('dismissed');
		expect(r.ended[0]).not.toHaveProperty('updated_since');
	});

	it('splits open and ended statuses into their own reads', () => {
		const r = paneReads(spec({ chips: chips('idle', 'failed', 'stopped') }), NOW, PANE_PAGE);
		expect(r.open).toMatchObject({ status: ['idle'], limit: PANE_OPEN });
		expect(r.ended[0]).toMatchObject({ status: ['failed', 'stopped'] });
	});

	it('a derived state (waiting, lost, stopping) needs every open status, since the server stores them as running or idle', () => {
		for (const c of ['waiting', 'lost', 'stopping'] as const) expect(paneReads(spec({ chips: chips(c) }), NOW, PANE_PAGE).open).toMatchObject({ status: ['running', 'queued', 'idle'] });
	});

	it('No state reads nothing at all', () => {
		expect(paneReads(spec({ chips: chips() }), NOW, PANE_PAGE)).toEqual({ open: null, ended: [] });
	});
});

describe('paneReads: the updated window', () => {
	it('is updated_since on the open read and on an explicit state\'s ended read', () => {
		const since = new Date(NOW - 3600_000).toISOString();
		const r = paneReads(spec({ updated: '1h', chips: chips('running', 'stopped') }), NOW, PANE_PAGE);
		expect(r.open).toMatchObject({ updated_since: since });
		expect(r.ended[0]).toMatchObject({ updated_since: since });
	});

	it('is absent for any time', () => {
		expect(paneReads(spec({ chips: chips('running', 'stopped') }), NOW, PANE_PAGE).open).not.toHaveProperty('updated_since');
	});

	it('in the default view the failed read takes the later of the person\'s window and the day', () => {
		const hour = new Date(NOW - 3600_000).toISOString();
		const day = new Date(NOW - DAY).toISOString();
		expect(paneReads(spec({ updated: '1h' }), NOW, PANE_PAGE).ended[0]).toMatchObject({ updated_since: hour });
		expect(paneReads(spec({ updated: '7d' }), NOW, PANE_PAGE).ended[0]).toMatchObject({ updated_since: day });
		expect(paneReads(spec({ updated: '24h' }), NOW, PANE_PAGE).ended[0]).toMatchObject({ updated_since: day });
	});

	it('the counts read takes the window too', () => {
		expect(paneCountsQuery(spec({ updated: '1h' }), NOW)).toEqual({ mine: true, updated_since: new Date(NOW - 3600_000).toISOString() });
	});
});

describe('paneReads: organization, project and model', () => {
	it('are sent on every read, and absent when empty', () => {
		const r = paneReads(spec({ orgID: 'o-1', projectID: 'p-1', model: 'm', chips: chips('idle', 'stopped') }), NOW, PANE_PAGE);
		for (const q of [r.open!, r.ended[0]]) expect(q).toMatchObject({ organization_id: 'o-1', project_id: 'p-1', model: 'm' });
		expect(paneCountsQuery(spec({ orgID: 'o-1', projectID: 'p-1', model: 'm' }), NOW)).toMatchObject({ organization_id: 'o-1', project_id: 'p-1', model: 'm' });
		const bare = paneReads(spec(), NOW, PANE_PAGE).open!;
		for (const k of ['organization_id', 'project_id', 'model']) expect(bare).not.toHaveProperty(k);
	});
});

describe('paneReads: paging the history', () => {
	it('asks for the pages wanted in pieces of the listing\'s largest page, each at its own offset', () => {
		const r = paneReads(spec({ chips: chips('stopped') }), NOW, 450);
		expect(r.ended.map((q) => [q.offset, q.limit])).toEqual([[0, 200], [200, 200], [400, 50]]);
		expect(paneReads(spec({ chips: chips('stopped') }), NOW, 100).ended.map((q) => [q.offset, q.limit])).toEqual([[0, 100]]);
	});
});

// The controller over a fake fetcher and a feed a test signals by hand.
const flush = () => vi.advanceTimersByTimeAsync(0);
const ids = (c: SessionsPaneList) => c.rows.map((r) => r.id);

describe('SessionsPaneList', () => {
	beforeEach(() => vi.useFakeTimers({ now: NOW }));
	afterEach(() => vi.useRealTimers());

	function make(answer: (q: ActivityQuery) => unknown[] = () => []) {
		const fetcher = vi.fn(async (_c: unknown, q: ActivityQuery = {}) => answer(q));
		const counts = vi.fn(async () => ({ running: 3, queued: 0, idle: 1, waiting: 0, attention: 0, lost: 0, stopping: 0, failed: 0, interrupted: 0, stopped: 9 }));
		const feed = controlFeed();
		const c = new SessionsPaneList(fetcher as never, counts as never, feed.feed);
		return { c, fetcher, counts, feed };
	}

	it('reads nothing until it is told what to list, and holds again on null', async () => {
		const { c, fetcher } = make();
		c.start();
		await flush();
		expect(fetcher).not.toHaveBeenCalled();
		expect(c.loaded).toBe(false);
		c.configure(spec());
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(2);
		expect(c.loaded).toBe(true);
		c.configure(null);
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(2);
		c.destroy();
	});

	it('lists the open rows and the ended rows, an id once', async () => {
		const { c } = make((q) => (q.status?.includes('failed') ? [row({ id: 'f', status: 'failed', state: 'failed' }), row({ id: 'a' })] : [row({ id: 'a' }), row({ id: 'b' })]));
		c.start();
		c.configure(spec());
		await flush();
		expect(ids(c)).toEqual(['a', 'b', 'f']);
		expect(c.rowOf('f')?.id).toBe('f');
		expect(c.rowOf('zz')).toBeNull();
		c.destroy();
	});

	it('a change of any term reads again at once, and keeps the old rows on show until the answer arrives', async () => {
		const gates: Array<() => void> = [];
		let hold = false;
		const { c, fetcher } = make((q) => (q.model === 'm2' ? [row({ id: 'm2' })] : [row({ id: 'old' })]));
		const inner = fetcher.getMockImplementation()!;
		fetcher.mockImplementation(async (cl, q) => {
			if (hold) await new Promise<void>((r) => gates.push(r));
			return inner(cl, q);
		});
		c.start();
		c.configure(spec());
		await flush();
		expect(ids(c)).toEqual(['old']);
		hold = true;
		c.configure(spec({ model: 'm2' }));
		await flush();
		expect(ids(c)).toEqual(['old']);
		expect(c.loaded).toBe(false);
		hold = false;
		gates.forEach((g) => g());
		await flush();
		expect(ids(c)).toEqual(['m2']);
		expect(c.loaded).toBe(true);
		// The same spec again reads nothing.
		const n = fetcher.mock.calls.length;
		c.configure(spec({ model: 'm2' }));
		await flush();
		expect(fetcher.mock.calls.length).toBe(n);
		c.destroy();
	});

	it('an answer for a spec that has since changed is dropped', async () => {
		const gates: Array<() => void> = [];
		const { c, fetcher } = make((q) => [row({ id: q.model || 'none' })]);
		const inner = fetcher.getMockImplementation()!;
		fetcher.mockImplementation(async (cl, q) => {
			await new Promise<void>((r) => gates.push(r));
			return inner(cl, q);
		});
		c.start();
		c.configure(spec({ model: 'x' }));
		await flush();
		c.configure(spec({ model: 'y' }));
		await flush();
		gates.forEach((g) => g());
		await flush();
		gates.forEach((g) => g());
		await flush();
		expect(ids(c)).toEqual(['y']);
		c.destroy();
	});

	it('on an events signal reads the open set only and keeps the ended rows; a structure signal reads both', async () => {
		const { c, fetcher, feed } = make((q) => (q.status?.includes('failed') ? [row({ id: 'f', status: 'failed', state: 'failed' })] : [row({ id: 'a' })]));
		c.start();
		c.configure(spec());
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(2);
		feed.signal('events');
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(3);
		expect(ids(c)).toEqual(['a', 'f']);
		feed.signal('structure');
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(5);
		c.destroy();
	});

	it('an events signal after a failed first read of a new spec still reads the ended rows: the held ones are of another spec', async () => {
		let fail = false;
		const { c, fetcher, feed } = make((q) => (q.status?.includes('failed') ? [row({ id: 'f-' + (q.model || 'none'), status: 'failed', state: 'failed' })] : []));
		const inner = fetcher.getMockImplementation()!;
		fetcher.mockImplementation(async (cl, q) => {
			if (fail) throw new Error('boom');
			return inner(cl, q);
		});
		c.start();
		c.configure(spec());
		await flush();
		expect(ids(c)).toEqual(['f-none']);
		fail = true;
		c.configure(spec({ model: 'm' }));
		await flush();
		expect(c.error).not.toBeNull();
		fail = false;
		feed.signal('events');
		await flush();
		expect(ids(c)).toEqual(['f-m']);
		c.destroy();
	});

	it('an answer that lands after the list was told to hold is dropped, not shown', async () => {
		const gates: Array<() => void> = [];
		const { c, fetcher } = make(() => [row({ id: 'late' })]);
		const inner = fetcher.getMockImplementation()!;
		fetcher.mockImplementation(async (cl, q) => {
			await new Promise<void>((r) => gates.push(r));
			return inner(cl, q);
		});
		c.start();
		c.configure(spec());
		await flush();
		c.configure(null);
		gates.forEach((g) => g());
		await flush();
		expect(ids(c)).toEqual([]);
		expect(c.loaded).toBe(false);
		c.destroy();
	});

	it('Show more asks for another page of history, reads again with the pages so far, and says when there is no more', async () => {
		const history = Array.from({ length: 70 }, (_, i) => row({ id: `s${String(i).padStart(2, '0')}`, status: 'stopped', state: 'stopped' }));
		const { c, fetcher } = make((q) => (q.status?.includes('stopped') ? history.slice(q.offset ?? 0, (q.offset ?? 0) + (q.limit ?? 50)) : []));
		c.start();
		c.configure(spec({ chips: chips('stopped') }));
		await flush();
		expect(c.rows).toHaveLength(PANE_PAGE);
		expect(c.hasMore).toBe(true);
		c.more();
		expect(c.loadingMore).toBe(true);
		await flush();
		expect(fetcher.mock.calls.at(-1)![1]).toMatchObject({ status: ['stopped'], limit: 100, offset: 0 });
		expect(c.rows).toHaveLength(70);
		expect(c.hasMore).toBe(false);
		expect(c.loadingMore).toBe(false);
		// Nothing more to read, so more() does nothing.
		const n = fetcher.mock.calls.length;
		c.more();
		await flush();
		expect(fetcher.mock.calls.length).toBe(n);
		c.destroy();
	});

	it('lists an id once when two pages of history return it, and when the open and ended reads both do', async () => {
		const st = (id: string) => row({ id, status: 'stopped', state: 'stopped' });
		const { c } = make((q) => {
			if (q.status?.includes('stopped')) return q.offset === 200 ? [st('dup'), st('only-b')] : [...Array.from({ length: 199 }, (_, i) => st(`p${i}`)), st('dup')];
			return [row({ id: 'both', status: 'idle', state: 'idle' })];
		});
		c.start();
		c.configure(spec({ chips: chips('stopped', 'idle') }));
		await flush();
		// 50 wanted, then 100, 150, 200, 250: the last read is two pieces, offsets 0 and 200.
		for (let i = 0; i < 4; i++) {
			c.more();
			await flush();
		}
		const all = ids(c);
		expect(new Set(all).size).toBe(all.length);
		expect(all.filter((i) => i === 'dup')).toHaveLength(1);
		expect(all).toContain('only-b');
		expect(all).toContain('both');
		c.destroy();
	});

	it('a new spec starts its history again at the first page', async () => {
		const { c, fetcher } = make((q) => (q.status?.includes('stopped') ? Array.from({ length: q.limit ?? 50 }, (_, i) => row({ id: `s${q.offset ?? 0}-${i}`, status: 'stopped', state: 'stopped' })) : []));
		c.start();
		c.configure(spec({ chips: chips('stopped') }));
		await flush();
		c.more();
		await flush();
		expect(fetcher.mock.calls.at(-1)![1]).toMatchObject({ limit: 2 * PANE_PAGE });
		c.configure(spec({ chips: chips('stopped'), model: 'm' }));
		await flush();
		expect(fetcher.mock.calls.at(-1)![1]).toMatchObject({ limit: PANE_PAGE, offset: 0 });
		c.destroy();
	});

	it('says the open read came back full', async () => {
		const { c } = make((q) => (q.limit === PANE_OPEN ? Array.from({ length: PANE_OPEN }, (_, i) => row({ id: `o${i}` })) : []));
		c.start();
		c.configure(spec());
		await flush();
		expect(c.capped).toBe(true);
		c.destroy();
	});

	it('reads the counts only while they are wanted, and a failed counts read does not fail the list', async () => {
		const { c, counts } = make((q) => (q.status ? [row({ id: 'a' })] : []));
		c.start();
		c.configure(spec());
		await flush();
		expect(counts).not.toHaveBeenCalled();
		expect(c.counts).toBeNull();
		c.setWantCounts(true);
		await flush();
		expect(counts).toHaveBeenCalledTimes(1);
		expect((counts.mock.calls as unknown[][])[0][1]).toEqual({ mine: true });
		expect(c.counts?.stopped).toBe(9);
		counts.mockRejectedValue(new Error('down'));
		c.refresh();
		await flush();
		expect(c.error).toBeNull();
		expect(c.counts?.stopped).toBe(9);
		expect(ids(c)).toEqual(['a']);
		c.setWantCounts(false);
		c.setWantCounts(true);
		await flush();
		c.destroy();
	});

	it('reads the counts on a listing change and not on an events-only signal', async () => {
		const { c, counts, feed } = make((q) => (q.status ? [row({ id: 'a' })] : []));
		c.start();
		c.configure(spec());
		c.setWantCounts(true);
		await flush();
		expect(counts).toHaveBeenCalledTimes(1);
		feed.signal('events');
		await flush();
		expect(counts).toHaveBeenCalledTimes(1);
		feed.signal('structure');
		await flush();
		expect(counts).toHaveBeenCalledTimes(2);
		c.destroy();
	});

	it('a failed read says so, keeps the rows and is loaded, and a later read clears it', async () => {
		let fail = false;
		const { c, fetcher } = make(() => [row({ id: 'a' })]);
		const inner = fetcher.getMockImplementation()!;
		fetcher.mockImplementation(async (cl, q) => {
			if (fail) throw new Error('boom');
			return inner(cl, q);
		});
		c.start();
		c.configure(spec());
		await flush();
		fail = true;
		c.refresh();
		await flush();
		expect(c.error).toBe('Could not refresh the sessions. Retrying.');
		expect(ids(c)).toEqual(['a']);
		fail = false;
		await vi.advanceTimersByTimeAsync(10_000);
		expect(c.error).toBeNull();
		c.destroy();
	});

	it('reads again when the oldest failed row leaves its day, and not before', async () => {
		const edge = NOW + 3600_000;
		const { c, fetcher } = make((q) => (q.status?.includes('failed') ? [row({ id: 'f', status: 'failed', state: 'failed', updated_at: new Date(edge - DAY).toISOString() })] : []));
		c.start();
		c.configure(spec());
		await flush();
		const n = fetcher.mock.calls.length;
		await vi.advanceTimersByTimeAsync(3600_000 - 1);
		expect(fetcher.mock.calls.length).toBe(n);
		await vi.advanceTimersByTimeAsync(1001);
		expect(fetcher.mock.calls.length).toBeGreaterThan(n);
		c.destroy();
	});

	it('an explicit state keeps its failed rows past the day: no expiry is armed', async () => {
		const { c, fetcher } = make((q) => (q.status?.includes('failed') ? [row({ id: 'f', status: 'failed', state: 'failed', updated_at: new Date(NOW - 2 * DAY).toISOString() })] : []));
		c.start();
		c.configure(spec({ chips: chips('failed') }));
		await flush();
		const n = fetcher.mock.calls.length;
		await vi.advanceTimersByTimeAsync(2 * DAY);
		expect(fetcher.mock.calls.length).toBe(n);
		c.destroy();
	});

	it('the person\'s own window arms the expiry of any row, and stops with the controller', async () => {
		const { c, fetcher } = make((q) => (q.status?.includes('running') ? [row({ id: 'a', updated_at: new Date(NOW - 1800_000).toISOString() })] : []));
		c.start();
		c.configure(spec({ updated: '1h' }));
		await flush();
		const n = fetcher.mock.calls.length;
		await vi.advanceTimersByTimeAsync(1800_000 + 1001);
		expect(fetcher.mock.calls.length).toBeGreaterThan(n);
		c.destroy();
		const m = fetcher.mock.calls.length;
		await vi.advanceTimersByTimeAsync(2 * DAY);
		expect(fetcher.mock.calls.length).toBe(m);
	});

	it('says it was signed out when the stream ends for good', async () => {
		const ended: Array<() => void> = [];
		const feed = { live: () => true, subscribe: (_s: unknown, _l: unknown, o?: { onEnded?: () => void }) => (o?.onEnded && ended.push(o.onEnded), () => {}) };
		const c = new SessionsPaneList((async () => []) as never, (async () => ({})) as never, feed as never);
		c.start();
		ended.forEach((f) => f());
		expect(c.error).toMatch(/Signed out/);
		expect(c.loaded).toBe(true);
		c.destroy();
	});
});
