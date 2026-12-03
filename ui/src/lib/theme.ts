/**
 * The colour theme (IMM-2710). The user's choice is stored on the server (user setting `theme`, so it follows them
 * across devices) and applied here: `light` and `dark` set data-theme on <html> (app.css then forces that half of
 * every `light-dark()` token and `color-scheme`), `system` removes the attribute so the device's own setting decides
 * again. The two theme-color metas in app.html carry each mode's --page; a forced theme points both at its own, so the
 * browser bar matches the page whatever the device says, and `system` puts them back.
 *
 * The last applied value is cached in localStorage so the next load paints the right theme before the settings
 * arrive. That is a cache only: the server's value wins and replaces it (themeStore.load). app.html carries a small
 * inline script that reads the cache before first paint; THEME_KEY and the values are repeated there, and
 * theme.test.ts runs that script against this module.
 */

export const THEMES = ['system', 'light', 'dark'] as const;
export type Theme = (typeof THEMES)[number];

export const DEFAULT_THEME: Theme = 'system';

/** localStorage key of the cache. */
export const THEME_KEY = 'huddle.theme';

/** Whether `v` is one of the three themes. */
export function isTheme(v: unknown): v is Theme {
	return typeof v === 'string' && (THEMES as readonly string[]).includes(v);
}

/** The cached theme, or `system` if there is none, it is not a theme, or storage throws. */
export function readCachedTheme(storage: Pick<Storage, 'getItem'> | undefined = safeStorage()): Theme {
	try {
		const v = storage?.getItem(THEME_KEY);
		return isTheme(v) ? v : DEFAULT_THEME;
	} catch {
		return DEFAULT_THEME;
	}
}

/** Remember `theme` for the next load's first paint. A blocked store is ignored: the server setting is the truth. */
export function cacheTheme(theme: Theme, storage: Pick<Storage, 'setItem'> | undefined = safeStorage()): void {
	try {
		storage?.setItem(THEME_KEY, theme);
	} catch {
		// Private mode or a full store: the next load just starts from the device's setting.
	}
}

function safeStorage(): Storage | undefined {
	try {
		return typeof localStorage === 'undefined' ? undefined : localStorage;
	} catch {
		return undefined;
	}
}

const META = 'meta[name="theme-color"]';

/**
 * Put `theme` on the document: the attribute, and the theme-color metas. Each meta's own value is kept in
 * data-system-content the first time, so `system` can put it back and a forced theme can read the other mode's.
 */
export function applyTheme(theme: Theme, doc: Document = document): void {
	const root = doc.documentElement;
	if (theme === 'system') root.removeAttribute('data-theme');
	else root.setAttribute('data-theme', theme);
	applyBars(doc);
}

/**
 * Point the theme-color metas at the right colour for the mode on <html> (data-theme): each meta's own value
 * (data-system-content) for `system`, and the forced mode's for light or dark. The own values are the markup's the first
 * time, and the chosen palette's page colours after that (applyPalette, IMM-2802), so the bar follows both choices.
 */
export function applyBars(doc: Document = document): void {
	const mode = doc.documentElement.getAttribute('data-theme');
	const metas = Array.from(doc.querySelectorAll<HTMLMetaElement>(META));
	for (const m of metas) if (!m.hasAttribute('data-system-content')) m.setAttribute('data-system-content', m.getAttribute('content') ?? '');
	const forced = mode === 'light' || mode === 'dark' ? metas.find((m) => (m.getAttribute('media') ?? '').includes(`(prefers-color-scheme: ${mode})`)) : undefined;
	for (const m of metas) {
		m.setAttribute('content', forced ? (forced.getAttribute('data-system-content') ?? '') : (m.getAttribute('data-system-content') ?? ''));
	}
}
