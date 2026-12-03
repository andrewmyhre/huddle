import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MAX_TYPING_MS, WORDS_PER_SECOND, nextTyping, typewrite, typingKey, wordsPerSecond } from './typewriter';

beforeEach(() => vi.useFakeTimers());
afterEach(() => {
	vi.useRealTimers();
	document.body.innerHTML = '';
});

function box(html: string): HTMLElement {
	const el = document.createElement('div');
	el.innerHTML = html;
	document.body.append(el);
	return el;
}
const words = (n: number) => Array.from({ length: n }, (_, i) => `w${i}`).join(' ');
const shownWords = (el: HTMLElement) => (el.textContent ?? '').replace('█', '').trim().split(/\s+/).filter(Boolean).length;

describe('the typing speed (IMM-2863)', () => {
	it('is 40 words a second for an ordinary reply', () => {
		expect(WORDS_PER_SECOND).toBe(40);
		expect(wordsPerSecond(60)).toBe(40);
		expect(wordsPerSecond(120)).toBe(40);
	});
	it('speeds up so that no reply takes more than 3 seconds', () => {
		expect(MAX_TYPING_MS).toBe(3000);
		expect(wordsPerSecond(1200)).toBe(400);
		expect(1200 / wordsPerSecond(1200)).toBeLessThanOrEqual(3);
	});
});

describe('typewrite', () => {
	it('starts empty with a cursor, and reveals about 40 words a second', async () => {
		const el = box(`<p>${words(100)}</p>`);
		typewrite(el);
		expect(shownWords(el)).toBe(0);
		expect(el.querySelectorAll('.tw-cursor')).toHaveLength(1);
		await vi.advanceTimersByTimeAsync(500);
		const n = shownWords(el);
		expect(n).toBeGreaterThanOrEqual(15);
		expect(n).toBeLessThanOrEqual(25);
	});

	it('shows all of a long reply within about 3 seconds, none of it cut', async () => {
		const el = box(`<p>${words(2000)}</p>`);
		const t = typewrite(el);
		await vi.advanceTimersByTimeAsync(3100);
		expect(t.done).toBe(true);
		expect(el.textContent).toBe(words(2000));
		expect(el.querySelector('.tw-cursor')).toBeNull();
	});

	it('ends with the original markup, cursor gone', async () => {
		const html = '<p>one <strong>two</strong> three</p><ul><li>four</li></ul>';
		const el = box(html);
		const done = vi.fn();
		typewrite(el, done);
		await vi.advanceTimersByTimeAsync(1000);
		expect(el.innerHTML).toBe(html);
		expect(done).toHaveBeenCalledTimes(1);
	});

	it('shows a code block or a table whole, and only when the typing reaches it', async () => {
		const el = box(`<p>${words(80)}</p><pre><code>ls -la\nrm x</code></pre><table><tr><td>cell</td></tr></table><p>tail words</p>`);
		typewrite(el);
		const pre = el.querySelector('pre') as HTMLElement;
		const table = el.querySelector('table') as HTMLElement;
		expect(pre.style.display).toBe('none');
		expect(table.style.display).toBe('none');
		await vi.advanceTimersByTimeAsync(1000);
		expect(pre.style.display).toBe('none');
		await vi.advanceTimersByTimeAsync(1200);
		expect(pre.style.display).toBe('');
		expect(pre.textContent).toBe('ls -la\nrm x');
		expect(table.style.display).toBe('');
	});

	it('never types a code block word by word', async () => {
		const el = box(`<pre><code>alpha beta gamma delta</code></pre>`);
		typewrite(el);
		await vi.advanceTimersByTimeAsync(0);
		expect((el.querySelector('code') as HTMLElement).textContent).toBe('alpha beta gamma delta');
		expect(el.querySelector('.tw-cursor')).toBeNull();
	});

	for (const type of ['wheel', 'touchstart', 'pointerdown', 'keydown', 'click']) {
		it(`finishes at once on ${type}`, async () => {
			const el = box(`<p>${words(100)}</p>`);
			const t = typewrite(el);
			await vi.advanceTimersByTimeAsync(100);
			expect(shownWords(el)).toBeLessThan(100);
			window.dispatchEvent(new Event(type));
			expect(t.done).toBe(true);
			expect(el.textContent).toBe(words(100));
			expect(el.querySelector('.tw-cursor')).toBeNull();
		});
	}

	it('is not ended by a scroll event, which its own follow-scrolling fires', async () => {
		const el = box(`<p>${words(100)}</p>`);
		const t = typewrite(el);
		window.dispatchEvent(new Event('scroll'));
		await vi.advanceTimersByTimeAsync(100);
		expect(t.done).toBe(false);
	});

	it('finish() shows everything and stops the clock', async () => {
		const el = box(`<p>${words(100)}</p>`);
		const done = vi.fn();
		const t = typewrite(el, done);
		t.finish();
		t.finish();
		expect(el.textContent).toBe(words(100));
		expect(done).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(2000);
		expect(done).toHaveBeenCalledTimes(1);
	});

	it('stops quietly when the page replaced its nodes', async () => {
		const el = box(`<p>${words(100)}</p>`);
		const t = typewrite(el);
		el.innerHTML = '<p>replaced reply</p>';
		await vi.advanceTimersByTimeAsync(100);
		expect(t.done).toBe(true);
		expect(el.textContent).toBe('replaced reply');
	});

	it('does nothing to a reply with no words', async () => {
		const el = box('<pre>x</pre>');
		const t = typewrite(el);
		await vi.advanceTimersByTimeAsync(0);
		expect(t.done).toBe(true);
	});
});

describe('typingKey', () => {
	const a = (key: string) => ({ key, type: 'assistant', text: 'hi' });
	const live = { live: true, pinned: true };
	it('types the latest reply that arrived after what was there', () => {
		expect(typingKey(['e1'], [a('e1'), a('e2'), a('e3')], live)).toBe('e3');
	});
	it('never types on the first sight of a session (history)', () => {
		expect(typingKey(null, [a('e1')], live)).toBeNull();
	});
	it('does not type when the session is not live', () => {
		expect(typingKey(['e1'], [a('e1'), a('e2')], { live: false, pinned: true })).toBeNull();
	});
	it('does not type when the reader is not at the bottom', () => {
		expect(typingKey(['e1'], [a('e1'), a('e2')], { live: true, pinned: false })).toBeNull();
	});
	it('does not type when older history was read in', () => {
		expect(typingKey([], [a('e1')], { ...live, prepended: true })).toBeNull();
	});
	it('does not type for reduced motion', () => {
		expect(typingKey(['e1'], [a('e1'), a('e2')], { ...live, reduced: true })).toBeNull();
	});
	it('does not type history paged in above, or a changed filter', () => {
		expect(typingKey(['e5'], [a('e1'), a('e5')], live)).toBeNull();
		expect(typingKey(['e5'], [a('e2')], live)).toBeNull();
	});
	it('types only assistant prose, not a tool row or a user message', () => {
		expect(typingKey(['e1'], [a('e1'), { key: 'e2', type: 'tool_started' }, { key: 'm3', type: 'user', text: 'x' }], live)).toBeNull();
	});
	it('a new message that is not a reply ends the typing of the one before', () => {
		expect(typingKey(['e1', 'e2'], [a('e1'), a('e2'), { key: 'e3', type: 'tool_started' }], live)).toBeNull();
	});
	it('types the first reply of an empty stream once it was loaded', () => {
		expect(typingKey([], [a('e1')], live)).toBe('e1');
	});
});

describe('typewrite details', () => {
	it('writes only the text nodes whose revealed count changed', async () => {
		const el = box(`<p>${words(30)}</p><p>${words(30).replace(/w/g, 'b')}</p>`);
		const nodes = Array.from(el.querySelectorAll('p')).map((p) => p.firstChild as Text);
		const writes = nodes.map(() => 0);
		nodes.forEach((n, i) => {
			let v = n.nodeValue;
			Object.defineProperty(n, 'nodeValue', { configurable: true, get: () => v, set: (x) => { v = x; writes[i]++; } });
		});
		typewrite(el);
		const afterStart = [...writes];
		await vi.advanceTimersByTimeAsync(200);
		// Second paragraph is still empty: it was written once at the start and not again.
		expect(writes[1]).toBe(afterStart[1]);
		expect(writes[0]).toBeGreaterThan(afterStart[0]);
	});

	it('keeps the space after a word, so an inline element does not butt up against it', async () => {
		const el = box('<p>one two <strong>three</strong></p>');
		typewrite(el);
		await vi.advanceTimersByTimeAsync(80);
		expect(el.querySelector('p')?.firstChild?.nodeValue).toBe('one two ');
	});

	it('keeps the cursor outside a link and inline code', async () => {
		const el = box('<p><a href="/x">one two three four</a> <code>c1 c2 c3</code> end</p>');
		typewrite(el);
		await vi.advanceTimersByTimeAsync(75);
		const c = el.querySelector('.tw-cursor') as HTMLElement;
		expect(c.closest('a')).toBeNull();
		expect(c.closest('code')).toBeNull();
	});
});

describe('nextTyping', () => {
	const a = (key: string) => ({ key, type: 'assistant', text: 'hi' });
	const live = { live: true, pinned: true };
	it('goes on when only tool rows and a turn marker arrive', () => {
		const now = [a('e1'), a('e2'), { key: 'e3', type: 'tool_started' }, { key: 'e4', type: 'turn_completed' }];
		expect(nextTyping('e2', ['e1', 'e2'], now, live)).toBe('e2');
	});
	it('ends on a newer reply (which types) and on a user message (which does not)', () => {
		expect(nextTyping('e2', ['e1', 'e2'], [a('e1'), a('e2'), a('e3')], live)).toBe('e3');
		expect(nextTyping('e2', ['e1', 'e2'], [a('e1'), a('e2'), { key: 'm3', type: 'user', text: 'x' }], live)).toBeNull();
	});
	it('ends when the row is gone, or the reader left the bottom', () => {
		expect(nextTyping('e2', ['e1', 'e2'], [a('e1')], live)).toBeNull();
		expect(nextTyping('e2', ['e1', 'e2'], [a('e1'), a('e2')], { live: true, pinned: false })).toBeNull();
	});
	it('starts nothing from nothing', () => {
		expect(nextTyping(null, ['e1'], [a('e1'), { key: 'e2', type: 'tool_started' }], live)).toBeNull();
	});
});
