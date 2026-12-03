// Runs the Markdown sanitiser corpus (src/lib/markdownCorpus.ts) through renderMarkdown in a REAL Chromium
// (IMM-2934). happy-dom is not a browser; this is the check that proves the raw-HTML property where it matters.
//
//   pnpm run test:browser            # needs a Chromium; set CHROME=/path/to/chrome or have one on PATH
//
// No Playwright and no new dependency: vite's build API bundles a page, headless Chromium
// dumps its DOM, and the page reports its findings as JSON. Not run in CI (the CI image has no browser).
import { build } from 'vite';
import { execFileSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, writeFileSync, readdirSync } from 'node:fs';
import { homedir, tmpdir } from 'node:os';
import { join, resolve, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');

function findChrome() {
	if (process.env.CHROME) return process.env.CHROME;
	for (const c of ['chromium', 'chromium-browser', 'google-chrome', 'google-chrome-stable', 'chrome-headless-shell']) {
		try {
			return execFileSync('which', [c], { encoding: 'utf8' }).trim();
		} catch {}
	}
	const cache = join(homedir(), '.cache', 'ms-playwright');
	if (existsSync(cache)) {
		for (const d of readdirSync(cache).sort().reverse()) {
			if (!d.startsWith('chromium_headless_shell')) continue;
			const p = join(cache, d, readdirSync(join(cache, d)).find((x) => x.startsWith('chrome-headless-shell-')) ?? '', 'chrome-headless-shell');
			if (existsSync(p)) return p;
		}
	}
	throw new Error('no Chromium found: set CHROME=/path/to/chrome');
}

const dir = mkdtempSync(join(tmpdir(), 'md-browser-'));
const entry = join(dir, 'entry.ts');
writeFileSync(
	entry,
	`import { renderMarkdown, clearMarkdownCache } from ${JSON.stringify(join(root, 'src/lib/markdown.ts'))};
import { CORPUS, leaksIn } from ${JSON.stringify(join(root, 'src/lib/markdownCorpus.ts'))};
const results = CORPUS.map((c) => {
	clearMarkdownCache();
	const html = renderMarkdown(c.text, { projectID: c.projectID });
	// An inert document: parsing into it fetches nothing.
	const doc = new DOMParser().parseFromString('<body>' + html + '</body>', 'text/html');
	const leaks = leaksIn(doc.body, c.projectID !== undefined && !c.fallsBackInChromium);
	// A fallback is escaped text: no tag at all, and no image or marker drawn into it.
	if (c.fallsBackInChromium && (html.includes('<') || /HUDDLEIMG/.test(html))) leaks.push('fallback is not escaped text');
	if (c.projectID && !c.fallsBackInChromium && !html.includes('<img')) leaks.push('the vetted image was not drawn');
	return { name: c.name, html, leaks };
});
const pre = document.createElement('pre');
pre.id = 'result';
pre.textContent = JSON.stringify(results);
document.body.appendChild(pre);
`
);
const out = join(dir, 'bundle.js');
await build({
	root,
	configFile: false,
	logLevel: 'error',
	resolve: { alias: { $lib: join(root, 'src/lib') } },
	build: { outDir: dir, emptyOutDir: false, minify: false, lib: { entry, formats: ['iife'], name: 'mdBrowser', fileName: () => 'bundle.js' } }
});
const page = join(dir, 'page.html');
writeFileSync(page, '<!doctype html><meta charset="utf-8"><body><script src="bundle.js"></script></body>');

const chrome = findChrome();
const dom = execFileSync(chrome, ['--headless', '--no-sandbox', '--disable-gpu', '--virtual-time-budget=3000', '--dump-dom', 'file://' + page], { encoding: 'utf8', maxBuffer: 64 << 20 });
const m = dom.match(/<pre id="result">([\s\S]*?)<\/pre>/);
if (!m) throw new Error('the page produced no result:\n' + dom.slice(0, 2000));
const decode = (s) => s.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&');
const results = JSON.parse(decode(m[1]));
let bad = 0;
for (const r of results) {
	const ok = r.leaks.length === 0;
	if (!ok) bad++;
	console.log(`${ok ? 'ok  ' : 'LEAK'} ${r.name}${ok ? '' : ': ' + JSON.stringify(r.leaks)}`);
	if (!ok || process.env.VERBOSE) console.log('     ' + r.html);
}
console.log(`${results.length} cases, ${bad} leaking, via ${chrome}`);
process.exit(bad === 0 ? 0 : 1);
