// Drives Account > Subscriptions and the Sign in with Claude dialog (IMM-2957) in a REAL Chromium against the real
// router and the real login relay (server/claudesubscriptions_proof_test.go), with the relay's launcher stubbed at the
// hub seam, at 1280 and 390 px. Exits 1 if any check fails.
//
//   pnpm build && node scripts/subscriptions-browser.mjs
//
// Needs: a built ui/build, Go, a Chromium (CHROME=/path/to/chrome-headless-shell, or one in ~/.cache/ms-playwright) and
// `playwright-core` (PLAYWRIGHT_CORE=/dir/with/node_modules). SUBS_PROOF_BIN may name a precompiled `go test -c ./server`
// binary, run from server/. Not run in CI (no browser there).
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
	if (fs.existsSync(cache)) {
		for (const d of fs.readdirSync(cache).sort().reverse()) {
			if (!d.startsWith('chromium_headless_shell')) continue;
			const sub = fs.readdirSync(path.join(cache, d)).find((x) => x.startsWith('chrome-headless-shell-'));
			const p = sub && path.join(cache, d, sub, 'chrome-headless-shell');
			if (p && fs.existsSync(p)) return p;
		}
	}
	throw new Error('no Chromium found: set CHROME=/path/to/chrome-headless-shell');
}

// The Go proof server.
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'subs-proof-'));
const addrFile = path.join(dir, 'addr');
const env = { ...process.env, HUDDLE_SUBSCRIPTIONS_PROOF_ADDRFILE: addrFile };
const goServer = process.env.SUBS_PROOF_BIN
	? spawn(process.env.SUBS_PROOF_BIN, ['-test.run', 'TestSubscriptionsProofServer', '-test.count=1'], { env, cwd: path.join(repo, 'server'), stdio: 'inherit' })
	: spawn('go', ['test', './server', '-run', 'TestSubscriptionsProofServer', '-count=1', '-timeout', '15m'], { env, cwd: repo, stdio: 'inherit' });
for (let i = 0; i < 1800 && !fs.existsSync(addrFile); i++) await new Promise((r) => setTimeout(r, 100));
if (!fs.existsSync(addrFile)) {
	console.error('the proof server did not start');
	goServer.kill();
	process.exit(2);
}
const API = fs.readFileSync(addrFile, 'utf8');
const sess = await (await fetch(API + '/__session')).json();
const GOOD = sess.good_code;

// The built UI under the policy exactly as nginx sends it, with /api/ and /__ passed to the Go server.
const conf = fs.readFileSync(path.join(repo, 'deploy', 'ui-security-headers.conf'), 'utf8');
const hashes = execFileSync('node', [path.join(ui, 'scripts', 'csp-hashes.mjs'), path.join(BUILD, 'index.html')], { encoding: 'utf8' }).trim();
const CSP = conf.match(/add_header Content-Security-Policy "([^"]*)"/)[1].replace('@SCRIPT_HASHES@', hashes);
const srv = http
	.createServer((req, res) => {
		const u = new URL(req.url, 'http://x');
		if (u.pathname.startsWith('/api/') || u.pathname.startsWith('/__')) {
			const up = http.request(API + u.pathname + u.search, { method: req.method, headers: { ...req.headers, host: new URL(API).host } }, (r) => {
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
const serverLog = async () => (await (await fetch(API + '/__log')).json());

async function newPage(w, h, clipboard) {
	const ctx = await browser.newContext({ viewport: { width: w, height: h }, hasTouch: w < 500, isMobile: w < 500, ...(clipboard ? { permissions: ['clipboard-read', 'clipboard-write'] } : {}) });
	await ctx.addCookies([{ name: sess.name, value: sess.value, url: base }]);
	const page = await ctx.newPage();
	await page.addInitScript(() => {
		window.__v = [];
		document.addEventListener('securitypolicyviolation', (e) => window.__v.push(e.violatedDirective));
	});
	return { ctx, page };
}

// Layout: no horizontal scroll, every control in the dialog and list at least 44px tall.
async function layout(page, label) {
	const r = await page.evaluate(() => {
		const el = document.scrollingElement;
		const small = [...document.querySelectorAll('[role=alertdialog] button, [role=alertdialog] input, [role=alertdialog] a.button, .actions button, .subs > div > button')]
			.filter((e) => e.getBoundingClientRect().width > 0)
			.map((e) => ({ t: (e.textContent || e.id || '').trim().slice(0, 24), h: Math.round(e.getBoundingClientRect().height) }))
			.filter((x) => x.h < 44);
		return { sw: el.scrollWidth, iw: window.innerWidth, small };
	});
	check(`${label}: no horizontal scroll`, r.sw <= r.iw, `${r.sw}/${r.iw}`);
	check(`${label}: every control is 44px or taller`, r.small.length === 0, r.small);
}

// Where could the code have gone? The address, either storage, cookies, the page text, and the server's logs.
async function noCodeAnywhere(page, label, code) {
	const frag = code.split('#')[0].slice(0, 16);
	const here = await page.evaluate(() => JSON.stringify({ href: location.href, ls: { ...localStorage }, ss: { ...sessionStorage }, ck: document.cookie, html: document.body.innerHTML }));
	check(`${label}: the code is not in the address, storage, cookies or the page`, !here.includes(frag), here.includes(frag) ? 'FOUND' : undefined);
	const log = await serverLog();
	check(`${label}: the server never logged the code`, !log.server_log.includes(frag));
}

async function scenario(w, h) {
	const tag = `${w}px`;
	const { ctx, page } = await newPage(w, h, true);
	await page.goto(base + '/account/subscriptions');
	await page.getByRole('heading', { name: 'Subscriptions' }).waitFor();
	check(`${tag}: Private to you is shown`, (await page.getByText('Private to you').count()) > 0);
	await layout(page, `${tag} list`);

	// Add, with a name; the sign-in opens in a new tab with the relay's address.
	await page.getByRole('button', { name: 'Add Claude subscription' }).click();
	const dlg = page.getByRole('alertdialog');
	await dlg.waitFor();
	const text = await dlg.innerText();
	check(`${tag}: the dialog says Claude Code running in Huddle, account risk, and links the terms`, /Claude Code running in Huddle/.test(text) && /own account risk/.test(text) && (await dlg.locator('a[href="https://code.claude.com/docs/en/legal-and-compliance"]').count()) === 1);
	await layout(page, `${tag} dialog (form)`);
	const goodBefore = ((await serverLog()).codes_received || []).filter((c) => c === GOOD).length;
	await dlg.getByLabel('Name (optional)').fill('Personal');
	const popup = ctx.waitForEvent('page', { timeout: 8000 }).catch(() => null);
	await dlg.getByRole('button', { name: 'Sign in with Claude' }).click();
	const field = dlg.getByLabel('Paste the code shown after you sign in');
	await field.waitFor();
	const tab = await popup;
	check(`${tag}: the sign-in address opened in a new tab`, !!tab && /^https:\/\/claude\.(ai|com)\/.*authorize/.test(tab.url()), tab ? tab.url() : 'no tab');
	if (tab) await tab.close().catch(() => {});
	check(`${tag}: the fallback link has the address`, (await dlg.getByRole('link', { name: 'Open the Claude sign-in page' }).getAttribute('href')).includes('authorize?'));
	await layout(page, `${tag} dialog (code step)`);

	// The user goes to the other tab and comes back: the dialog and what was typed survive.
	await field.fill('half-typed');
	const other = await ctx.newPage();
	await other.goto('about:blank');
	await other.bringToFront();
	await new Promise((r) => setTimeout(r, 300));
	await page.bringToFront();
	check(`${tag}: switching tabs keeps the dialog and the field`, (await field.inputValue()) === 'half-typed' && (await dlg.count()) === 1);
	await other.close();

	// Paste button: refused clipboard falls back to a hint; a granted one fills the field.
	await ctx.clearPermissions();
	await dlg.getByRole('button', { name: 'Paste' }).click();
	await page.getByTestId('paste-hint').waitFor();
	check(`${tag}: a refused clipboard shows the hint`, /did not allow pasting/.test(await page.getByTestId('paste-hint').innerText()));
	await ctx.grantPermissions(['clipboard-read', 'clipboard-write'], { origin: base });
	await page.evaluate((c) => navigator.clipboard.writeText(c), 'WRONGcode0123456789#state');
	await dlg.getByRole('button', { name: 'Paste' }).click();
	await page.waitForFunction(() => document.getElementById('sub-code').value.startsWith('WRONGcode'));
	check(`${tag}: the Paste button fills the field from the clipboard`, (await field.inputValue()) === 'WRONGcode0123456789#state');

	// A wrong code: the reason is shown, the code is spent and nowhere.
	await dlg.getByRole('button', { name: 'Finish sign-in' }).click();
	await page.getByTestId('signin-error').waitFor();
	const reason = await page.getByTestId('signin-error').innerText();
	check(`${tag}: a wrong code shows the reason`, /Login failed: Invalid code/.test(reason), reason);
	check(`${tag}: the reason does not carry the code`, !reason.includes('WRONGcode0123'));
	await noCodeAnywhere(page, `${tag} after a wrong code`, 'WRONGcode0123456789#state');
	await layout(page, `${tag} dialog (error)`);

	// Retry on the same subscription, then the right code (typed, with Enter).
	await dlg.getByRole('button', { name: 'Try again' }).click();
	await field.waitFor();
	check(`${tag}: a retry starts empty`, (await field.inputValue()) === '');
	const urlBefore = page.url();
	await field.fill(GOOD);
	await field.press('Enter');
	await page.getByTestId('signin-done').waitFor();
	check(`${tag}: success shows the account email`, /owner@example\.com/.test(await page.getByTestId('signin-done').innerText()));
	check(`${tag}: submitting did not navigate`, page.url() === urlBefore, page.url());
	await noCodeAnywhere(page, `${tag} after the good code`, GOOD);
	const log = await serverLog();
	check(`${tag}: the relay received exactly the code that was sent, once`, log.codes_received.filter((c) => c === GOOD).length - goodBefore === 1, log.codes_received.length);
	await dlg.getByRole('button', { name: 'Close' }).click();
	const row = page.locator('li.sub', { hasText: 'Personal' });
	await row.waitFor();
	check(`${tag}: the list shows signed in, the account and default`, /Signed in/.test(await row.innerText()) && /owner@example\.com/.test(await row.innerText()) && /Default/.test(await row.innerText()));
	await layout(page, `${tag} list with a row`);

	// 409: a sign-in already running (started outside the dialog) offers cancel and retry.
	const id = (await (await ctx.request.get(base + '/api/v1/me/subscriptions')).json()).subscriptions[0].id;
	const started = await ctx.request.post(`${base}/api/v1/me/subscriptions/${id}/login`);
	check(`${tag}: a sign-in started outside the dialog`, started.status() === 200, started.status());
	await row.getByRole('button', { name: 'Sign in again' }).click();
	await dlg.getByRole('button', { name: 'Sign in with Claude' }).click();
	await page.getByTestId('signin-error').waitFor();
	check(`${tag}: a 409 offers cancel and retry`, (await dlg.getByRole('button', { name: 'Cancel the running sign-in' }).count()) === 1 && (await dlg.getByRole('button', { name: 'Try again' }).count()) === 1);
	await dlg.getByRole('button', { name: 'Cancel the running sign-in' }).click();
	await dlg.getByText(/running sign-in was cancelled/).waitFor();
	await dlg.getByRole('button', { name: 'Sign in with Claude' }).click();
	await field.waitFor();
	check(`${tag}: after the cancel, a new sign-in starts`, true);

	// Closing mid-login cancels it: a new start is not a 409.
	await dlg.getByRole('button', { name: 'Cancel' }).click();
	await dlg.waitFor({ state: 'detached' });
	let again = { status: () => 0 };
	for (let i = 0; i < 20; i++) {
		again = await ctx.request.post(`${base}/api/v1/me/subscriptions/${id}/login`);
		if (again.status() !== 409) break;
		await new Promise((r) => setTimeout(r, 100));
	}
	check(`${tag}: closing the dialog cancelled the sign-in (a new start is not 409)`, again.status() === 200, again.status());
	await ctx.request.delete(`${base}/api/v1/me/subscriptions/${id}/login`);

	// Rename, a second subscription made default, sign out, delete.
	await row.getByRole('button', { name: 'Rename' }).click();
	await page.getByLabel('Name (empty clears it)').fill('Work');
	await layout(page, `${tag} rename dialog`);
	await page.getByRole('alertdialog').getByRole('button', { name: 'Save' }).click();
	const work = page.locator('li.sub', { hasText: 'Work' });
	await work.waitFor();
	await page.getByRole('button', { name: 'Add Claude subscription' }).click();
	await dlg.getByRole('button', { name: 'Sign in with Claude' }).click();
	await field.waitFor();
	await dlg.getByRole('button', { name: 'Cancel' }).click();
	const unnamed = page.locator('li.sub', { hasText: 'Unnamed subscription' });
	await unnamed.waitFor();
	await unnamed.getByRole('button', { name: 'Make default' }).click();
	await unnamed.getByText('Default', { exact: true }).waitFor();
	check(`${tag}: make default moves the default`, (await work.getByText('Default', { exact: true }).count()) === 0);
	await work.getByRole('button', { name: 'Sign out' }).click();
	await page.getByRole('alertdialog').getByRole('button', { name: 'Sign out' }).click();
	await work.getByText(/Signed out/).waitFor();
	check(`${tag}: sign out shows signed out`, true);
	await work.getByRole('button', { name: 'Delete' }).click();
	await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).click();
	await work.waitFor({ state: 'detached' });
	check(`${tag}: delete removes the row`, true);
	await unnamed.getByRole('button', { name: 'Delete' }).click();
	await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).click();
	await unnamed.waitFor({ state: 'detached' });
	const v = await page.evaluate(() => window.__v);
	check(`${tag}: no CSP violation beyond the shell's one`, v.length <= 1, v);
	await ctx.close();
}

try {
	for (const [w, h] of [[1280, 800], [390, 800]]) await scenario(w, h);
} catch (e) {
	failed++;
	console.log('FAIL  the probe threw: ' + (e && e.stack ? e.stack : e));
} finally {
	fs.writeFileSync(addrFile + '.stop', '');
	await browser.close();
	srv.close();
	goServer.kill();
}
console.log(failed === 0 ? 'ALL PASS' : `${failed} FAILED`);
process.exit(failed === 0 ? 0 : 1);
