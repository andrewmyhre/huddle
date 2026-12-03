import { describe, expect, it, vi } from 'vitest';
import DOMPurify from 'dompurify';
import { clearMarkdownCache, MAX_SANITIZE_PASSES, renderMarkdown, sanitize } from './markdown';
import { CORPUS, leaksIn, MULTI } from './markdownCorpus';

function dom(html: string): HTMLElement {
	const d = document.createElement('div');
	d.innerHTML = html;
	return d;
}

describe('renderMarkdown (IMM-2400)', () => {
	it('renders markdown: emphasis, lists, fenced code', () => {
		const d = dom(renderMarkdown('**bold** and `code`\n\n- one\n- two\n\n```js\nconst a = 1;\n```'));
		expect(d.querySelector('strong')?.textContent).toBe('bold');
		expect(d.querySelectorAll('li')).toHaveLength(2);
		expect(d.querySelector('pre code')?.textContent).toContain('const a = 1;');
	});

	it('strips script tags', () => {
		const html = renderMarkdown('hi <script>alert(1)</script> there');
		expect(html).not.toMatch(/<script/i);
		expect(dom(html).querySelector('script')).toBeNull();
	});

	it('strips event-handler attributes', () => {
		const d = dom(renderMarkdown('<img src="x" onerror="alert(1)"> <b onclick="x()">b</b>'));
		expect(d.querySelector('[onerror]')).toBeNull();
		expect(d.querySelector('[onclick]')).toBeNull();
	});

	it('strips javascript: links, in markdown and in raw html', () => {
		const d = dom(renderMarkdown('[x](javascript:alert(1)) <a href="javascript:alert(2)">y</a>'));
		for (const a of d.querySelectorAll('a')) expect(a.getAttribute('href') ?? '').not.toMatch(/^javascript:/i);
	});

	it('opens links safely', () => {
		const a = dom(renderMarkdown('[ok](https://example.com)')).querySelector('a')!;
		expect(a.getAttribute('href')).toBe('https://example.com');
		expect(a.getAttribute('rel')).toBe('noopener noreferrer');
		expect(a.getAttribute('target')).toBe('_blank');
	});
});

describe('links into this app open in place (IMM-2779)', () => {
	const link = (md: string) => dom(renderMarkdown(md)).querySelector('a')!;

	it('leaves a relative project file link without target or rel', () => {
		const a = link('[the notes](/projects/research?tab=files&file=docs%2Fnotes.md)');
		expect(a.getAttribute('href')).toBe('/projects/research?tab=files&file=docs%2Fnotes.md');
		expect(a.hasAttribute('target')).toBe(false);
		expect(a.hasAttribute('rel')).toBe(false);
	});

	it('does the same for an absolute link on this origin, and for raw html', () => {
		expect(link(`[x](${window.location.origin}/projects/a)`).hasAttribute('target')).toBe(false);
		expect(link(`<a href="/projects/a" target="_blank">x</a>`).hasAttribute('target')).toBe(false);
	});

	it.each([
		['/files/p-1/docs/a.md?view=1'],
		['/files/p-1/docs/a%20b.png'],
		['/view/tok/docs/a.html'],
		['/api/v1/projects/p-1/files/download?path=a.txt'],
		['/auth/login']
	])('keeps the server path %s in a new tab: the router would call it not found', (href) => {
		for (const h of [href, window.location.origin + href]) {
			const a = link(`[x](${h})`);
			expect(a.getAttribute('target'), h).toBe('_blank');
			expect(a.getAttribute('rel'), h).toBe('noopener noreferrer');
		}
	});

	it('still opens a page path that only starts like a server prefix in place', () => {
		expect(link('[x](/filesystem/a)').hasAttribute('target')).toBe(false);
		expect(link('[x](/viewer)').hasAttribute('target')).toBe(false);
	});

	it.each([
		['https://example.com/projects/a'],
		['//example.com/projects/a'],
		['mailto:a@example.com'],
		['http://localhost.example/projects/a']
	])('keeps %s in a new tab with noopener', (href) => {
		const a = link(`[x](${href})`);
		expect(a.getAttribute('target')).toBe('_blank');
		expect(a.getAttribute('rel')).toBe('noopener noreferrer');
	});
});

describe('renderMarkdown hardening (IMM-2400 review)', () => {
	const all = (html: string, sel: string) => dom(renderMarkdown(html)).querySelectorAll(sel);

	it('never renders an external img: a markdown image becomes a link, raw html is dropped', () => {
		const md = dom(renderMarkdown('![secret alt](https://evil.example/?q=secret)'));
		expect(md.querySelector('img')).toBeNull();
		const a = md.querySelector('a')!;
		expect(a.getAttribute('href')).toBe('https://evil.example/?q=secret');
		expect(a.textContent).toContain('secret alt');
		expect(a.getAttribute('rel')).toBe('noopener noreferrer');
		expect(all('<img src="https://evil.example/x">', 'img')).toHaveLength(0);
		expect(all('<picture><source srcset="https://evil/x"><img src=x></picture>', 'img, picture, source')).toHaveLength(0);
	});

	it('drops style, class and id attributes', () => {
		const d = dom(renderMarkdown('<p style="position:fixed" class="topbar" id="app">hi</p> <a href="https://x.example" class="btn" style="color:red">l</a>'));
		expect(d.querySelectorAll('[style], [class], [id]')).toHaveLength(0);
		expect(d.textContent).toContain('hi');
	});

	it('drops data: links', () => {
		const d = dom(renderMarkdown('[x](data:text/html;base64,PHNjcmlwdD4=) <a href="data:text/html,<b>">y</a>'));
		for (const a of d.querySelectorAll('a')) expect(a.getAttribute('href') ?? '').not.toMatch(/^data:/i);
	});

	it('drops svg and mathml payloads', () => {
		const d = dom(renderMarkdown('<svg onload="x()"><script>x()</script><a xlink:href="javascript:x()"><text>t</text></a></svg><math><mi xlink:href="javascript:x()">m</mi></math>'));
		expect(d.querySelectorAll('svg, math, script, [onload]')).toHaveLength(0);
		expect(d.innerHTML).not.toMatch(/javascript:/i);
	});

	it('drops iframe, object and embed', () => {
		const d = dom(renderMarkdown('<iframe></iframe><iframe srcdoc="<b>x</b>"></iframe><object></object><embed>'));
		expect(d.querySelectorAll('iframe, object, embed')).toHaveLength(0);
	});

	it('drops javascript: hrefs obfuscated with whitespace and entities', () => {
		const forms = [
			'<a href="  javascript:alert(1)">a</a>',
			'<a href="\tjava\nscript:alert(1)">a</a>',
			'<a href="&#106;avascript:alert(1)">a</a>',
			'<a href="&#x6A;&#x61;vascript&colon;alert(1)">a</a>',
			'<a href="JaVaScRiPt:alert(1)">a</a>'
		];
		for (const f of forms) {
			for (const a of dom(renderMarkdown(f)).querySelectorAll('a')) {
				const h = (a.getAttribute('href') ?? '').replace(/[\s\u0000-\u001f]/g, '').toLowerCase();
				expect(h, f).not.toMatch(/^javascript:/);
			}
		}
	});

	it('survives mutation-XSS strings', () => {
		const strings = [
			'<noscript><p title="</noscript><img src=x onerror=alert(1)>">',
			'<template><script>alert(1)</script></template>',
			'<form><math><mtext></form><form><mglyph><style></math><img src onerror=alert(1)>',
			'<svg></p><style><a id="</style><img src=1 onerror=alert(1)>">'
		];
		for (const s of strings) {
			const d = dom(renderMarkdown(s));
			expect(d.querySelectorAll('script, img, style, svg, math, template, noscript, [onerror]'), s).toHaveLength(0);
			expect(d.innerHTML, s).not.toMatch(/onerror/i);
		}
	});

	it('remembers unchanged text instead of sanitising it again', () => {
		clearMarkdownCache();
		const first = renderMarkdown('same **text**');
		const spy = vi.spyOn(DOMPurify, 'sanitize');
		const again = renderMarkdown('same **text**');
		expect(spy).not.toHaveBeenCalled();
		expect(again).toBe(first);
		renderMarkdown('different text');
		expect(spy).toHaveBeenCalled();
		spy.mockRestore();
	});
});

describe('images from safe sources only (IMM-2932)', () => {
	const P = 'p-1';
	const imgs = (md: string, projectID: string | null = P) => dom(renderMarkdown(md, { projectID: projectID ?? undefined })).querySelectorAll('img');
	const png = 'data:image/png;base64,iVBORw0KGgo=';

	it('draws a project file as a lazy img on this origin, with alt, a thumbnail and the original for a tap', () => {
		const [img] = imgs('![chart](out/chart.png)');
		expect(img.getAttribute('src')).toBe('/api/v1/projects/p-1/files/thumb?path=out%2Fchart.png');
		expect(img.getAttribute('data-full')).toBe('/api/v1/projects/p-1/files/content?path=out%2Fchart.png');
		expect(img.getAttribute('alt')).toBe('chart');
		expect(img.getAttribute('loading')).toBe('lazy');
		expect(img.getAttribute('referrerpolicy')).toBe('no-referrer');
	});

	it.each([['huddle-file:out/a.png'], ['/files/p-1/out/a.png'], ['./out/a.png'], ['out/a%20b.png']])('draws %s', (href) => {
		expect(imgs(`![x](${href})`)).toHaveLength(1);
		expect(imgs(`![x](${href})`)[0].getAttribute('src')).toMatch(/^\/api\/v1\/projects\/p-1\/files\/thumb\?path=/);
	});

	it('decodes a path once, so a space is one file and an encoded dot-dot is refused', () => {
		expect(imgs('![x](out/a%20b.png)')[0].getAttribute('src')).toContain('path=out%2Fa%20b.png');
		expect(imgs('![x](%2e%2e/secret.png)')).toHaveLength(0);
		expect(imgs('![x](out/%2E%2E/%2e%2e/s.png)')).toHaveLength(0);
	});

	it.each([
		['../outside.png'],
		['out/../../outside.png'],
		['/files/other-project/a.png'],
		['/api/v1/projects/p-2/files/content?path=a.png'],
		['/view/tok/a.png'],
		['/etc/passwd.png'],
		['huddle-file:../a.png'],
		['huddle-file:/a/../../b.png'],
		['a.png?x=1'],
		['a.png#f']
	])('refuses %s: no img, no link', (href) => {
		const d = dom(renderMarkdown(`![alt text](${href})`, { projectID: P }));
		expect(d.querySelectorAll('img')).toHaveLength(0);
		expect(d.querySelectorAll('a')).toHaveLength(0);
		expect(d.textContent).toContain('alt text');
	});

	it('keeps an external image a link and draws nothing for it', () => {
		const d = dom(renderMarkdown('![secret alt](https://evil.example/?q=secret)', { projectID: P }));
		expect(d.querySelectorAll('img')).toHaveLength(0);
		const a = d.querySelector('a')!;
		expect(a.getAttribute('href')).toBe('https://evil.example/?q=secret');
		expect(a.getAttribute('rel')).toBe('noopener noreferrer');
	});

	// Hostile corpus: every one must leave no <img> whose src is anything but this app's API or a data: image.
	it.each([
		['//evil.example/x.png'],
		['\\\\evil.example\\x.png'],
		['\\/evil.example/x.png'],
		['/\\evil.example/x.png'],
		['javascript:alert(1)'],
		['JAVASCRIPT:alert(1)'],
		['HTTPS://evil.example/x.png'],
		['HtTp://evil.example/x.png'],
		['ftp://evil.example/x.png'],
		[' https://evil.example/x.png'],
		['<https://evil.example/x.png >'],
		['<\thttps://evil.example/x.png>'],
		['<\nhttps://evil.example/x.png>'],
		['out/a.png%0ahttps://evil.example'],
		['https:%2f%2fevil.example/x.png'],
		['data:text/html;base64,PHNjcmlwdD4='],
		['data:image/png,notbase64'],
		['data:application/javascript;base64,AAAA'],
		['DATA:text/html,<b>']
	])('hostile source %s never becomes an img to a third party', (href) => {
		for (const projectID of [P, undefined]) {
			const html = renderMarkdown(`![x](${href})`, { projectID });
			for (const img of dom(html).querySelectorAll('img')) {
				const src = img.getAttribute('src') ?? '';
				expect(src, href).toMatch(/^(?:\/api\/v1\/projects\/p-1\/files\/|data:image\/)/);
			}
		}
	});

	it('raw html and srcset never produce an img, with or without a project', () => {
		const raws = [
			'<img src="https://evil.example/x">',
			'<img src="out/a.png">',
			'<img srcset="https://evil.example/x 1x" src="out/a.png">',
			'<picture><source srcset="https://evil.example/x"><img src=x></picture>',
			'<IMG SRC=data:image/png;base64,AAAA>',
			'<svg><image href="https://evil.example/x"/></svg>'
		];
		for (const r of raws) {
			expect(dom(renderMarkdown(r, { projectID: P })).querySelectorAll('img, picture, source, svg, image'), r).toHaveLength(0);
		}
	});

	it('cannot be made to draw an img by spelling the stand-in marker', () => {
		const html = renderMarkdown('![x](out/a.png) HUDDLEIMG0x HUDDLEIMGabcdefghx0x', { projectID: P });
		expect(dom(html).querySelectorAll('img')).toHaveLength(1);
	});

	it('draws a small data image and refuses an oversize or non-image one', () => {
		expect(imgs(`![x](${png})`, null)[0].getAttribute('src')).toBe(png);
		const big = `data:image/png;base64,${'A'.repeat(512 * 1024)}`;
		expect(imgs(`![x](${big})`)).toHaveLength(0);
		const justUnder = `data:image/png;base64,${'A'.repeat(512 * 1024 - 'data:image/png;base64,'.length)}`;
		expect(imgs(`![x](${justUnder})`)).toHaveLength(1);
	});

	it('draws an svg data URI only as an img src, never inline', () => {
		const svg = 'data:image/svg+xml;base64,PHN2ZyBvbmxvYWQ9ImFsZXJ0KDEpIj48L3N2Zz4=';
		const d = dom(renderMarkdown(`![x](${svg})`, { projectID: P }));
		expect(d.querySelectorAll('img')).toHaveLength(1);
		expect(d.querySelectorAll('svg, script, [onload]')).toHaveLength(0);
	});

	it('does not draw a project svg or any non-image file: it stays a link', () => {
		for (const f of ['out/a.svg', 'out/a.html', 'out/a.pdf']) {
			const d = dom(renderMarkdown(`![x](${f})`, { projectID: P }));
			expect(d.querySelectorAll('img'), f).toHaveLength(0);
			expect(d.querySelector('a'), f).not.toBeNull();
		}
	});

	it('draws no project file without a project, and keeps projects apart in the memo', () => {
		clearMarkdownCache();
		expect(imgs('![x](out/a.png)', null)).toHaveLength(0);
		expect(imgs('![x](out/a.png)', 'p-1')[0].getAttribute('src')).toContain('/projects/p-1/');
		expect(imgs('![x](out/a.png)', 'p-2')[0].getAttribute('src')).toContain('/projects/p-2/');
	});

	it('draws at most 20 images in one message; the rest are links', () => {
		const md = Array.from({ length: 22 }, (_, i) => `![x](out/${i}.png)`).join('\n\n');
		const d = dom(renderMarkdown(md, { projectID: P }));
		expect(d.querySelectorAll('img')).toHaveLength(20);
		expect(d.querySelectorAll('a')).toHaveLength(2);
	});

	it('does not draw an image shown as code', () => {
		expect(imgs('`![x](out/a.png)`\n\n```\n![x](out/a.png)\n```')).toHaveLength(0);
	});

	it('escapes alt text', () => {
		const [img] = imgs('![a"><script>x()</script>](out/a.png)');
		expect(img.getAttribute('alt')).toContain('<script>');
		expect(dom(renderMarkdown('![a"><b onclick=x()>](out/a.png)', { projectID: P })).querySelector('[onclick]')).toBeNull();
	});
});

describe('multi-element raw HTML (IMM-2934)', () => {
	// An inert tree: parsing into a template fetches nothing, so looking at it cannot leak.
	function inert(html: string): DocumentFragment {
		const t = document.createElement('template');
		t.innerHTML = html;
		return t.content;
	}

	it.each(CORPUS.map((c) => [c.name, c] as const))('%s leaves nothing that loads or restyles', (_name, c) => {
		clearMarkdownCache();
		const html = renderMarkdown(c.text, { projectID: c.projectID });
		expect(leaksIn(inert(html), c.projectID !== undefined)).toEqual([]);
		// Still a fixed point: sanitising the result again changes nothing (an escaped fallback has no tag to change).
		if (!c.projectID) expect(sanitize(html)).toBe(html);
		// Chromium never settles on deeply nested tables and shows them escaped; this DOM may settle, so either is clean,
		// but an escaped message must hold no markup and no image marker.
		if (!html.includes('<')) expect(html).not.toMatch(/HUDDLEIMG/);
	});

	it('draws a vetted image beside hostile html', () => {
		const c = CORPUS.find((x) => x.name === 'image beside hostile html (no fallback)')!;
		expect(inert(renderMarkdown(c.text, { projectID: c.projectID })).querySelectorAll('img')).toHaveLength(1);
	});

	it('an escaped fallback carries no image: the markers are dropped, not swapped for an <img>', () => {
		let n = 0;
		const spy = vi.spyOn(DOMPurify, 'sanitize').mockImplementation((() => `<p>${n++}</p>`) as never);
		try {
			clearMarkdownCache();
			const html = renderMarkdown('![chart](plots/a.png) and <b>b</b>', { projectID: 'p-1' });
			expect(html).toContain('&lt;p');
			expect(html).not.toContain('<');
			expect(html).not.toMatch(/HUDDLEIMG/);
		} finally {
			spy.mockRestore();
			clearMarkdownCache();
		}
	});

	// The oracle must be able to say "leak": one control per kind of thing it looks for.
	it.each([
		['<a href="https://e/" ping="https://e/p">a</a>', 'a[ping]'],
		['<button formaction="https://e/f">b</button>', '<button>'],
		['<button formaction="https://e/f">b</button>', 'button[formaction]'],
		['<form action="https://e/a"></form>', 'form[action]'],
		['<object data="https://e/o"></object>', 'object[data]'],
		['<iframe srcdoc="x"></iframe>', 'iframe[srcdoc]'],
		['<img longdesc="https://e/l">', 'img[longdesc]'],
		['<p href="https://e/h">x</p>', 'p[href]'],
		['<textarea>t</textarea>', '<textarea>'],
		['<select></select>', '<select>'],
		['<track>', '<track>'],
		['<frameset></frameset>', '<frameset>'],
		['<applet></applet>', '<applet>'],
		['<svg><use href="https://e/u"></use></svg>', '<use>'],
		['<svg><use xlink:href="https://e/u"></use></svg>', 'use[xlink:href]'],
		['<p onclick="x()">x</p>', 'p[onclick]'],
		['<p style="x:url(https://e/b)">x</p>', 'p[style] url('],
		['<style>@import url(https://e/c)</style>', '<style> url('],
		['<img src="https://e/x">', 'img[src]']
	])('the check flags %s as %s', (html, expected) => {
		expect(leaksIn(inert(html))).toContain(expected);
	});

	it('the check does not flag prose or a title that says url(, nor a vetted image when allowed', () => {
		expect(leaksIn(inert('<p title="url(x)" data-x="url(y)">the url( function</p><a href="https://e/">a</a>'))).toEqual([]);
		expect(leaksIn(inert('<img src="/api/v1/x" alt="a">'), true)).toEqual([]);
		expect(leaksIn(inert('<img src="https://evil/x">'), true)).toContain('img[src]');
	});

	it('keeps the markdown around the hostile html', () => {
		const html = renderMarkdown(CORPUS.find((c) => c.name === 'mixed with markdown')!.text);
		const d = inert(html);
		expect(d.querySelector('h1')?.textContent).toBe('Title');
		expect(d.querySelector('strong')?.textContent).toBe('bold');
		expect(d.querySelector('a')?.getAttribute('href')).toBe('https://example.com');
		expect(d.querySelectorAll('li')).toHaveLength(2);
	});

	it('the check itself can fail: it names a surviving video, style and link', () => {
		const leaks = leaksIn(inert('<video poster="https://e/p"></video><div style="background:url(https://e/b)">x</div><link rel=stylesheet href="https://e/s">'));
		expect(leaks).toEqual(expect.arrayContaining(['<video>', 'video[poster]', 'div[style]', 'div[style] url(', '<link>']));
	});

	it('shows plain text when the output never settles, rather than trust it', () => {
		let n = 0;
		const spy = vi.spyOn(DOMPurify, 'sanitize').mockImplementation((() => `<p>${n++}</p>`) as never);
		try {
			expect(sanitize(MULTI)).not.toContain('<video');
			expect(sanitize(MULTI)).toContain('&lt;video');
			expect(spy.mock.calls.length).toBeGreaterThan(MAX_SANITIZE_PASSES);
		} finally {
			spy.mockRestore();
		}
	});
});
