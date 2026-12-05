// The palette (IMM-2802): the id list and its generated CSS, the cache, applyPalette and its font link, the inline
// script in app.html, and the palette store.
import { execFileSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { applyTheme } from './theme';
import { applyPalette, cachePalette, DEFAULT_PALETTE, fontsHref, isPalette, PALETTE_KEY, PALETTES, paletteInfo, readCachedPalette } from './palette';

const html = readFileSync('src/app.html', 'utf8');
const css = readFileSync('src/app.css', 'utf8');
const palettesCss = readFileSync('src/lib/palettes.css', 'utf8');
const IDS = PALETTES.map((p) => p.id);

const LIGHT_BAR = /<meta name="theme-color" content="(#[0-9a-f]{6})" media="\(prefers-color-scheme: light\)"/.exec(html)![1];
const DARK_BAR = /<meta name="theme-color" content="(#[0-9a-f]{6})" media="\(prefers-color-scheme: dark\)"/.exec(html)![1];
function freshDoc(): Document {
	const doc = document.implementation.createHTMLDocument('t');
	doc.head.innerHTML = `<meta name="theme-color" content="${LIGHT_BAR}" media="(prefers-color-scheme: light)"><meta name="theme-color" content="${DARK_BAR}" media="(prefers-color-scheme: dark)">`;
	return doc;
}
const bars = (doc: Document) => Array.from(doc.querySelectorAll('meta[name="theme-color"]')).map((m) => m.getAttribute('content'));

describe('the palette list', () => {
	it('has the 21 of the gallery, Baseline first and Zinc the default', () => {
		expect(PALETTES).toHaveLength(21);
		expect(new Set(IDS).size).toBe(21);
		expect(IDS[0]).toBe('baseline');
		expect(DEFAULT_PALETTE).toBe('zinc');
		expect(IDS).toContain(DEFAULT_PALETTE);
		expect(paletteInfo('zinc').name).toBe('Zinc');
	});

	it('has a css block for every palette but Baseline, which is app.css as it stands', () => {
		for (const id of IDS) {
			const has = palettesCss.includes(`:root[data-palette='${id}']`);
			expect(has, id).toBe(id !== 'baseline');
		}
		expect(palettesCss.match(/^:root\[data-palette=/gm)).toHaveLength(20);
	});

	it('answers a page with no data-palette with Zinc, and Soft no longer does', () => {
		expect(palettesCss).toMatch(/:root\[data-palette='zinc'\],\n:root:not\(\[data-palette\]\) \{/);
		expect(palettesCss.match(/:root:not\(\[data-palette\]\)/g)).toHaveLength(1);
		expect(palettesCss).toMatch(/:root\[data-palette='soft'\] \{/);
	});

	it('gives every block the colour, type and shape tokens, with a light and a dark half for colours', () => {
		const tokens = ['--page', '--surface', '--ink', '--accent', '--focus-ring', '--font-head', '--font-body', '--font-mono', '--radius-s', '--radius-m', '--radius-l', '--shadow-card', '--edge-width'];
		for (const b of palettesCss.split('\n/* ').slice(1)) {
			const name = b.split(' */')[0];
			for (const t of tokens) expect(b, `${name} ${t}`).toContain(`${t}:`);
			expect(b, name).toMatch(/--page: light-dark\(#[0-9a-f]{6}, #[0-9a-f]{6}\);/);
		}
	});

	// The ui test shards in CI copy only ui/ and proto/, so the gallery is not there; TestPaletteListsAgree (Go, repo root)
	// checks the same freshness against docs/design/theme-mockups/index.html on every run.
	it.skipIf(!existsSync('../docs/design/theme-mockups/index.html'))('is what scripts/gen-palettes.mjs writes from the gallery (not stale)', () => {
		const before = [readFileSync('src/lib/palettes.css', 'utf8'), readFileSync('src/lib/palettes.generated.ts', 'utf8')];
		execFileSync('node', ['scripts/gen-palettes.mjs']);
		expect([readFileSync('src/lib/palettes.css', 'utf8'), readFileSync('src/lib/palettes.generated.ts', 'utf8')]).toEqual(before);
	});

	it('has app.css defaults for every token a palette may override, so Baseline needs no block', () => {
		for (const t of ['--font-head', '--font-body', '--font-mono', '--edge-width', '--shadow-card', '--radius-s', '--radius-m', '--radius-l']) {
			expect(css, t).toMatch(new RegExp(`^\\t${t}:`, 'm'));
		}
	});
});

describe('isPalette', () => {
	it('accepts the 21 ids and nothing else', () => {
		for (const id of IDS) expect(isPalette(id)).toBe(true);
		for (const v of ['Soft', '', 'neon', null, undefined, 3]) expect(isPalette(v)).toBe(false);
	});
});

describe('the cache', () => {
	beforeEach(() => localStorage.clear());

	it('round trips a palette and reads the default when empty or not a palette', () => {
		expect(readCachedPalette()).toBe('zinc');
		cachePalette('terminal');
		expect(readCachedPalette()).toBe('terminal');
		localStorage.setItem(PALETTE_KEY, 'neon');
		expect(readCachedPalette()).toBe('zinc');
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
		expect(readCachedPalette(boom)).toBe('zinc');
		expect(() => cachePalette('rose', boom)).not.toThrow();
	});
});

describe('applyPalette and the font link', () => {
	it('sets data-palette', () => {
		const doc = freshDoc();
		applyPalette('nordic', doc);
		expect(doc.documentElement.getAttribute('data-palette')).toBe('nordic');
	});

	it('points the theme-color metas at the palette page colours, and a forced mode at its own', () => {
		const doc = freshDoc();
		const rose = paletteInfo('rose').page;
		applyPalette('rose', doc);
		expect(bars(doc)).toEqual(rose);
		applyTheme('dark', doc);
		expect(bars(doc)).toEqual([rose[1], rose[1]]);
		applyPalette('nordic', doc);
		expect(bars(doc)).toEqual([paletteInfo('nordic').page[1], paletteInfo('nordic').page[1]]);
		applyTheme('system', doc);
		expect(bars(doc)).toEqual(paletteInfo('nordic').page);
		applyPalette('baseline', doc);
		expect(bars(doc)).toEqual([LIGHT_BAR, DARK_BAR]);
	});

	it('loads only the chosen palette fonts, from Google Fonts, in one link that is replaced', () => {
		const doc = freshDoc();
		applyPalette('soft', doc);
		let links = doc.head.querySelectorAll('link[rel="stylesheet"]');
		expect(links).toHaveLength(1);
		const href = (links[0] as HTMLLinkElement).href;
		expect(href).toMatch(/^https:\/\/fonts\.googleapis\.com\/css2\?/);
		expect(href).toContain('family=Figtree:wght@400;500;600;700');
		expect(href).toContain('family=Fira+Mono:wght@400;500;600;700');
		expect(href).toContain('display=swap');
		expect(href).not.toContain('Lora');

		applyPalette('rose', doc);
		links = doc.head.querySelectorAll('link[rel="stylesheet"]');
		expect(links).toHaveLength(1);
		expect((links[0] as HTMLLinkElement).href).toContain('family=Lora');
		expect((links[0] as HTMLLinkElement).href).not.toContain('Figtree');
	});

	it('does not re-add a link for the same palette, and removes it for the system-font Baseline', () => {
		const doc = freshDoc();
		applyPalette('soft', doc);
		const first = doc.getElementById('palette-fonts');
		applyPalette('soft', doc);
		expect(doc.getElementById('palette-fonts')).toBe(first);
		applyPalette('baseline', doc);
		expect(doc.getElementById('palette-fonts')).toBeNull();
		expect(doc.documentElement.getAttribute('data-palette')).toBe('baseline');
	});

	it('every palette with web fonts has a fallback system stack in every font token', () => {
		for (const b of palettesCss.split('\n/* ').slice(1)) {
			for (const m of b.matchAll(/--font-(head|body|mono): ([^;]+);/g)) {
				expect(m[2], b.split(' */')[0]).toMatch(/(system-ui|ui-monospace), (sans-serif|monospace)$/);
			}
		}
		expect(fontsHref('baseline')).toBeUndefined();
		expect(fontsHref('amber')).toContain('family=IBM+Plex+Mono');
		expect(fontsHref('zinc')).toContain('family=Geist+Mono:wght@400;500;600;700');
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
	it('applies a cached palette id before first paint, as applyPalette does for the attribute', () => {
		for (const id of IDS) {
			const got = runInline({ getItem: (k) => (k === PALETTE_KEY ? id : null) });
			const want = freshDoc();
			applyPalette(id, want);
			expect(got.documentElement.getAttribute('data-palette'), id).toBe(want.documentElement.getAttribute('data-palette'));
		}
	});

	it('leaves no data-palette (so the page is Zinc) for nothing cached, a throwing store or no store', () => {
		for (const c of [{ getItem: () => null }, { getItem: () => '' }, 'throws', 'missing'] as const) {
			expect(runInline(c).documentElement.hasAttribute('data-palette'), JSON.stringify(c)).toBe(false);
		}
	});

	it('ignores a cached id that is not one of the 21, shaped like an id or not', () => {
		for (const bad of ['neon', 'Soft', '', 'constructor', 'hasOwnProperty', '__proto__', '"><script>']) {
			const doc = runInline({ getItem: (k) => (k === PALETTE_KEY ? bad : null) });
			expect(doc.documentElement.hasAttribute('data-palette'), bad).toBe(false);
			// ...and the bars are Zinc's, the page's palette.
			expect(bars(doc), bad).toEqual(paletteInfo('zinc').page);
		}
	});

	it('still applies the theme after the palette', () => {
		const both = runInline({ getItem: (k) => (k === PALETTE_KEY ? 'terminal' : 'dark') });
		expect(both.documentElement.getAttribute('data-palette')).toBe('terminal');
		expect(both.documentElement.getAttribute('data-theme')).toBe('dark');
	});

	it('sets the theme-color metas from the palette page colours, as applyPalette and applyTheme do', () => {
		for (const id of IDS) {
			for (const theme of [null, 'light', 'dark'] as const) {
				const got = runInline({ getItem: (k) => (k === PALETTE_KEY ? id : k === 'huddle.theme' ? theme : null) });
				const want = freshDoc();
				applyPalette(id, want);
				applyTheme(theme ?? 'system', want);
				expect(bars(got), `${id} ${theme}`).toEqual(bars(want));
			}
		}
	});

	it('carries the same page colour per palette as the generated list', () => {
		const src = /<script>([\s\S]*?)<\/script>/.exec(html)![1];
		const map = Object.fromEntries([...src.matchAll(/'([a-z-]+)': \['(#[0-9a-f]{6})', '(#[0-9a-f]{6})'\]/g)].map((m) => [m[1], [m[2], m[3]]]));
		expect(Object.keys(map)).toEqual(IDS);
		for (const p of PALETTES) expect(map[p.id], p.id).toEqual(p.page);
	});

	it('uses the same storage key as palette.ts', () => {
		expect(/<script>([\s\S]*?)<\/script>/.exec(html)![1]).toContain(`'${PALETTE_KEY}'`);
	});
});

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMySettings: vi.fn(), patchMySettings: vi.fn() };
});

describe('paletteStore', () => {
	async function fresh() {
		vi.resetModules();
		localStorage.clear();
		document.documentElement.removeAttribute('data-palette');
		const api = await import('$lib/api');
		const { paletteStore } = await import('./palette.svelte');
		return { paletteStore, get: vi.mocked(api.getMySettings), patch: vi.mocked(api.patchMySettings) };
	}

	it('starts on the cache, or Zinc', async () => {
		const { paletteStore } = await fresh();
		expect(paletteStore.current).toBe('zinc');
		localStorage.setItem(PALETTE_KEY, 'forest');
		vi.resetModules();
		expect((await import('./palette.svelte')).paletteStore.current).toBe('forest');
	});

	it('load applies and caches the server palette, and loads the chosen fonts even with no cache', async () => {
		const { paletteStore, get } = await fresh();
		get.mockResolvedValue({ palette: 'ocean' } as never);
		await paletteStore.load();
		expect(paletteStore.current).toBe('ocean');
		expect(document.documentElement.getAttribute('data-palette')).toBe('ocean');
		expect(localStorage.getItem(PALETTE_KEY)).toBe('ocean');
		expect(document.getElementById('palette-fonts')?.getAttribute('href')).toContain('Manrope');
	});

	it('load keeps the cached palette when the settings cannot be read or hold an unknown id', async () => {
		const { paletteStore, get } = await fresh();
		get.mockRejectedValue(new Error('offline'));
		await paletteStore.load();
		expect(paletteStore.current).toBe('zinc');
		get.mockResolvedValue({ palette: 'neon' } as never);
		await paletteStore.load();
		expect(paletteStore.current).toBe('zinc');
	});

	it('set applies at once, saves only the palette and caches it', async () => {
		const { paletteStore, patch } = await fresh();
		patch.mockImplementation((async (_c: unknown, i: { palette: string }) => ({ palette: i.palette })) as never);
		const done = paletteStore.set('terminal');
		expect(document.documentElement.getAttribute('data-palette')).toBe('terminal');
		await done;
		expect(patch).toHaveBeenCalledWith(undefined, { palette: 'terminal' });
		expect(localStorage.getItem(PALETTE_KEY)).toBe('terminal');
	});

	it('a failed save puts the last confirmed palette back and throws', async () => {
		const { paletteStore, get, patch } = await fresh();
		get.mockResolvedValue({ palette: 'nordic' } as never);
		await paletteStore.load();
		patch.mockRejectedValue(new Error('500'));
		await expect(paletteStore.set('rose')).rejects.toThrow('500');
		expect(paletteStore.current).toBe('nordic');
		expect(document.documentElement.getAttribute('data-palette')).toBe('nordic');
	});

	it('a choice made while load is reading survives the read, which is the old value', async () => {
		const { paletteStore, get, patch } = await fresh();
		let answer: (v: never) => void = () => {};
		get.mockImplementationOnce((() => new Promise((res) => (answer = res))) as never);
		patch.mockImplementation((async (_c: unknown, i: { palette: string }) => ({ palette: i.palette })) as never);
		const loading = paletteStore.load();
		await paletteStore.set('terminal');
		answer({ palette: 'nordic' } as never);
		await loading;
		expect(paletteStore.current).toBe('terminal');
		expect(document.documentElement.getAttribute('data-palette')).toBe('terminal');
		expect(localStorage.getItem(PALETTE_KEY)).toBe('terminal');
		// The old read must not become the value a failed save falls back to either.
		patch.mockRejectedValue(new Error('500'));
		await expect(paletteStore.set('rose')).rejects.toThrow('500');
		expect(paletteStore.current).toBe('terminal');
	});

	it('the theme store has the same guard: a mode chosen while its load is reading survives the read', async () => {
		const { get, patch } = await fresh();
		const { themeStore } = await import('./theme.svelte');
		let answer: (v: never) => void = () => {};
		get.mockImplementationOnce((() => new Promise((res) => (answer = res))) as never);
		patch.mockImplementation((async (_c: unknown, i: { theme: string }) => ({ theme: i.theme })) as never);
		const loading = themeStore.load();
		await themeStore.set('dark');
		answer({ theme: 'light' } as never);
		await loading;
		expect(themeStore.current).toBe('dark');
		expect(document.documentElement.getAttribute('data-theme')).toBe('dark');
		document.documentElement.removeAttribute('data-theme');
	});

	it('themeStore and paletteStore share one GET /me/settings when both load at once', async () => {
		const { paletteStore, get } = await fresh();
		const { themeStore } = await import('./theme.svelte');
		get.mockClear();
		get.mockResolvedValue({ palette: 'ocean', theme: 'dark' } as never);
		await Promise.all([themeStore.load(), paletteStore.load()]);
		expect(get).toHaveBeenCalledTimes(1);
		expect(paletteStore.current).toBe('ocean');
		expect(themeStore.current).toBe('dark');
		// Nothing is cached once it settles: a later load reads again.
		await paletteStore.load();
		expect(get).toHaveBeenCalledTimes(2);
		document.documentElement.removeAttribute('data-theme');
	});

	it('an older save settling late cannot undo a newer choice', async () => {
		const { paletteStore, patch } = await fresh();
		let failFirst: (e: Error) => void = () => {};
		patch.mockImplementationOnce((() => new Promise((_, rej) => (failFirst = rej))) as never);
		patch.mockImplementationOnce((async (_c: unknown, i: { palette: string }) => ({ palette: i.palette })) as never);
		const first = paletteStore.set('solar');
		await paletteStore.set('sunset');
		failFirst(new Error('late'));
		await first;
		expect(paletteStore.current).toBe('sunset');
	});
});
