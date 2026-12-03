// The light and dark palettes in app.css (IMM-2595): every colour token has a value in both modes, every
// text and control pair meets WCAG AA in both, and components paint with tokens, not hex colours.
// app.css sets `color-scheme: light dark`, which follows the system setting, and data-theme on <html> forces one (IMM-2710).
// Vitest runs from ui/, so paths are relative to it (as in manifest.test.ts).
import { readFileSync, readdirSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

const css = readFileSync('src/app.css', 'utf8');

function block(src: string, start: number): string {
	const open = src.indexOf('{', start);
	let depth = 0;
	for (let i = open; i < src.length; i++) {
		if (src[i] === '{') depth++;
		if (src[i] === '}' && --depth === 0) return src.slice(open + 1, i);
	}
	throw new Error('unbalanced braces');
}

// Split a value's top-level arguments: `light-dark(rgba(0, 0, 0, 0.4), #fff)` has two, not five.
function splitArgs(inner: string): string[] {
	const out: string[] = [];
	let depth = 0;
	let cur = '';
	for (const ch of inner) {
		if (ch === '(') depth++;
		if (ch === ')') depth--;
		if (ch === ',' && depth === 0) {
			out.push(cur.trim());
			cur = '';
		} else cur += ch;
	}
	out.push(cur.trim());
	return out;
}

// One `--token: value;` per declaration. A `light-dark(a, b)` value is a light half and a dark half; a plain value
// reads the same in both modes.
function tokenPair(body: string): { light: Record<string, string>; dark: Record<string, string>; declared: string[] } {
	const light: Record<string, string> = {};
	const dark: Record<string, string> = {};
	const declared: string[] = [];
	for (const m of body.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) {
		const name = m[1];
		const v = m[2].trim();
		declared.push(name);
		const ld = /^light-dark\((.*)\)$/s.exec(v);
		if (ld) {
			const [l, d, ...rest] = splitArgs(ld[1]);
			if (rest.length || d === undefined) throw new Error(`${name}: light-dark() takes two values`);
			light[name] = l;
			dark[name] = d;
		} else {
			light[name] = v;
			dark[name] = v;
		}
	}
	return { light, dark, declared };
}

function luminance(hex: string): number {
	const h = hex.replace('#', '');
	const full = h.length === 3 ? [...h].map((c) => c + c).join('') : h;
	const [r, g, b] = [0, 2, 4].map((i) => parseInt(full.slice(i, i + 2), 16) / 255);
	const lin = (c: number) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
	return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}

function contrast(a: string, b: string): number {
	const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
	return (hi + 0.05) / (lo + 0.05);
}

// The palette is one :root block of `light-dark(light, dark)` tokens (IMM-2710): which half a token takes is decided
// by `color-scheme`, so the system setting and a forced theme share one set of values.
const rootBody = block(css, css.indexOf(':root {'));
const { light, dark, declared } = tokenPair(rootBody);

const HEX = /^#[0-9a-f]{3,6}$/i;
const COLOUR = /^(#[0-9a-f]{3,8}|rgba?\()/i;
const colourTokens = Object.keys(light).filter((k) => COLOUR.test(light[k]));

type Pair = { fg: string; bg: string; min: number; kind: 'text' | 'ui' };
const SURFACES = ['--page', '--surface', '--surface-raised'];
const TONES = Object.keys(light).filter((k) => k.startsWith('--tone-'));
const pairs: Pair[] = [];
for (const bg of SURFACES) {
	for (const fg of ['--ink', '--ink-dim', '--accent-text', '--red']) pairs.push({ fg, bg, min: 4.5, kind: 'text' });
	for (const fg of ['--border', '--focus-ring']) pairs.push({ fg, bg, min: 3, kind: 'ui' });
}
for (const bg of SURFACES) for (const fg of TONES) pairs.push({ fg, bg, min: 4.5, kind: 'text' });
pairs.push({ fg: '--text-on-accent', bg: '--accent', min: 4.5, kind: 'text' });
pairs.push({ fg: '--text-on-accent', bg: '--accent-hover', min: 4.5, kind: 'text' });
pairs.push({ fg: '--text-on-red', bg: '--red-solid', min: 4.5, kind: 'text' });
pairs.push({ fg: '--accent', bg: '--page', min: 3, kind: 'ui' });

function ratio(mode: Record<string, string>, p: Pair): number {
	return contrast(mode[p.fg], mode[p.bg]);
}

// THEME_TABLE=1 pnpm exec vitest run src/lib/theme.test.ts prints the PR's contrast table.
if (process.env.THEME_TABLE) {
	for (const p of pairs) {
		process.stdout.write(`| ${p.fg} on ${p.bg} | ${p.kind} ${p.min}:1 | ${ratio(light, p).toFixed(2)} | ${ratio(dark, p).toFixed(2)} |` + '\n');
	}
}

describe('theme tokens', () => {
	it('light mode: --ink reads on --surface', () => {
		expect(contrast(light['--ink'], light['--surface'])).toBeGreaterThanOrEqual(4.5);
	});

	it('night mode redefines --surface and --ink', () => {
		expect(dark['--surface']).toMatch(HEX);
		expect(dark['--ink']).toMatch(HEX);
		expect(dark['--surface']).not.toBe(light['--surface']);
		expect(dark['--ink']).not.toBe(light['--ink']);
	});

	it('night mode: --ink and the default light text both read on --surface', () => {
		expect(contrast(dark['--ink'], dark['--surface'])).toBeGreaterThanOrEqual(4.5);
		// The browser's default night-mode text is close to white.
		expect(contrast('#ffffff', dark['--surface'])).toBeGreaterThanOrEqual(4.5);
	});

	it('the palette is a full set, not a handful of overrides', () => {
		for (const t of ['--page', '--surface', '--surface-raised', '--ink', '--ink-dim', '--border', '--divider', '--accent', '--accent-hover', '--text-on-accent', '--accent-text', '--focus-ring', '--red', '--red-solid', '--text-on-red', '--scrim', '--shadow', '--hover', '--selected']) {
			expect(light[t], t).toBeDefined();
		}
		expect(colourTokens.length).toBeGreaterThanOrEqual(28);
	});

	it('every colour token has a light value and a dark value', () => {
		for (const t of colourTokens) {
			expect(light[t], `${t} has no light value`).toMatch(COLOUR);
			expect(dark[t], `${t} has no night-mode value`).toMatch(COLOUR);
		}
	});

	it('there is one palette: each token is declared once and no hand-kept dark copy exists', () => {
		// A second declaration of a token (a media block, an attribute block) is a second source that can drift.
		expect(new Set(declared).size).toBe(declared.length);
		for (const t of declared) expect(css.split(new RegExp(`${t}\\s*:`)).length - 1, t).toBe(1);
		expect(css).not.toMatch(/@media\s*\(prefers-color-scheme/);
	});

	it('the system setting follows color-scheme and the user choice forces one half', () => {
		expect(block(css, css.indexOf(':root {'))).toMatch(/color-scheme:\s*light dark;/);
		expect(block(css, css.indexOf(":root[data-theme='light']"))).toMatch(/color-scheme:\s*light;/);
		expect(block(css, css.indexOf(":root[data-theme='dark']"))).toMatch(/color-scheme:\s*dark;/);
		// Nothing but color-scheme in the forced rules: the palette is not repeated there.
		for (const sel of ['light', 'dark']) {
			expect(block(css, css.indexOf(`:root[data-theme='${sel}']`)).replace(/\s+/g, '')).toBe(`color-scheme:${sel};`);
		}
	});

	it('--page is explicit, not the browser Canvas', () => {
		expect(light['--page']).toMatch(HEX);
		expect(dark['--page']).toMatch(HEX);
	});
});

describe('contrast (WCAG AA: 4.5:1 text, 3:1 controls)', () => {
	it.each(['light', 'dark'] as const)('%s: every text and control pair passes', (mode) => {
		const m = mode === 'light' ? light : dark;
		expect(pairs.length).toBeGreaterThanOrEqual(40);
		for (const p of pairs) {
			expect(m[p.fg], `${mode} ${p.fg}`).toMatch(HEX);
			expect(ratio(m, p), `${mode}: ${p.fg} on ${p.bg}`).toBeGreaterThanOrEqual(p.min);
		}
	});
});

describe('tone tokens', () => {
	it('defines the tones, each with a night-mode value', () => {
		expect(TONES.length).toBeGreaterThanOrEqual(8);
		for (const t of TONES) expect(dark[t], t).toMatch(HEX);
	});

	it('the session stream and agent tree paint only with tokens', () => {
		for (const f of ['src/lib/components/SessionStream.svelte', 'src/lib/components/AgentTree.svelte']) {
			const src = readFileSync(f, 'utf8');
			const style = src.slice(src.indexOf('<style>'));
			expect(style, f).not.toMatch(/#[0-9a-f]{3,8}\b|rgba?\(/i);
		}
	});
});

describe('browser bar', () => {
	const html = readFileSync('src/app.html', 'utf8');
	const metas = [...html.matchAll(/<meta\s+name="theme-color"[^>]*>/g)].map((m) => m[0]);

	it('has one theme-color per system setting, each matching its --page', () => {
		expect(metas).toHaveLength(2);
		const byMode = (mode: string) => metas.find((m) => m.includes(`(prefers-color-scheme: ${mode})`)) ?? '';
		expect(byMode('light')).toContain(`content="${light['--page']}"`);
		expect(byMode('dark')).toContain(`content="${dark['--page']}"`);
	});
});

// Strip comments, then look for a literal colour. A component takes its colours from app.css tokens so the
// light and dark palettes cover it; a literal colour there paints one mode only. Allowed values are
// transparent, currentColor, inherit, none and initial (none of them is in the named list below).
const NAMED = new Set(
	'aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin navajowhite navy oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen'.split(' ')
);
function sources(dir: string): string[] {
	const out: string[] = [];
	for (const name of readdirSync(dir)) {
		const p = join(dir, name);
		if (statSync(p).isDirectory()) out.push(...sources(p));
		else if (/\.(svelte|css|ts)$/.test(name) && !/\.test\./.test(name) && p !== 'src/app.css' && !/palettes(\.generated)?\.(css|ts)$/.test(name)) out.push(p);
	}
	return out;
}
const COMPONENT_ALLOWLIST: string[] = [];
// A colour name in a value: whole word, not a class (.red), id, identifier or var name (--red, redirect).
const WORD = /(?<![\w.#$@-])([a-z]+)(?![\w-])/gi;
function namedIn(value: string): string[] {
	const v = value.replace(/var\(\s*--[\w-]+/g, 'var(').replace(/url\([^)]*\)/g, '');
	return [...v.matchAll(WORD)].map((m) => m[1]).filter((w) => NAMED.has(w.toLowerCase()));
}
// Only properties that carry a colour (or a custom property): a TypeScript object like { tone: 'red' } names
// a token, not a colour, and must not count.
const COLOUR_DECL =
	/(?<![\w-])(?:[a-z-]*color|background(?:-[a-z]+)*|border(?:-[a-z]+)*|outline(?:-[a-z]+)*|box-shadow|text-shadow|text-decoration(?:-[a-z]+)*|column-rule(?:-[a-z]+)*|fill|stroke|filter|mask(?:-[a-z]+)*|--[\w-]+)\s*:\s*([^;{}\n]*)/gi;
export function hardcodedColours(src: string): string[] {
	const code = src
		.replace(/\/\*[\s\S]*?\*\//g, '')
		.replace(/<!--[\s\S]*?-->/g, '')
		.replace(/(?<![:\w])\/\/.*$/gm, '');
	const hits: string[] = [];
	for (const m of code.matchAll(/(?<![&\w])#(?:[0-9a-f]{8}|[0-9a-f]{6}|[0-9a-f]{3,4})\b|\b(?:rgba?|hsla?|oklch|oklab|lab|lch|hwb)\(|(?<![\w-])color\(|\b(?:Canvas|CanvasText)\b/gi)) hits.push(m[0]);
	// A named colour: in a declaration's value (a stylesheet, a style attribute or a style string) ...
	for (const m of code.matchAll(COLOUR_DECL)) hits.push(...namedIn(m[1]));
	// ... or in an SVG presentation attribute.
	for (const m of code.matchAll(/\b(?:fill|stroke|stop-color|flood-color|lighting-color)\s*=\s*["']([^"']*)["']/gi)) hits.push(...namedIn(m[1]));
	return hits;
}

describe('components use tokens, not hardcoded colours', () => {
	it('finds the colours it should (the guard can fail)', () => {
		expect(hardcodedColours('a { color: #fff; }')).toEqual(['#fff']);
		expect(hardcodedColours('a { background: rgba(0, 0, 0, 0.4); }')).toEqual(['rgba(']);
		expect(hardcodedColours('a { color: black; }')).toHaveLength(1);
		expect(hardcodedColours('a { background: Canvas; }')).toHaveLength(1);
		expect(hardcodedColours('a { color: var(--ink); } /* #fff */ &#8599;')).toEqual([]);
		// Named colours, in any value.
		expect(hardcodedColours('a { color: red; }')).toEqual(['red']);
		expect(hardcodedColours('a { border: 1px solid gray; }')).toEqual(['gray']);
		expect(hardcodedColours('a { box-shadow: 0 0 4px black; }')).toEqual(['black']);
		expect(hardcodedColours('a { background: linear-gradient(white, black); }')).toEqual(['white', 'black']);
		expect(hardcodedColours('a { color: rebeccapurple }')).toEqual(['rebeccapurple']);
		expect(hardcodedColours('a { color: RED; }')).toEqual(['RED']);
		// Modern colour functions.
		for (const fn of ['oklch(0.5 0.1 20)', 'oklab(0.5 0 0)', 'lab(50 0 0)', 'lch(50 0 0)', 'hwb(0 0% 0%)', 'color(srgb 1 0 0)']) {
			expect(hardcodedColours(`a { color: ${fn}; }`), fn).toHaveLength(1);
		}
		// SVG presentation attributes, and TypeScript sources.
		expect(hardcodedColours('<path fill="red"/>')).toEqual(['red']);
		expect(hardcodedColours("<circle stroke='navy' stop-color=\"white\" />")).toEqual(['navy', 'white']);
		expect(hardcodedColours("const s = { color: '#abc' };")).toEqual(['#abc']);
		expect(hardcodedColours("el.style.cssText = 'color: red';")).toEqual(['red']);
		expect(hardcodedColours('--x: purple;')).toEqual(['purple']);
		expect(hardcodedColours('a { filter: drop-shadow(0 0 2px red); }')).toEqual(['red']);
		// Not colours: identifiers, var names, classes, allowed values, comments.
		for (const ok of [
			'a { color: var(--red); }',
			'a { background: var(--red-solid); border-radius: 8px; }',
			'<a href="/redirect">Redirect</a>',
			'a { border-color: transparent; color: currentColor; outline: none; color: inherit; color: initial; }',
			'.red { margin: 0 } a:not(.red) { padding: 0 }',
			'a { color: color-mix(in srgb, var(--red) 12%, transparent); }',
			'a { transition: color 0.2s; }',
			'const red = 1; // color: red',
			'<p>The red button</p>',
			'let dark = tan(1) + redirect;',
			"const m = { tone: 'red', color: tone };",
			"return { text: 'Failed', tone: 'gray' };"
		]) {
			expect(hardcodedColours(ok), ok).toEqual([]);
		}
		// A line-terminal colour has no character after it.
		expect(hardcodedColours('a {\n\tcolor: #abcdef')).toEqual(['#abcdef']);
	});

	it('scans the component, route and TypeScript sources', () => {
		expect(sources('src').length).toBeGreaterThan(80);
		expect(sources('src').some((f) => f.endsWith('.ts'))).toBe(true);
	});

	it('no component or route paints a literal colour', () => {
		const bad: string[] = [];
		for (const f of sources('src')) {
			if (COMPONENT_ALLOWLIST.includes(f)) continue;
			const hits = hardcodedColours(readFileSync(f, 'utf8'));
			if (hits.length) bad.push(`${f}: ${hits.join(', ')}`);
		}
		expect(bad).toEqual([]);
	});
});

describe('control borders', () => {
	it('are not a translucent mix of the text colour, which measured under 2:1', () => {
		const bad: string[] = [];
		for (const f of sources('src')) {
			const src = readFileSync(f, 'utf8');
			if (/border[\w-]*:[^;]*color-mix\(in srgb, currentColor/.test(src)) bad.push(f);
		}
		expect(bad).toEqual([]);
	});
});

describe('components use tokens, not light-only colours', () => {
	it('ProjectForm paints no hardcoded white', () => {
		const src = readFileSync('src/lib/components/ProjectForm.svelte', 'utf8');
		expect(src).not.toMatch(/background:\s*#fff\b/i);
	});
});
