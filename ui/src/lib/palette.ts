/**
 * The palette (IMM-2802): the colours, type, radius and shadow of the UI, one of the 21 in the theme gallery
 * (docs/design/theme-mockups/). It is separate from the light, dark or system mode (theme.ts, IMM-2710): a person picks
 * a palette AND a mode, and every palette defines both halves of its colours with `light-dark()`.
 *
 * The choice is stored on the server (user setting `palette`, so it follows them across devices) and applied here by
 * putting data-palette on <html>; palettes.css (generated from the gallery by scripts/gen-palettes.mjs) has one block
 * per palette. `baseline` is the palette app.css had before the picker and has no block: it is app.css itself. With no
 * data-palette at all the page is Zinc, the default. The last applied id is cached in localStorage so the next load
 * paints it before the settings arrive; app.html carries the inline script that reads it, and palette.test.ts runs
 * that script against this module.
 *
 * The theme-color metas (the browser bar) follow the palette's page colour in each mode, and the forced mode if there
 * is one (theme.ts applyBars). app.html's script sets the same from its own copy of the page colours.
 *
 * Web fonts: a palette's families come from Google Fonts, loaded only for the palette in use, by one <link> that is
 * replaced when the palette changes. Every palette's font tokens end in a system stack, so a blocked or slow font
 * falls back to it (`display=swap`). docs/ui-csp.md has the two hosts.
 */
import { PALETTE_LIST, type PaletteInfo } from './palettes.generated';
import { applyBars } from './theme';

export type { PaletteInfo };
export const PALETTES: readonly PaletteInfo[] = PALETTE_LIST;
export type PaletteId = string;

export const DEFAULT_PALETTE: PaletteId = 'zinc';

/** localStorage key of the cache. */
export const PALETTE_KEY = 'huddle.palette';

/** Whether `v` is the id of one of the 21 palettes. */
export function isPalette(v: unknown): v is PaletteId {
	return typeof v === 'string' && PALETTES.some((p) => p.id === v);
}

export function paletteInfo(id: PaletteId): PaletteInfo {
	return PALETTES.find((p) => p.id === id) ?? PALETTES.find((p) => p.id === DEFAULT_PALETTE)!;
}

/** The cached palette, or the default if there is none, it is not a palette, or storage throws. */
export function readCachedPalette(storage: Pick<Storage, 'getItem'> | undefined = safeStorage()): PaletteId {
	try {
		const v = storage?.getItem(PALETTE_KEY);
		return isPalette(v) ? v : DEFAULT_PALETTE;
	} catch {
		return DEFAULT_PALETTE;
	}
}

/** Remember `id` for the next load's first paint. A blocked store is ignored: the server setting is the truth. */
export function cachePalette(id: PaletteId, storage: Pick<Storage, 'setItem'> | undefined = safeStorage()): void {
	try {
		storage?.setItem(PALETTE_KEY, id);
	} catch {
		// Private mode or a full store: the next load just starts from the default.
	}
}

function safeStorage(): Storage | undefined {
	try {
		return typeof localStorage === 'undefined' ? undefined : localStorage;
	} catch {
		return undefined;
	}
}

/** The Google Fonts stylesheet URL for `id`'s families, or undefined if it uses only system fonts. */
export function fontsHref(id: PaletteId): string | undefined {
	const fonts = paletteInfo(id).fonts;
	if (fonts.length === 0) return undefined;
	const families = fonts.map((f) => `family=${encodeURIComponent(f).replace(/%20/g, '+')}:wght@400;500;600;700`);
	return `https://fonts.googleapis.com/css2?${families.join('&')}&display=swap`;
}

const FONT_LINK_ID = 'palette-fonts';

/**
 * Put `id` on the document: the attribute, the theme-color metas, and the one font stylesheet link. The link is removed for a palette with
 * system fonts only and replaced, never added to, when the palette changes, so only the chosen palette's fonts load.
 */
export function applyPalette(id: PaletteId, doc: Document = document): void {
	doc.documentElement.setAttribute('data-palette', id);
	const page = paletteInfo(id).page;
	for (const m of Array.from(doc.querySelectorAll<HTMLMetaElement>('meta[name="theme-color"]'))) {
		m.setAttribute('data-system-content', page[(m.getAttribute('media') ?? '').includes('(prefers-color-scheme: dark)') ? 1 : 0]);
	}
	applyBars(doc);
	const href = fontsHref(id);
	const existing = doc.getElementById(FONT_LINK_ID);
	if (!href) {
		existing?.remove();
		return;
	}
	if (existing?.getAttribute('href') === href) return;
	existing?.remove();
	const link = doc.createElement('link');
	link.id = FONT_LINK_ID;
	link.rel = 'stylesheet';
	link.href = href;
	doc.head.appendChild(link);
}
