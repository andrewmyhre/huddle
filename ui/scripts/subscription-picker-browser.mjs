// Drives the New Session subscription picker and the personal default (IMM-2959) in a REAL Chromium at 390 px against
// the real session API (server/subscriptionpicker_proof_test.go: the real create, providers and planner, a fake
// launcher that records the planned pod env, in-memory stand-ins for /me and /me/settings). It starts a session on a
// subscription through the form and checks the planned env SERVER-side. Exits 1 if any check fails.
//
//   pnpm build && PLAYWRIGHT_CORE=/dir/with/node_modules node scripts/subscription-picker-browser.mjs
//
// Needs: a built ui/build, Go, a Chromium (CHROME=...) and playwright-core (PLAYWRIGHT_CORE). PICKER_PROOF_BIN may name
// a precompiled `go test -c ./server` binary, run from server/. Not run in CI (no browser there).
import { createRequire } from 'node:module';
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { spawn, execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const ui = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const repo = path.resolve(ui, '..');
const BUILD = process.env.BUILD || path.join(ui, 'build');

function loadPlaywright() {
	for (const b of [process.env.PLAYWRIGHT_CORE, ui, process.cwd()].filter(Boolean)) {
		try {
			return createRequire(path.join(b, 'package.json'))('playwright-core');
		} catch {}
	}
	throw new Error('playwright-core not found: set PLAYWRIGHT_CORE=/dir/that/has/node_modules/playwright-core');
}
function findChrome() {
	if (process.env.CHROME) return process.env.CHROME;
	const cache = path.join(os.homedir(), '.cache', 'ms-playwright');
	for (const d of fs.existsSync(cache) ? fs.readdirSync(cache).sort().reverse() : []) {
		if (!d.startsWith('chromium_headless_shell')) continue;
		const sub = fs.readdirSync(path.join(cache, d)).find((x) => x.startsWith('chrome-headless-shell-'));
		const p = sub && path.join(cache, d, sub, 'chrome-headless-shell');
		if (p && fs.existsSync(p)) return p;
	}
	throw new Error('no Chromium found: set CHROME=/path/to/chrome-headless-shell');
}

const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'picker-proof-'));
const addrFile = path.join(dir, 'addr');
const env = { ...process.env, HUDDLE_PICKER_PROOF_ADDRFILE: addrFile };
const goServer = process.env.PICKER_PROOF_BIN
	? spawn(process.env.PICKER_PROOF_BIN, ['-test.run', 'TestSubscriptionPickerProofServer', '-test.count=1'], { env, cwd: path.join(repo, 'server'), stdio: 'inherit' })
	: spawn('go', ['test', './server', '-run', 'TestSubscriptionPickerProofServer', '-count=1', '-timeout', '15m'], { env, cwd: repo, stdio: 'inherit' });
for (let i = 0; i < 1800 && !fs.existsSync(addrFile); i++) await new Promise((r) => setTimeout(r, 100));
if (!fs.existsSync(addrFile)) {
	console.error('the proof server did not start');
	goServer.kill();
	process.exit(2);
}
const API = fs.readFileSync(addrFile, 'utf8');
const sess = await (await fetch(API + '/__session')).json();

const conf = fs.readFileSync(path.join(repo, 'deploy', 'ui-security-headers.conf'), 'utf8');
const hashes = execFileSync('node', [path.join(ui, 'scripts', 'csp-hashes.mjs'), path.join(BUILD, 'index.html')], { encoding: 'utf8' }).trim();
const CSP = conf.match(/add_header Content-Security-Policy "([^"]*)"/)[1].replace('@SCRIPT_HASHES@', hashes);
// The session tests' grant table is keyed by project alone, so the Huddle-Organization scope header the page sends is
// dropped here (a stand-in for the real role table; it changes no handler behaviour).
const dropOrg = (h) => (delete h['huddle-organization'], h);
const srv = http
	.createServer((req, res) => {
		const u = new URL(req.url, 'http://x');
		if (u.pathname.startsWith('/api/') || u.pathname.startsWith('/__')) {
			const up = http.request(API + u.pathname + u.search, { method: req.method, headers: dropOrg({ ...req.headers, host: new URL(API).host }) }, (r) => {
				res.writeHead(r.statusCode, r.headers);
				r.pipe(res);
			});
			up.on('error', () => res.writeHead(502).end());
			req.pipe(up);
			return;
		}
		let f = path.join(BUILD, u.pathname);
		if (!fs.existsSync(f) || fs.statSync(f).isDirectory()) f = path.join(BUILD, 'index.html');
		res.setHeader('Content-Security-Policy', CSP);
		res.setHeader('content-type', { '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.json': 'application/json' }[path.extname(f)] || 'text/html');
		res.end(fs.readFileSync(f));
	})
	.listen(0);
const base = `http://127.0.0.1:${srv.address().port}`;

const { chromium } = loadPlaywright();
const browser = await chromium.launch({ executablePath: findChrome() });
let failed = 0;
const check = (name, ok, evidence) => {
	if (!ok) failed++;
	console.log(`${ok ? 'PASS' : 'FAIL'}  ${name}${evidence === undefined ? '' : '  =>  ' + (typeof evidence === 'string' ? evidence : JSON.stringify(evidence))}`);
};
const launches = async () => (await (await fetch(API + '/__launches')).json()) ?? [];

let lastPage = null;
async function newPage() {
	const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });
	await ctx.addCookies([{ name: sess.name, value: sess.value, url: base }]);
	const page = await ctx.newPage();
	lastPage = page;
	page.on('response', (r) => {
		if (r.url().includes('/api/') && (r.status() >= 400 || process.env.TRACE) && !r.url().includes('listing/stream')) console.log(`  (api ${r.status()} ${r.url().replace(base, '')}) ${r.status() >= 400 ? '' : ''}`);
		if (r.status() >= 400 && process.env.TRACE) r.text().then((t) => console.log('    ' + t.slice(0, 200))).catch(() => {});
	});
	return { ctx, page };
}
const optionTexts = (sel) => sel.evaluate((s) => [...s.options].map((o) => o.textContent));
async function layout(page, label) {
	const r = await page.evaluate(() => {
		const el = document.scrollingElement;
		const small = [...document.querySelectorAll('select[aria-label=Provider], select[aria-label=Model]')].map((e) => Math.round(e.getBoundingClientRect().height)).filter((h) => h < 44);
		return { sw: el.scrollWidth, iw: window.innerWidth, small };
	});
	check(`${label}: no horizontal scroll`, r.sw <= r.iw, `${r.sw}/${r.iw}`);
	check(`${label}: the provider and model selects are 44px or taller`, r.small.length === 0, r.small);
}

try {
	// 1. The picker lists the caller's subscription (not another user's), narrows the models, and a launch carries no key.
	{
		const { ctx, page } = await newPage();
		await page.goto(`${base}/?new=1`);
		await page.getByRole('button', { name: /Advanced options/ }).click({ timeout: 15000 });
		const provider = page.getByLabel('Provider');
		await provider.waitFor({ timeout: 15000 });
		const texts = await optionTexts(provider);
		check('390px: the provider select lists my subscription by name', texts.includes('My Claude subscription: work'), texts);
		check("390px: another user's subscription is not listed", !texts.some((t) => /theirs/.test(t)), texts);
		check('390px: the account email of the subscription is nowhere on the page', !(await page.content()).includes('private-5d0c'));
		await provider.selectOption({ label: 'My Claude subscription: work' });
		const models = await optionTexts(page.getByLabel('Model'));
		check('390px: the model select narrows to the Claude models', JSON.stringify(models) === JSON.stringify(['sonnet', 'opus', 'haiku']), models);
		await layout(page, '390px picker');
		await page.locator('.ProseMirror').first().click();
		await page.keyboard.type('hello from my plan');
		await page.getByRole('button', { name: 'Start session' }).click();
		for (let i = 0; i < 100 && (await launches()).length === 0; i++) await new Promise((r) => setTimeout(r, 100));
		const l = await launches();
		check('a session was launched', l.length === 1, l.length);
		const e = l[0]?.env ?? {};
		check('the planned env mounts the subscription and names it HUDDLE_PROVIDER=subscription', e.HUDDLE_PROVIDER === 'subscription' && !!e.CLAUDE_SECURESTORAGE_CONFIG_DIR && e.HUDDLE_MODEL === 'sonnet', { HUDDLE_PROVIDER: e.HUDDLE_PROVIDER, HUDDLE_MODEL: e.HUDDLE_MODEL, dir: e.CLAUDE_SECURESTORAGE_CONFIG_DIR });
		check('the planned env has no API key, base URL or OAuth token', !['ANTHROPIC_API_KEY', 'ANTHROPIC_BASE_URL', 'ANTHROPIC_AUTH_TOKEN', 'CLAUDE_CODE_OAUTH_TOKEN'].some((k) => k in e), Object.keys(e));
		check('the launch is on the chosen subscription, with narrow Anthropic egress', !!l[0]?.subscription_id && (l[0].provider_egress ?? []).length > 0, l[0]?.provider_egress);
		await ctx.close();
	}

	// 2. The personal default: turn it on in Account, and a new session starts on the subscription.
	{
		const { ctx, page } = await newPage();
		await page.goto(`${base}/?new=1`);
		await page.getByRole('button', { name: /Advanced options/ }).click({ timeout: 15000 });
		await page.getByLabel('Provider').waitFor({ timeout: 15000 });
		check('390px: setting off, the picker starts on the project default provider', !(await page.getByLabel('Provider').inputValue()).startsWith('subscription:'));
		await page.goto(`${base}/account/subscriptions`);
		const box = page.getByLabel('Launch my sessions on my subscription by default');
		await box.waitFor();
		await page.waitForFunction(() => !document.querySelector('input[type=checkbox]')?.disabled);
		await box.check();
		await page.waitForFunction(() => document.querySelector('input[type=checkbox]')?.checked);
		const rowH = await page.locator('label.row').evaluate((el) => Math.round(el.getBoundingClientRect().height));
		check('390px account: the setting row is 44px or taller, with no horizontal scroll', rowH >= 44 && (await page.evaluate(() => document.scrollingElement.scrollWidth <= innerWidth)), rowH);
		await page.goto(`${base}/?new=1`);
		await page.getByRole('button', { name: /Advanced options/ }).click({ timeout: 15000 });
		await page.getByLabel('Provider').waitFor({ timeout: 15000 });
		await page.waitForFunction(() => document.querySelector('select[aria-label=Provider]')?.value.startsWith('subscription:'), null, { timeout: 5000 }).catch(() => {});
		const v = await page.getByLabel('Provider').inputValue();
		check('390px: setting on, the picker starts on my subscription', v.startsWith('subscription:'), v);
		check('390px: and the model on sonnet', (await page.getByLabel('Model').inputValue()) === 'sonnet');
		await ctx.close();
	}
} catch (e) {
	failed++;
	if (lastPage) console.log('  page text: ' + (await lastPage.evaluate(() => document.body.innerText).catch(() => '?')).replace(/\s+/g, ' ').slice(0, 600));
	console.log('FAIL  the probe threw: ' + (e && e.stack ? e.stack.split('\n').slice(0, 4).join(' | ') : e));
}

await browser.close();
srv.close();
fs.writeFileSync(addrFile + '.stop', '');
await new Promise((r) => goServer.on('exit', r));
console.log(failed === 0 ? 'ALL PASS' : `${failed} FAILED`);
process.exit(failed === 0 ? 0 : 1);
