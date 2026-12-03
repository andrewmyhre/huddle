/**
 * A reply that arrives live types itself out in the stream, word by word, with a block cursor (IMM-2863). All of it is
 * client side: the server sends the whole message and the page paces what it shows of it.
 *
 * Defaults the owner may change (the issue left them open): about 40 words a second ("very fast"), and no reply
 * takes more than about 3 seconds in all (a long one speeds up rather than being cut short). Prose only: a code
 * block or a table appears whole, when the typing reaches it.
 */

/** Words revealed per second for an ordinary reply. */
export const WORDS_PER_SECOND = 40;

/** The longest a reply may take to type out, in ms. A longer reply is revealed faster, never truncated. */
export const MAX_TYPING_MS = 3000;

/** Words per second for a reply of `words` words: the default speed, raised so the whole takes at most MAX_TYPING_MS. */
export function wordsPerSecond(words: number): number {
	return Math.max(WORDS_PER_SECOND, words / (MAX_TYPING_MS / 1000));
}

/** Whether the reader asked the system for less motion. Then nothing types: the reply appears whole. */
export function reducedMotion(): boolean {
	return typeof matchMedia === 'function' && matchMedia('(prefers-reduced-motion: reduce)').matches;
}

/**
 * Which entry types out, given the keys the stream had before and has now. Only a reply that arrived live
 * (`live`) while the reader is at the bottom (`pinned`) types; the first sight of a session (`before` null), history
 * paged in above and a reduced-motion reader never do. Of several arrivals only the latest types: the ones before it
 * are whole. Returns the key, or null for none.
 */
export function typingKey(
	before: readonly string[] | null,
	now: readonly { key: string; type: string; text?: string }[],
	opts: { live: boolean; pinned: boolean; reduced?: boolean; prepended?: boolean }
): string | null {
	if (!before || !opts.live || !opts.pinned || opts.reduced || opts.prepended) return null;
	const last = before[before.length - 1];
	// Entries after the old last one are arrivals; entries in front of it (older history, a filter change) are not.
	const from = last === undefined ? 0 : now.findIndex((x) => x.key === last) + 1;
	if (last !== undefined && from === 0) return null;
	for (let i = now.length - 1; i >= from; i--) {
		const x = now[i];
		if (x.type === 'assistant' && x.text) return x.key;
	}
	return null;
}

const WHOLE = ['PRE', 'TABLE'];

type Unit = { node: Text; full: string; ends: number[]; starts: number[]; shown: number };

export type Typing = {
	/** Show everything at once and remove the cursor. */
	finish(): void;
	/** Whether the typing is over. */
	readonly done: boolean;
};

/**
 * Types out the rendered markdown under `root`. Text is revealed a word at a time in document order; a `pre` or
 * `table` appears whole when the typing reaches it. The block cursor sits after the last revealed word. `onDone`
 * runs once, when the typing ends for any reason.
 */
export function typewrite(root: HTMLElement, onDone: () => void = () => {}): Typing {
	const doc = root.ownerDocument;
	// The steps, in order: a run of words in a text node, or a block that appears whole.
	type Step = { unit: Unit } | { block: HTMLElement; was: string };
	const steps: Step[] = [];
	let words = 0;
	const walk = (el: Element) => {
		for (const c of Array.from(el.childNodes)) {
			if (c.nodeType === 3) {
				const full = c.nodeValue ?? '';
				const ends: number[] = [];
				const starts: number[] = [];
				for (const m of full.matchAll(/\S+/g)) {
					starts.push(m.index);
					ends.push(m.index + m[0].length);
				}
				if (ends.length) {
					steps.push({ unit: { node: c as Text, full, ends, starts, shown: ends.length } });
					words += ends.length;
				}
			} else if (c.nodeType === 1) {
				const e = c as HTMLElement;
				if (WHOLE.includes(e.tagName)) steps.push({ block: e, was: e.style.display });
				else walk(e);
			}
		}
	};
	walk(root);

	const cursor = doc.createElement('span');
	cursor.className = 'tw-cursor';
	cursor.setAttribute('aria-hidden', 'true');
	cursor.textContent = '█';

	let finished = false;
	let raf = 0;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let shown = 0;
	let start = 0;

	const render = (n: number) => {
		let left = n;
		let last: Node | null = null;
		for (const s of steps) {
			if ('block' in s) {
				// A block shows once every word before it is out.
				s.block.style.display = reached(s, n) ? s.was : 'none';
				if (reached(s, n)) last = s.block;
				continue;
			}
			const k = Math.max(0, Math.min(s.unit.ends.length, left));
			// Only a text node whose count changed is written. The space after a word comes with it, so inline
			// elements do not butt up against the word before them mid-typing.
			if (k !== s.unit.shown) {
				s.unit.shown = k;
				s.unit.node.nodeValue = k === 0 ? '' : s.unit.full.slice(0, s.unit.starts[k] ?? s.unit.full.length);
			}
			if (k > 0 && left > 0) last = s.unit.node;
			left -= s.unit.ends.length;
		}
		if (last) {
			// Never inside a link or inline code: it would take their styling.
			let at: Node = last;
			while (at.parentNode && at.parentNode !== root && ['A', 'CODE'].includes((at.parentNode as Element).tagName)) at = at.parentNode;
			at.parentNode?.insertBefore(cursor, at.nextSibling);
		} else {
			// Nothing out yet: the cursor waits where the first word will go.
			const first = steps[0];
			if (first && 'unit' in first) first.unit.node.parentNode?.insertBefore(cursor, first.unit.node);
			else root.prepend(cursor);
		}
	};
	// A block is reached when all the words before it are out.
	const before = new Map<Step, number>();
	{
		let w = 0;
		for (const s of steps) {
			before.set(s, w);
			if ('unit' in s) w += s.unit.ends.length;
		}
	}
	const reached = (s: Step, n: number) => n >= (before.get(s) ?? 0);

	const stop = () => {
		if (finished) return;
		finished = true;
		cancelAnimationFrame(raf);
		if (timer !== undefined) clearTimeout(timer);
		doc.defaultView?.removeEventListener('wheel', stop, true);
		doc.defaultView?.removeEventListener('touchstart', stop, true);
		doc.defaultView?.removeEventListener('pointerdown', stop, true);
		doc.defaultView?.removeEventListener('keydown', stop, true);
		doc.defaultView?.removeEventListener('click', stop, true);
		// Restore the whole reply, unless the page replaced these nodes meanwhile (then it is already whole).
		for (const s of steps) {
			if ('block' in s) s.block.style.display = s.was;
			else if (s.unit.node.nodeValue !== s.unit.full) s.unit.node.nodeValue = s.unit.full;
		}
		cursor.remove();
		onDone();
	};

	const tick = () => {
		if (finished) return;
		const first = steps[0];
		const attached = !first || ('unit' in first ? first.unit.node.isConnected : first.block.isConnected);
		if (!attached) return stop();
		const target = Math.floor(((performance.now() - start) / 1000) * wordsPerSecond(words));
		if (target >= words) return stop();
		if (target !== shown) {
			shown = target;
			render(shown);
		}
		raf = requestAnimationFrame(tick);
	};

	if (words === 0) {
		queueMicrotask(stop);
	} else {
		// The reader taking over (wheel, touch, click, key) ends it at once. A scroll event is not one: our own follow scrolls fire it.
		for (const t of ['wheel', 'touchstart', 'pointerdown', 'keydown', 'click'])
			doc.defaultView?.addEventListener(t, stop, { capture: true, passive: true });
		start = performance.now();
		render(0);
		raf = requestAnimationFrame(tick);
	}

	return {
		finish: stop,
		get done() {
			return finished;
		}
	};
}

/**
 * Which entry types out next. Like `typingKey`, but a reply already typing (`current`) goes on while rows that are
 * not news to a reader arrive after it (a tool row, a status line, the turn completing): only a newer reply or a
 * user message ends it.
 */
export function nextTyping(
	current: string | null,
	before: readonly string[] | null,
	now: readonly { key: string; type: string; text?: string }[],
	opts: { live: boolean; pinned: boolean; reduced?: boolean; prepended?: boolean }
): string | null {
	const fresh = typingKey(before, now, opts);
	if (fresh) return fresh;
	if (!current || !before || !opts.live || !opts.pinned || opts.reduced || opts.prepended) return null;
	if (!now.some((x) => x.key === current)) return null;
	const had = new Set(before);
	const ended = now.some((x) => !had.has(x.key) && (x.type === 'user' || (x.type === 'assistant' && !!x.text)));
	return ended ? null : current;
}

/**
 * Svelte action: types out the node's rendered markdown while `on` is true. Turning `on` off (a new message came, the
 * reader scrolled up) or leaving finishes it at once. `done` runs when the typing ends for any reason, so the page
 * can forget it: a row built again later shows the finished reply whole instead of typing it twice.
 */
export function typed(node: HTMLElement, p: { on: boolean; done?: () => void }) {
	let t: Typing | null = p.on ? typewrite(node, () => p.done?.()) : null;
	return {
		update(next: { on: boolean; done?: () => void }) {
			p = next;
			if (!next.on) t?.finish();
		},
		destroy() {
			t?.finish();
		}
	};
}
