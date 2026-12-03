import type { FilesSourceLike } from '$lib/filesStream';

/** A scriptable EventSource for the listing stream's tests (IMM-2649). */
export class FakeSource implements FilesSourceLike {
	readyState = 0;
	closed = false;
	private listeners = new Map<string, Array<(ev: Event) => void>>();
	constructor(public url: string) {}
	addEventListener(type: string, fn: (ev: Event) => void) {
		this.listeners.set(type, [...(this.listeners.get(type) ?? []), fn]);
	}
	close() {
		this.closed = true;
		this.readyState = 2;
	}
	/** The server's `event: listing`. */
	listing(reason: 'structure' | 'events' = 'structure') {
		this.readyState = 1;
		this.emit('listing', JSON.stringify({ reason }));
	}
	/** The browser lost the connection and is reconnecting by itself. */
	drop() {
		this.readyState = 0;
		this.emit('error');
	}
	/** The browser gave up (a non-200 on a reconnect). */
	giveUp() {
		this.readyState = 2;
		this.emit('error');
	}
	/** The server's own `event: error` frame. */
	frame(data: object) {
		this.emit('error', JSON.stringify(data));
	}
	private emit(type: string, data?: string) {
		for (const fn of this.listeners.get(type) ?? []) fn(Object.assign(new Event(type), data === undefined ? {} : { data }));
	}
}

/** A factory that remembers each source it made. */
export function sourceFactory() {
	const made: FakeSource[] = [];
	return {
		made,
		create: (url: string) => {
			const s = new FakeSource(url);
			made.push(s);
			return s;
		},
		get last() {
			return made[made.length - 1];
		}
	};
}
