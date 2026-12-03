import { describe, expect, it } from 'vitest';
import { readdirSync, readFileSync } from 'node:fs';

/**
 * The phone layout of the Sessions page (IMM-2405). happy-dom does no layout, so what is pinned here is
 * the rules themselves: each assertion reads one declaration out of one component's phone block. The width
 * claims (no horizontal scroll at 375px and 320px) were measured in a real browser; see the PR.
 */

const PHONE = '@media (max-width: 640px)';
const read = (f: string) => readFileSync(`src/${f}`, 'utf8');

/** The text between the braces that open at `from` (the matching close). */
function block(src: string, from: number): string {
	const open = src.indexOf('{', from);
	let depth = 0;
	for (let i = open; i < src.length; i++) {
		if (src[i] === '{') depth++;
		else if (src[i] === '}' && --depth === 0) return src.slice(open + 1, i);
	}
	throw new Error('unbalanced braces');
}

/** The declarations of `selector` inside the file's phone media block. */
function phone(file: string, selector: string): string {
	const src = read(file);
	const at = src.indexOf(PHONE);
	expect(at, `${file} has a phone block`).toBeGreaterThan(-1);
	const inner = block(src, at);
	const esc = selector.replace(/[.*+?^${}()|[\]\\>]/g, '\\$&');
	// Every rule naming the selector, whether alone or in a list: a selector can be styled twice in one block.
	const hits = [...inner.matchAll(new RegExp(`(^|[\\s,])${esc}\\s*[,{]`, 'gm'))];
	expect(hits.length, `${file} phone block styles ${selector}`).toBeGreaterThan(0);
	return hits.map((m) => block(inner, m.index)).join('\n');
}

const C = 'lib/components/';
const CONV = `${C}sessions/`;

describe('phone layout (IMM-2405)', () => {
	it('lets grid columns shrink so a long title cannot widen the page', () => {
		expect(read('routes/[...path]/+page.svelte')).toMatch(/\.stack\s*{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\)/);
		expect(read(`${CONV}NewSession.svelte`)).toContain('minmax(min(220px, 100%), 1fr)');
	});

	it('sizes the shell\'s phone bar, close button and footer as touch targets, and .button (IMM-2938)', () => {
		const css = read('app.css');
		expect(css).toContain('--touch: 44px');
		const inner = block(css, css.indexOf(PHONE));
		const shell = read('lib/components/AppShell.svelte');
		expect(block(shell, shell.indexOf('.menu-button {'))).toContain('min-height: var(--touch)');
		expect(block(shell, shell.indexOf('.shell.phone .phone-close {'))).toContain('min-height: var(--touch)');
		const footer = read('lib/components/ShellFooter.svelte');
		expect(block(footer, footer.indexOf('.foot-button {'))).toContain('min-height: var(--touch, 44px)');
		expect(block(inner, inner.indexOf('.button'))).toContain('min-height: var(--touch)');
	});

	it('fits the tab bar: tabs share the width and the bar scrolls inside itself', () => {
		expect(phone(`${C}ProjectTabs.svelte`, '.tabs')).toContain('overflow-x: auto');
		expect(phone(`${C}ProjectTabs.svelte`, 'a')).toContain('flex: 1 1 0');
	});

	it('keeps Stop small (IMM-2491 review)', () => {
		expect(phone(`${CONV}StopConfirm.svelte`, '.stop')).toContain('flex: none');
		expect(phone(`${CONV}StopConfirm.svelte`, '.stop')).not.toContain('width: 100%');
	});

	it('drops the tab icons on the narrowest phones, so the bar fits 320px (IMM-2491)', () => {
		const css = read(`${C}ProjectTabs.svelte`);
		const at = css.indexOf('@media (max-width: 360px)');
		expect(at).toBeGreaterThan(-1);
		expect(block(css, at)).toMatch(/a svg\s*{\s*display:\s*none;/);
	});

	it('drops the thread box on a phone and stacks its head', () => {
		expect(phone(`${CONV}SessionThread.svelte`, 'section')).toMatch(/border:\s*none/);
		expect(phone(`${CONV}SessionThread.svelte`, '.session-head')).toContain('flex-direction: column');
		expect(phone(`${CONV}SessionThread.svelte`, '.jump')).toContain('min-height: var(--touch, 44px)');
	});

	it('keeps the composer reachable: capped height that scrolls inside, 16px fields, touch-sized controls', () => {
		const follow = phone(`${CONV}FollowUpBox.svelte`, '.follow');
		expect(follow).toContain('max-height: 60dvh');
		expect(follow).toContain('overflow-y: auto');
		expect(phone(`${CONV}FollowUpBox.svelte`, 'textarea')).toContain('font-size: 1rem');
		expect(phone(`${CONV}FollowUpBox.svelte`, 'input')).toContain('min-height: var(--touch, 44px)');
		// The composer is the first thing laid out sticky: it must stay.
		expect(read(`${CONV}FollowUpBox.svelte`)).toMatch(/\.follow\s*{[^}]*position:\s*sticky[^}]*bottom:\s*0/);
	});

	it('puts Send beside the field at 44px, and the cog inside the field at 44px with room for the text (IMM-2418)', () => {
		const src = read(`${CONV}Composer.svelte`);
		// Send is on the field's row, at its right, aligned to the bottom of a growing editor; it is no longer full width.
		expect(src).toMatch(/\.row\s*{[^}]*display:\s*flex[^}]*align-items:\s*flex-end/);
		expect(src).toMatch(/\.send\s*{[^}]*flex:\s*none[^}]*min-height:\s*var\(--touch, 44px\)/);
		expect(phone(`${CONV}Composer.svelte`, '.send')).not.toContain('width: 100%');
		expect(src).not.toMatch(/\.button\s*{[^}]*width:\s*100%/);
		// The cog sits inside the box, at its right edge, at the touch size, and the editor pads past it (--editor-pr).
		expect(src).toMatch(/\.box\s*{[^}]*position:\s*relative[^}]*min-width:\s*0/);
		expect(src).toMatch(/\.cog\s*{[^}]*position:\s*absolute[^}]*right:\s*0\.15rem[^}]*width:\s*var\(--touch, 44px\)[^}]*height:\s*var\(--touch, 44px\)/);
		expect(src).toMatch(/\.box\s*{[^}]*--editor-pr:\s*3\.25rem/);
		expect(read(`${CONV}MessageEditor.svelte`)).toMatch(/\.ProseMirror\)\s*{[^}]*padding:\s*0\.4rem var\(--editor-pr, 3\.25rem\) 0\.4rem 0\.5rem/);
		// 16px on a phone so iOS does not zoom.
		expect(phone(`${CONV}MessageEditor.svelte`, '.editor :global(.ProseMirror)')).toContain('font-size: 1rem');
		// No Options <details> any more: the cog is the way in.
		for (const f of ['FollowUpBox', 'NewSession']) expect(read(`${CONV}${f}.svelte`)).not.toContain('<details');
	});

	it('gives the new-session form touch-sized, 16px fields', () => {
		const f = `${CONV}NewSession.svelte`;
		expect(phone(f, 'select')).toContain('min-height: var(--touch, 44px)');
		expect(phone(f, 'input')).toContain('min-height: var(--touch, 44px)');
		expect(phone(f, 'input')).toContain('font-size: 1rem');
		expect(phone(f, 'textarea')).toContain('font-size: 1rem');
		// Start is Composer's .send (44px, beside the field), not a full-width block of this file's own.
		const src = read(f);
		expect(src).toContain('<Composer');
		expect(src).not.toMatch(/\.button\b[^{]*{/);
		const composer = read(`${CONV}Composer.svelte`);
		expect(composer).toMatch(/\.send\s*{[^}]*min-height:\s*var\(--touch, 44px\)/);
		expect(composer).toMatch(/\.row\s*{[^}]*display:\s*flex/);
		expect(composer).not.toMatch(/\.(button|send)\s*{[^}]*width:\s*100%/);
	});

	it('stacks the queue actions and the redirect form', () => {
		const f = `${CONV}MessageActions.svelte`;
		expect(phone(f, '.button')).toContain('min-height: var(--touch, 44px)');
		expect(phone(f, '.confirm')).toContain('flex-direction: column');
		expect(phone(f, '.redirect select')).toContain('font-size: 1rem');
		expect(phone(f, '.queue-actions')).toContain('margin-left');
	});

	it('lets stream rows wrap and sizes their controls and prose for a phone', () => {
		const f = `${C}SessionStream.svelte`;
		expect(phone(f, '.line')).toContain('flex-wrap: wrap');
		// IMM-2572: the caret's 44px touch target is its ::after (see the IMM-2572 block below), not its own box.
		expect(phone(f, '.arrow::after')).toContain('position: absolute');
		expect(phone(f, '.more')).toContain('min-height: var(--touch, 44px)');
		expect(phone(f, '.prose')).toContain('font-size: 1rem');
		// Code, tables and JSON scroll inside their own boxes, at every width.
		const src = read(f);
		expect(src).toMatch(/\.prose :global\(pre\)\s*{[^}]*overflow-x:\s*auto/);
		expect(src).toMatch(/\.prose :global\(table\)\s*{[^}]*display:\s*block[^}]*overflow-x:\s*auto/);
		expect(src).toMatch(/\.block\s*{[^}]*overflow:\s*auto/);
		expect(src).toMatch(/\.prose\s*{[^}]*overflow-wrap:\s*anywhere/);
	});

	it('sizes the collapsed prompt and question toggles as touch targets (IMM-2416)', () => {
		for (const n of ['PermissionPrompt', 'QuestionCarousel']) {
			expect(phone(`${C}${n}.svelte`, '.fold')).toContain('min-height: var(--touch, 44px)');
		}
	});

	it('paints the primary buttons with a real fill, not currentColor (white text on a white fill)', () => {
		for (const f of ['Composer']) {
			const src = read(`${CONV}${f}.svelte`);
			expect(src).toMatch(/\.button\.primary\s*{[^}]*background:\s*var\(--accent/);
			expect(src).not.toMatch(/\.button\.primary\s*{[^}]*background:\s*currentColor/);
		}
	});

	it('uses no inline style attributes (style-src self)', () => {
		const files = [
			...readdirSync(`src/${CONV}`).filter((f) => f.endsWith('.svelte')).map((f) => `${CONV}${f}`),
			`${C}SessionStream.svelte`,
			`${C}PermissionPrompt.svelte`,
			`${C}QuestionCarousel.svelte`,
			`${C}MessageExtras.svelte`,
			`${C}ProjectTabs.svelte`
		];
		expect(files.length).toBeGreaterThan(6);
		for (const f of files) expect(read(f), f).not.toMatch(/<[a-z][^>]*\sstyle=/);
	});
});

describe('primary button contrast (IMM-2405 review)', () => {
	const lum = (hex: string) => {
		const ch = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
		return 0.2126 * ch[0] + 0.7152 * ch[1] + 0.0722 * ch[2];
	};
	const ratio = (a: string, b: string) => {
		const [hi, lo] = [lum(a), lum(b)].sort((x, y) => y - x);
		return (hi + 0.05) / (lo + 0.05);
	};
	const token = (css: string, name: string) => new RegExp(`${name}:\\s*(#[0-9a-fA-F]{6})`).exec(css)?.[1] ?? '';

	it('white text on --accent and on its hover meets WCAG AA (4.5:1)', () => {
		const css = read('app.css');
		expect(token(css, '--text-on-accent')).toMatch(/^#/);
		expect(ratio(token(css, '--text-on-accent'), token(css, '--accent'))).toBeGreaterThanOrEqual(4.5);
		expect(ratio(token(css, '--text-on-accent'), token(css, '--accent-hover'))).toBeGreaterThanOrEqual(4.5);
		// The accent tokens read the same in both modes, so each is one plain value, not a light-dark() pair (IMM-2710).
		for (const t of ['--accent', '--accent-hover', '--text-on-accent']) expect(css, t).toMatch(new RegExp(`${t}:\\s*#[0-9a-fA-F]{6};`));
	});

	it('the global .button.primary uses the tokens, and no .button.primary paints currentColor', () => {
		expect(read('app.css')).toMatch(/\.button\.primary\s*{[^}]*background:\s*var\(--accent\)/);
		const walk = (d: string): string[] =>
			readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(`${d}/${e.name}`) : [`${d}/${e.name}`]));
		const files = walk('src').filter((f) => /\.(svelte|css)$/.test(f));
		expect(files.length).toBeGreaterThan(20);
		for (const f of files) {
			const src = readFileSync(f, 'utf8');
			for (const m of src.matchAll(/\.button\.primary\s*{([^}]*)}/g)) expect(m[1], f).not.toMatch(/background:\s*currentColor/);
		}
	});

	it('keeps the attachment controls touch-sized, shrinkable and wrapped (IMM-2433)', () => {
		const src = read(`${CONV}Composer.svelte`);
		const rule = (sel: string) => block(src, src.indexOf(`${sel} {`));
		expect(rule('.clip')).toContain('width: var(--touch, 44px)');
		expect(rule('.clip')).toContain('height: var(--touch, 44px)');
		expect(src).toMatch(/\.x,\s*\.mini\s*{[^}]*min-width: var\(--touch, 44px\)[^}]*min-height: var\(--touch, 44px\)/);
		// Thumbnails wrap onto further rows and never outgrow the screen.
		expect(rule('.thumbs')).toContain('flex-wrap: wrap');
		expect(rule('.thumb')).toContain('max-width: 100%');
		expect(rule('.thumb')).toContain('min-width: 0');
		// The text must clear the paperclip and the cog.
		expect(rule('.box.withclip')).toContain('--editor-pr: 6.25rem');
		// Errors use the red the rest of the page uses, not a hard-coded one.
		expect(rule('.problem,\n\t.notice')).toContain('var(--red)');
	});
});

/** The px value of a length in a declaration: rem at 16px, px as is. */
const px = (v: string) => (v.endsWith('rem') ? parseFloat(v) * 16 : parseFloat(v));

describe('phone edge to edge (IMM-2573)', () => {
	it('runs the thread into the page padding: a negative side margin equal to the app shell padding', () => {
		const shell = readFileSync('src/lib/components/AppShell.svelte', 'utf8');
		expect(shell).toContain('<div class="content">');
		const app = read('app.css');
		const content = block(app, app.indexOf(PHONE));
		const pad = /\.content\s*{\s*--content-pad-x:\s*([0-9.]+rem)/.exec(content)?.[1];
		expect(pad, 'app.css phone .content padding').toBeDefined();
		expect(phone(`${CONV}SessionThread.svelte`, 'section')).toMatch(new RegExp(`margin:\\s*0 calc\\(-1 \\* var\\(--space-m, 1rem\\)\\)`));
		expect(pad).toBe('1rem');
	});

	it('keeps the stalled alert, errors and comms area inside the page gutter; only the stream runs to the edge (IMM-2590)', () => {
		const f = `${CONV}SessionThread.svelte`;
		for (const sel of ['.session-head', '.error', '.chat > :global(.follow)']) {
			expect(phone(f, sel), sel).toContain('padding-inline: var(--space-m, 1rem)');
		}
	});

	it('budgets the text inset at under 12px from the screen edge (message body, 390px phone)', () => {
		// Shell padding is cancelled by the section's margin, so the budget is what remains inside the stream.
		const entry = phone(`${C}SessionStream.svelte`, '.entry');
		const body = phone(`${C}SessionStream.svelte`, '.prose');
		const bar = px(/border-left-width:\s*([0-9.]+px)/.exec(entry)![1]);
		const barInset = px(/padding-left:\s*([0-9.]+rem)/.exec(entry)![1]);
		// The margin is written as var(--space-xs, 0.4rem): a regex that misses it must fail, not default to 0.
		const m = /margin-left:\s*(?:var\(--space-xs,\s*)?([0-9.]+rem)/.exec(body);
		expect(m, 'prose margin-left in the phone block').not.toBeNull();
		const bodyInset = px(m![1]);
		const start = bar + barInset + bodyInset;
		expect(start).toBeLessThan(12);
		// The DoD says no nested box adds padding of its own: the attachment list and body boxes are not indented beyond it.
		expect(phone(`${C}SessionStream.svelte`, '.attached')).toContain('margin-left: var(--space-xs, 0.4rem)');
	});

	it('tightens the body boxes (tool input and result, JSON) on a phone', () => {
		const block_ = phone(`${C}SessionStream.svelte`, '.block');
		expect(block_).toMatch(/padding:\s*0\.35rem 0\.45rem/);
		expect(phone(`${C}SessionStream.svelte`, '.json')).toMatch(/padding:\s*0\.35rem 0\.45rem/);
	});
});

describe('lighter event rows on a phone (IMM-2572)', () => {
	const f = `${C}SessionStream.svelte`;
	const px = (v: string) => parseFloat(v) * (v.endsWith('rem') ? 16 : 1);
	it('narrows the caret to a glyph and keeps a 44px touch target in a pseudo-element that takes no width', () => {
		const arrow = phone(f, '.arrow');
		expect(arrow).toMatch(/width:\s*1\.25rem/);
		expect(arrow).toMatch(/position:\s*relative/);
		const hit = phone(f, '.arrow::after');
		expect(hit).toMatch(/position:\s*absolute/);
		// Parse with asserts: a missing inset must fail here as an assertion, not as a TypeError.
		const m = /inset:\s*(\S+)\s+(calc\(-1 \* var\(--space-s, ([0-9.]+rem)\)\)|\S+)\s+(\S+)\s+(\S+)\s*;/.exec(hit);
		expect(m, 'the caret target has an inset of four values').not.toBeNull();
		const [top, bottom, left] = [m![1], m![4], m![5]].map((x) => Math.abs(px(x)));
		const right = m![3] ? px(m![3]) : Math.abs(px(m![2]));
		const minH = /min-height:\s*([0-9.]+rem)/.exec(arrow);
		expect(minH, 'the caret has a min-height').not.toBeNull();
		// Width reaches 44px.
		expect(1.25 * 16 + left + right).toBeGreaterThanOrEqual(44);
		// Height never runs past the row: the target is the caret's own height, so neighbours do not overlap.
		expect(top + bottom).toBe(0);
		// IMM-2590: to the right it stops at the gap to the next control, so it is not laid over it.
		const gap = /gap:\s*0 var\(--space-s, ([0-9.]+rem)\)/.exec(phone(f, '.line'));
		expect(gap, 'the row gap').not.toBeNull();
		expect(right).toBeLessThanOrEqual(px(gap![1]));
	});

	it('shows the time with seconds on a wide screen and as hour and minute on a phone (IMM-2590)', () => {
		const src = read(`${C}SessionStream.svelte`);
		expect(src).toMatch(/\.at-short\s*{\s*display:\s*none/);
		expect(phone(f, '.at-full')).toContain('display: none');
		expect(phone(f, '.at-short')).toContain('display: inline');
	});

	it('lets the body share the type\'s line instead of forcing a line of its own', () => {
		expect(phone(f, '.line > .detail')).toContain('flex: 1 1 auto');
		expect(phone(f, '.more')).toContain('flex: 1 1 10rem');
	});
});

describe('the one-line status row with the model and image names (IMM-2868)', () => {
	const f = `${CONV}StatusRow.svelte`;

	it('renders the names between the lead and the icons, never inside the icons that must not shrink', () => {
		const src = read(f);
		expect(src.indexOf('{@render names?.()}')).toBeGreaterThan(src.indexOf('{@render lead?.()}'));
		expect(src.indexOf('{@render names?.()}')).toBeLessThan(src.indexOf('class="icons"'));
		expect(src).toMatch(/\.icons\s*{[^}]*flex:\s*none/);
	});

	it('does not wrap on a phone unless a confirmation or note from the names is showing', () => {
		expect(phone(f, '.status-row')).toContain('flex-wrap: nowrap');
		expect(phone(f, '.status-row:has(:global(.links > .confirm), :global(.links > .note))')).toContain('flex-wrap: wrap');
		expect(read(`${CONV}ChangeModel.svelte`)).toMatch(/\.note,\s*\.confirm\s*{[^}]*order:\s*10/);
		expect(read(`${CONV}ChangeImage.svelte`)).toMatch(/\.note,\s*\.confirm\s*{[^}]*order:\s*10/);
	});

	it('wraps only for the links own direct confirmation or note, not for a note inside a menu popover', () => {
		const sel = read(f).match(/\.status-row:has\((.*)\)\s*{/)![1];
		expect(sel).toContain('.links > .confirm');
		expect(sel).toContain('.links > .note');
		expect(sel).not.toMatch(/(^|,\s*)(:global\()?\.(note|confirm)\)?(,|$)/);
		// ChangeMenu's Loading and error notes live in the popover, not as a direct child of .links.
		expect(read(`${CONV}ChangeMenu.svelte`)).toMatch(/<div[^>]*class="choice-menu"[\s\S]*<p class="note/);
	});

	it('gives each name a floor and lets the lead shrink first, and clips inside .change', () => {
		expect(phone(f, '.status-row :global(.change)')).toMatch(/min-width:\s*4rem/);
		expect(phone(f, '.lead:has(> *)')).toContain('min-width: 0');
		const change = read(`${CONV}ChangeModel.svelte`).match(/\.change\s*{[^}]*}/)![0];
		expect(change).toContain('min-width: 0');
		expect(change).toContain('max-width: 100%');
		expect(read(`${CONV}ChangeImage.svelte`).match(/\.change\s*{[^}]*}/)![0]).toContain('min-width: 0');
	});

	it('clips a long name with an ellipsis rather than wrapping it, and Stop keeps its room', () => {
		const link = read(`${CONV}ChangeMenu.svelte`).match(/\.link\s*{[^}]*}/)![0];
		expect(link).toContain('text-overflow: ellipsis');
		expect(link).toContain('white-space: nowrap');
		expect(link).toContain('overflow: hidden');
		expect(read(`${CONV}FollowUpBox.svelte`)).toMatch(/\.links\s*{[^}]*display:\s*contents/);
	});
});

describe('composer and status row on a phone (IMM-2574)', () => {
	it('hides the Follow-up label visually, not from screen readers (the field keeps it as its name)', () => {
		const f = `${CONV}Composer.svelte`;
		expect(phone(f, '.lbl')).toMatch(/clip-path:\s*inset\(50%\)/);
		expect(phone(f, '.lbl')).toMatch(/position:\s*absolute/);
		expect(phone(f, '.lbl')).toMatch(/width:\s*1px/);
		expect(read(f)).toContain('{label}');
		expect(read(`${CONV}MessageEditor.svelte`)).toContain("'aria-label': label");
	});

	it('makes Send an icon on a phone: text hidden, icon shown, only for Send', () => {
		const f = `${CONV}Composer.svelte`;
		const src = read(f);
		expect(src).toContain("class:iconic={actionLabel === 'Send' || actionLabel === 'Sending…'}");
		expect(src).toMatch(/\.send-icon\s*{[^}]*display:\s*none/);
		expect(phone(f, '.send.iconic .send-text')).toMatch(/clip-path:\s*inset\(50%\)/);
		expect(phone(f, '.send.iconic .send-icon')).toContain('display: block');
	});

	it('keeps the merged status line on one line on a phone (IMM-2586): no wrapping, the status text gives way, the context bar goes', () => {
		const f = `${CONV}StatusRow.svelte`;
		expect(phone(f, '.status-row')).toContain('flex-wrap: nowrap');
		expect(phone(f, 'meter')).toContain('display: none');
		expect(read(f)).toMatch(/\.lead\s*{[^}]*flex:\s*1 1 0[^}]*min-width:\s*0/);
		// The model and provider are no longer in the row: they sit in the context button's title and the dialog.
		expect(read(f)).toContain('${sessionProviderLabel(ctrl.subscriptions, s.session)} · ${s.session.model}');
		expect(read(f)).not.toContain('status-model');
	});
});
