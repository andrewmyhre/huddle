// WCAG contrast of every palette (IMM-2802), recomputed from the generated palettes.css so it cannot drift from what
// ships: text on accent and on accent-hover, and ink, ink-dim, accent-text, border, focus-ring, red and the tones on
// the page, surface and raised surface, in both modes. docs/design/theme-mockups/gen.js checks the same set when it
// makes them. Baseline has no block: app.css's own palette is checked by theme.test.ts.
import { readFileSync } from 'node:fs';
import { describe, expect, it } from 'vitest';

const css = readFileSync('src/lib/palettes.css', 'utf8');

function lum(hex: string): number {
	const h = hex.replace('#', '');
	const [r, g, b] = [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4));
	return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
export function ratio(a: string, b: string): number {
	const [x, y] = [lum(a), lum(b)];
	return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

type Mode = 'light' | 'dark';
interface Block {
	name: string;
	tok: Record<Mode, Record<string, string>>;
}

function parse(): Block[] {
	return css
		.split('\n/* ')
		.slice(1)
		.map((b) => {
			const name = b.split(' */')[0];
			const tok: Block['tok'] = { light: {}, dark: {} };
			for (const m of b.matchAll(/(--[\w-]+):\s*([^;]+);/g)) {
				const ld = /^light-dark\((#[0-9a-f]{6}), (#[0-9a-f]{6})\)$/i.exec(m[2].trim());
				if (ld) {
					tok.light[m[1]] = ld[1];
					tok.dark[m[1]] = ld[2];
				} else if (/^#[0-9a-f]{6}$/i.test(m[2].trim())) {
					tok.light[m[1]] = tok.dark[m[1]] = m[2].trim();
				}
			}
			return { name, tok };
		});
}

const blocks = parse();
const SURFACES = ['--page', '--surface', '--surface-raised'];
const TEXT_ON_SURFACE: Array<[string, number]> = [
	['--ink', 4.5],
	['--ink-dim', 4.5],
	['--accent-text', 4.5],
	['--red', 4.5],
	['--border', 3],
	['--focus-ring', 3],
	['--tone-blue', 4.5],
	['--tone-green', 4.5],
	['--tone-amber', 4.5],
	['--tone-purple', 4.5],
	['--tone-teal', 4.5],
	['--tone-pink', 4.5],
	['--tone-gray', 4.5],
	['--tone-red', 4.5],
	['--tone-orange', 4.5]
];

describe('palette contrast (WCAG AA, both modes)', () => {
	it('reads the 20 generated blocks, each with every token it is checked on', () => {
		expect(blocks).toHaveLength(20);
		for (const b of blocks) for (const mode of ['light', 'dark'] as Mode[]) for (const t of [...SURFACES, '--accent', '--accent-hover', '--text-on-accent', ...TEXT_ON_SURFACE.map((p) => p[0])]) expect(b.tok[mode][t], `${b.name} ${mode} ${t}`).toMatch(/^#[0-9a-f]{6}$/i);
	});

	it('text on the accent fill and on its hover fill is 4.5:1', () => {
		const bad: string[] = [];
		for (const b of blocks)
			for (const mode of ['light', 'dark'] as Mode[])
				for (const fill of ['--accent', '--accent-hover']) {
					const r = ratio(b.tok[mode]['--text-on-accent'], b.tok[mode][fill]);
					if (r < 4.5) bad.push(`${b.name} ${mode} text-on-accent on ${fill}: ${r.toFixed(2)}`);
				}
		expect(bad).toEqual([]);
	});

	it('ink, dim ink, accent text, border, focus ring, red and the tones meet their minimum on the page, surface and raised surface', () => {
		const bad: string[] = [];
		for (const b of blocks)
			for (const mode of ['light', 'dark'] as Mode[])
				for (const s of SURFACES)
					for (const [t, min] of TEXT_ON_SURFACE) {
						const r = ratio(b.tok[mode][t], b.tok[mode][s]);
						if (r < min) bad.push(`${b.name} ${mode} ${t} on ${s}: ${r.toFixed(2)} < ${min}`);
					}
		expect(bad).toEqual([]);
	});

	it('can fail: a hover fill darker than a dark label allows is caught', () => {
		// Soft light before the fix: #111111 on #5362d3 is 3.65.
		expect(ratio('#111111', '#5362d3')).toBeLessThan(4.5);
		expect(ratio('#111111', '#6a79ee')).toBeGreaterThan(4.5);
	});
});
