import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { mergeEntries } from './files';
import { filesStreamUrl, openFilesStream, type FilesSourceLike } from './filesStream';

const e = (name: string, size = 1) => ({ name, kind: 'file' as const, size, mod_time: 't' });

describe('mergeEntries', () => {
	it('returns the same array when nothing changed', () => {
		const cur = [e('a'), e('b')];
		expect(mergeEntries(cur, [e('a'), e('b')])).toBe(cur);
	});
	it('keeps unchanged objects, replaces a changed one, adds and drops', () => {
		const cur = [e('a'), e('b')];
		const next = mergeEntries(cur, [e('a'), e('b', 5), e('c')]);
		expect(next[0]).toBe(cur[0]);
		expect(next[1]).not.toBe(cur[1]);
		expect(next.map((x) => x.name)).toEqual(['a', 'b', 'c']);
		expect(mergeEntries(cur, [e('b')]).map((x) => x.name)).toEqual(['b']);
	});
});

describe('openFilesStream', () => {
	it('builds the folder url, relays listings, ends on gone and closes', () => {
		const doc = fakeDoc();
		expect(filesStreamUrl('p 1', '')).toBe('/api/v1/projects/p%201/files/stream');
		expect(filesStreamUrl('p', 'a b/c')).toBe('/api/v1/projects/p/files/stream?path=a%20b%2Fc');
		const handlers: Record<string, (ev: Event) => void> = {};
		const src: FilesSourceLike = { addEventListener: (t, l) => (handlers[t] = l), close: vi.fn() };
		let url = '';
		const onListing = vi.fn();
		const onGone = vi.fn();
		const close = openFilesStream('p', 'x', { onListing, onGone, doc, create: (u) => ((url = u), src) });
		expect(url).toContain('?path=x');
		handlers.listing({ data: '{"path":"x","entries":[],"truncated":false}' } as MessageEvent);
		handlers.listing({ data: 'not json' } as MessageEvent);
		expect(onListing).toHaveBeenCalledTimes(1);
		handlers.gone({} as Event);
		expect(onGone).toHaveBeenCalled();
		expect(src.close).toHaveBeenCalledTimes(1);
		close();
		expect(src.close).toHaveBeenCalledTimes(1);
	});
});


class FakeSource implements FilesSourceLike {
	readyState = 0;
	closed = false;
	handlers: Record<string, (ev: Event) => void> = {};
	addEventListener(t: string, l: (ev: Event) => void) {
		this.handlers[t] = l;
	}
	close() {
		this.closed = true;
	}
	fire(t: string, data?: string) {
		this.handlers[t]({ data } as MessageEvent);
	}
}

function fakeDoc() {
	let l: (() => void) | null = null;
	return {
		visibilityState: 'visible' as DocumentVisibilityState,
		addEventListener: (_t: 'visibilitychange', f: () => void) => void (l = f),
		removeEventListener: () => void (l = null),
		change(v: DocumentVisibilityState) {
			this.visibilityState = v;
			l?.();
		}
	};
}

describe('keeping the stream alive (IMM-2563)', () => {
	beforeEach(() => vi.useFakeTimers());
	afterEach(() => vi.useRealTimers());

	function setup() {
		const sources: FakeSource[] = [];
		const doc = fakeDoc();
		const o = { onListing: vi.fn(), onGone: vi.fn(), onStale: vi.fn(), reload: vi.fn() };
		const close = openFilesStream('p', '', { ...o, doc, create: () => sources[sources.push(new FakeSource()) - 1] });
		return { sources, doc, o, close };
	}

	it('while the browser is reconnecting by itself nothing is done', () => {
		const { sources, o } = setup();
		sources[0].readyState = 0;
		sources[0].fire('error');
		vi.advanceTimersByTime(60_000);
		expect(sources).toHaveLength(1);
		expect(o.onStale).not.toHaveBeenCalled();
	});

	it('when the browser gives up it reopens with a doubling delay, asks for one reload and says so, then recovers on a listing', () => {
		const { sources, o } = setup();
		sources[0].readyState = 2;
		sources[0].fire('error');
		expect(o.onStale).toHaveBeenLastCalledWith(true);
		expect(o.reload).toHaveBeenCalledTimes(1);
		expect(sources[0].closed).toBe(true);
		vi.advanceTimersByTime(1999);
		expect(sources).toHaveLength(1);
		vi.advanceTimersByTime(1);
		expect(sources).toHaveLength(2);
		sources[1].readyState = 2;
		sources[1].fire('error');
		vi.advanceTimersByTime(3999);
		expect(sources).toHaveLength(2);
		vi.advanceTimersByTime(1);
		expect(sources).toHaveLength(3);
		expect(o.reload).toHaveBeenCalledTimes(1); // one reload per outage, not one per attempt
		sources[2].fire('listing', '{"path":"","entries":[],"truncated":false}');
		expect(o.onStale).toHaveBeenLastCalledWith(false);
		expect(o.onListing).toHaveBeenCalledTimes(1);
	});

	it('the delay stops doubling at the longest', () => {
		const sources: FakeSource[] = [];
		openFilesStream('p', '', { onListing: vi.fn(), onGone: vi.fn(), doc: fakeDoc(), retryMs: 1000, maxRetryMs: 3000, create: () => sources[sources.push(new FakeSource()) - 1] });
		for (let i = 0; i < 4; i++) {
			sources[i].readyState = 2;
			sources[i].fire('error');
			vi.advanceTimersByTime(i < 2 ? 1000 * 2 ** i : 3000);
		}
		expect(sources).toHaveLength(5);
	});

	it('a server error frame with retry false is final: no reopening, the note stays', () => {
		const { sources, o } = setup();
		sources[0].fire('error', '{"reason":"unauthorized","retry":false}');
		expect(o.onStale).toHaveBeenLastCalledWith(true);
		vi.advanceTimersByTime(120_000);
		expect(sources).toHaveLength(1);
		expect(sources[0].closed).toBe(true);
	});

	it('is closed while the tab is hidden and reopened (with a reload) when it shows again', () => {
		const { sources, doc, o } = setup();
		doc.change('hidden');
		expect(sources[0].closed).toBe(true);
		vi.advanceTimersByTime(60_000);
		expect(sources).toHaveLength(1);
		doc.change('visible');
		expect(sources).toHaveLength(2);
		expect(o.reload).toHaveBeenCalledTimes(1);
	});

	it('close() stops reconnecting and stops watching the tab', () => {
		const { sources, doc, close } = setup();
		sources[0].readyState = 2;
		sources[0].fire('error');
		close();
		vi.advanceTimersByTime(60_000);
		expect(sources).toHaveLength(1);
		doc.change('visible');
		expect(sources).toHaveLength(1);
	});
});
