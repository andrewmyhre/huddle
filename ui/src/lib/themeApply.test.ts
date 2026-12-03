// The theme choice (IMM-2710): applyTheme and the cache in theme.ts, and the inline script in app.html that applies
// the cache before first paint. The script is read out of app.html and run, so a change to either shows here.
import { readFileSync } from 'node:fs';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { applyPalette, paletteInfo } from './palette';
import { applyTheme, cacheTheme, isTheme, readCachedTheme, THEME_KEY, THEMES, type Theme } from './theme';

const html = readFileSync('src/app.html', 'utf8');
const css = readFileSync('src/app.css', 'utf8');
const LIGHT_BAR = /<meta name="theme-color" content="(#[0-9a-f]{6})" media="\(prefers-color-scheme: light\)"/.exec(html)![1];
const DARK_BAR = /<meta name="theme-color" content="(#[0-9a-f]{6})" media="\(prefers-color-scheme: dark\)"/.exec(html)![1];

function freshDoc(): Document {
	const doc = document.implementation.createHTMLDocument('t');
	doc.head.innerHTML = `<meta name="theme-color" content="${LIGHT_BAR}" media="(prefers-color-scheme: light)"><meta name="theme-color" content="${DARK_BAR}" media="(prefers-color-scheme: dark)">`;
	return doc;
}
const bars = (doc: Document) => Array.from(doc.querySelectorAll('meta[name="theme-color"]')).map((m) => m.getAttribute('content'));

describe('applyTheme', () => {
	it('light and dark set data-theme and point both bars at that mode', () => {
		const doc = freshDoc();
		applyTheme('dark', doc);
		expect(doc.documentElement.getAttribute('data-theme')).toBe('dark');
		expect(bars(doc)).toEqual([DARK_BAR, DARK_BAR]);
		applyTheme('light', doc);
		expect(doc.documentElement.getAttribute('data-theme')).toBe('light');
		expect(bars(doc)).toEqual([LIGHT_BAR, LIGHT_BAR]);
	});

	it('system removes the attribute and puts each bar back on its own mode', () => {
		const doc = freshDoc();
		applyTheme('dark', doc);
		applyTheme('system', doc);
		expect(doc.documentElement.hasAttribute('data-theme')).toBe(false);
		expect(bars(doc)).toEqual([LIGHT_BAR, DARK_BAR]);
	});

	it('the bars match each mode --page in app.css', () => {
		expect(css).toContain(`--page: light-dark(${LIGHT_BAR}, ${DARK_BAR});`);
	});
});

describe('the cache', () => {
	beforeEach(() => localStorage.clear());

	it('round trips a theme and reads system when empty', () => {
		expect(readCachedTheme()).toBe('system');
		for (const t of THEMES) {
			cacheTheme(t);
			expect(readCachedTheme()).toBe(t);
		}
	});

	it('ignores a value that is not a theme', () => {
		localStorage.setItem(THEME_KEY, 'sepia');
		expect(readCachedTheme()).toBe('system');
		expect(isTheme('Dark')).toBe(false);
		expect(isTheme(undefined)).toBe(false);
	});

	it('survives a store that throws', () => {
		const boom = {
			getItem: () => {
				throw new Error('blocked');
			},
			setItem: () => {
				throw new Error('blocked');
			}
		};
		expect(readCachedTheme(boom)).toBe('system');
		expect(() => cacheTheme('dark', boom)).not.toThrow();
	});
});

// Run the real inline script against a fake document and store.
function runInline(store: { getItem: (k: string) => string | null } | 'throws' | 'missing'): Document {
	const src = /<script>([\s\S]*?)<\/script>/.exec(html)![1];
	const doc = freshDoc();
	const ls =
		store === 'missing'
			? undefined
			: store === 'throws'
				? {
						getItem: () => {
							throw new Error('SecurityError');
						}
					}
				: store;
	new Function('document', 'localStorage', src)(doc, ls);
	return doc;
}

describe('the inline script in app.html', () => {
	it('applies a cached light or dark exactly as applyTheme does', () => {
		for (const t of ['light', 'dark'] as const) {
			const got = runInline({ getItem: (k) => (k === THEME_KEY ? t : null) });
			// With no palette cached the page is Soft, so the bars are Soft's page colours (IMM-2802).
			const want = freshDoc();
			applyPalette('soft', want);
			applyTheme(t, want);
			expect(got.documentElement.getAttribute('data-theme')).toBe(t);
			expect(bars(got)).toEqual(bars(want));
		}
	});

	it('leaves the page on the system for system, nothing cached, a bad value, a throwing store or no store', () => {
		const cases: Array<Parameters<typeof runInline>[0]> = [
			{ getItem: () => 'system' },
			{ getItem: () => null },
			{ getItem: () => 'sepia' },
			{ getItem: () => '' },
			'throws',
			'missing'
		];
		for (const c of cases) {
			const doc = runInline(c);
			expect(doc.documentElement.hasAttribute('data-theme'), JSON.stringify(c)).toBe(false);
			// Not forced: each bar is its own mode's colour of the palette in use, Soft with none cached (IMM-2802).
			expect(bars(doc)).toEqual(paletteInfo('soft').page);
		}
	});

	it('uses the same storage key and values as theme.ts', () => {
		const src = /<script>([\s\S]*?)<\/script>/.exec(html)![1];
		expect(src).toContain(`'${THEME_KEY}'`);
		const accepted = ([...src.matchAll(/t === '(\w+)'/g)].map((m) => m[1]) as string[]).filter((v, i, a) => a.indexOf(v) === i).sort();
		expect(accepted).toEqual((THEMES as readonly Theme[]).filter((t) => t !== 'system').sort());
	});

	it('is the only inline script, and sits after the theme-color metas it rewrites', () => {
		expect(html.match(/<script>/g)).toHaveLength(1);
		expect(html.indexOf('<script>')).toBeGreaterThan(html.lastIndexOf('<meta name="theme-color"'));
	});
});

describe('the store', () => {
	beforeEach(() => {
		localStorage.clear();
		document.documentElement.removeAttribute('data-theme');
		vi.resetModules();
	});

	async function load(settings: { get?: () => Promise<unknown>; patch?: (i: unknown) => Promise<unknown> }) {
		vi.resetModules();
		vi.doMock('$lib/api', () => ({
			getMySettings: settings.get ?? (async () => ({ theme: 'system' })),
			patchMySettings: (_c: unknown, i: unknown) => (settings.patch ?? (async (x: unknown) => ({ theme: (x as { theme: string }).theme })))(i)
		}));
		return (await import('./theme.svelte')).themeStore;
	}

	it('load applies the server value over the cache and caches it', async () => {
		localStorage.setItem(THEME_KEY, 'light');
		const store = await load({ get: async () => ({ theme: 'dark' }) });
		expect(store.current).toBe('light');
		await store.load();
		expect(store.current).toBe('dark');
		expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
		expect(localStorage.getItem(THEME_KEY)).toBe('dark');
	});

	it('load keeps what is applied when the settings cannot be read, or the value is unknown', async () => {
		localStorage.setItem(THEME_KEY, 'dark');
		const store = await load({ get: async () => Promise.reject(new Error('401')) });
		await store.load();
		expect(store.current).toBe('dark');
		const odd = await load({ get: async () => ({ theme: 'sepia' }) });
		await odd.load();
		expect(odd.current).toBe('dark');
	});

	it('set applies at once, before the save answers, then keeps it', async () => {
		let release!: (v: unknown) => void;
		const store = await load({ patch: () => new Promise((r) => (release = r)) });
		const done = store.set('dark');
		expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
		expect(localStorage.getItem(THEME_KEY)).toBe('dark');
		release({ theme: 'dark' });
		await done;
		expect(store.current).toBe('dark');
	});

	it('set puts the previous theme back when the save fails', async () => {
		localStorage.setItem(THEME_KEY, 'light');
		const store = await load({ patch: async () => Promise.reject(new Error('500')) });
		await expect(store.set('dark')).rejects.toThrow('500');
		expect(store.current).toBe('light');
		expect(document.documentElement.getAttribute('data-theme')).toBe('light');
		expect(localStorage.getItem(THEME_KEY)).toBe('light');
	});

	it('set to system removes the attribute', async () => {
		localStorage.setItem(THEME_KEY, 'dark');
		document.documentElement.setAttribute('data-theme', 'dark');
		const store = await load({});
		await store.set('system');
		expect(document.documentElement.hasAttribute('data-theme')).toBe(false);
	});

	// Overlapping saves (IMM-2710 review): A is system -> light, B is light -> dark.
	function deferred() {
		let resolve!: (v: unknown) => void;
		let reject!: (e: unknown) => void;
		const p = new Promise((res, rej) => ((resolve = res), (reject = rej)));
		return { p, resolve, reject };
	}
	async function overlapStore() {
		const calls: Array<ReturnType<typeof deferred>> = [];
		const store = await load({ patch: () => { const d = deferred(); calls.push(d); return d.p; } });
		return { store, calls };
	}

	it('A fails while B is in flight, then B succeeds: the page ends on B and nothing reverts', async () => {
		const { store, calls } = await overlapStore();
		const a = store.set('light');
		const b = store.set('dark');
		calls[0].reject(new Error('500'));
		await a; // superseded: settles quietly
		expect(store.current).toBe('dark');
		expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
		expect(store.saving).toBe(true);
		calls[1].resolve({ theme: 'dark' });
		await b;
		expect(store.current).toBe('dark');
		expect(store.saving).toBe(false);
	});

	it('A succeeds, then B fails: it falls back to what the server confirmed (A), not the value before A', async () => {
		const { store, calls } = await overlapStore();
		const a = store.set('light');
		const b = store.set('dark');
		calls[0].resolve({ theme: 'light' });
		await a;
		expect(store.current).toBe('dark');
		calls[1].reject(new Error('500'));
		await expect(b).rejects.toThrow('500');
		expect(store.current).toBe('light');
		expect(document.documentElement.getAttribute('data-theme')).toBe('light');
		expect(store.saving).toBe(false);
	});

	it('saving stays true until the latest call finishes, even if an older one settles last', async () => {
		const { store, calls } = await overlapStore();
		const a = store.set('light');
		const b = store.set('dark');
		calls[1].resolve({ theme: 'dark' });
		await b;
		expect(store.saving).toBe(true);
		calls[0].resolve({ theme: 'light' });
		await a;
		expect(store.current).toBe('dark');
		expect(store.saving).toBe(false);
	});

	it('an older save answering with a different theme does not overwrite a newer choice', async () => {
		const { store, calls } = await overlapStore();
		const a = store.set('light');
		const b = store.set('dark');
		calls[0].resolve({ theme: 'system' });
		await a;
		expect(store.current).toBe('dark');
		expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
		calls[1].resolve({ theme: 'dark' });
		await b;
	});
});
