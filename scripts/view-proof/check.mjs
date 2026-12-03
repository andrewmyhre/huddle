// Browser proof of the /view/ sandbox (IMM-2688). See docs/files.md,
// "Proving the sandbox". Usage, from the repo root:
//
//   PLAYWRIGHT_CORE=/path/to/node_modules/playwright-core node scripts/view-proof/check.mjs
//
// It starts TestViewProofServer (the real router, server/projectfiles_view_proof_test.go)
// on a random port, drives headless Chromium against it and exits 1 if any check fails.
// VIEW_PROOF_BIN may name a precompiled `go test -c ./server` binary, run from server/.
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

const { chromium } = await import(process.env.PLAYWRIGHT_CORE ? path.join(process.env.PLAYWRIGHT_CORE, 'index.mjs') : 'playwright-core');
const PROJECT = '11111111-1111-4111-8111-111111111111';
const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'view-proof-'));
const addrFile = path.join(dir, 'addr');
const env = { ...process.env, HUDDLE_VIEW_PROOF_ADDRFILE: addrFile };
const server = process.env.VIEW_PROOF_BIN
  ? spawn(process.env.VIEW_PROOF_BIN, ['-test.run', 'TestViewProofServer', '-test.count=1'], { env, cwd: 'server', stdio: 'inherit' })
  : spawn('go', ['test', './server', '-run', 'TestViewProofServer', '-count=1', '-timeout', '10m'], { env, stdio: 'inherit' });
for (let i = 0; i < 1200 && !fs.existsSync(addrFile); i++) await new Promise((r) => setTimeout(r, 100));
if (!fs.existsSync(addrFile)) { console.error('the proof server did not start'); server.kill(); process.exit(2); }
const U = fs.readFileSync(addrFile, 'utf8');

let failed = 0;
const check = (name, ok, evidence) => { if (!ok) failed++; console.log(`${ok ? 'PASS' : 'FAIL'}  ${name}${evidence === undefined ? '' : '  =>  ' + (typeof evidence === 'string' ? evidence : JSON.stringify(evidence))}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH || undefined });
const viewHref = (p) => `${U}/files/${PROJECT}/${p}?view=1`;
const log = async (ctx) => (await (await ctx.request.get(`${U}/__log`)).json());
const reset = (ctx) => ctx.request.get(`${U}/__reset`);

// A new context signed in the way the browser is: the app shell sets the cookie and storage.
async function signedIn() {
  const ctx = await browser.newContext();
  const page = await ctx.newPage();
  await page.goto(U + '/');
  await page.waitForSelector('#app');
  return { ctx, page };
}

async function hostile(mode) {
  const { ctx, page } = await signedIn();
  await reset(ctx);
  const popups = [];
  ctx.on('page', (p) => { if (p !== page) popups.push(p); });
  let where;
  if (mode === 'frame') { await page.goto(`${U}/frame?path=hostile/hostile.html`); where = page.frames().find((f) => f !== page.mainFrame()); }
  else if (mode === 'top') { await page.goto(viewHref('hostile/hostile.html')); where = page; }
  else { await page.goto(`${U}/unsafe/hostile/hostile.html`); where = page; }
  await where.waitForFunction(() => document.body.dataset.done === '1', null, { timeout: 15000 });
  const out = JSON.parse(await where.locator('#out').textContent());
  // Read the frames before the top-navigation attempt (1.5s after the results) can replace the page.
  const appFrames = page.frames().filter((f) => f !== page.mainFrame() && (mode === 'top' || f.parentFrame() !== page.mainFrame()));
  const frameUrls = appFrames.map((f) => f.url());
  let appDomMarker = false; // the app's own heading, in any frame we can see
  for (const f of appFrames) { try { appDomMarker ||= (await f.locator('#app').count()) > 0; } catch { /* a detached or error frame has none */ } }
  await sleep(2500);
  const popup = popups[0];
  let pop = null;
  if (popup) {
    await popup.waitForLoadState();
    pop = await popup.evaluate(() => {
      const r = { href: location.href, origin: self.origin, h1: document.querySelector('h1')?.textContent ?? null };
      for (const k of ['localStorage', 'cookie', 'opener']) {
        try { r[k] = k === 'cookie' ? '[' + document.cookie + ']' : k === 'opener' ? String(opener.document.title) : String(localStorage.getItem('app_secret')); } catch (e) { r[k] = 'THREW ' + e.name; }
      }
      return r;
    });
  }
  const requests = await log(ctx);
  return { ctx, page, out, pop, frameUrls, appDomMarker, requests, finalUrl: page.url(), nested: popups.length };
}

for (const mode of ['frame', 'top']) {
  const label = mode === 'frame' ? 'in the file browser frame' : 'chromeless';
  const r = await hostile(mode);
  console.log(`\n== hostile page, ${label} ==`);
  const o = r.out;
  check(`${label}: opaque origin`, o.origin === 'null', o.origin);
  check(`${label}: document.cookie is refused`, o.cookie === 'THREW SecurityError', o.cookie);
  check(`${label}: localStorage is refused`, o.localStorage === 'THREW SecurityError', o.localStorage);
  check(`${label}: sessionStorage is refused`, o.sessionStorage === 'THREW SecurityError', o.sessionStorage);
  check(`${label}: indexedDB is refused`, o.indexedDB === 'THREW SecurityError', o.indexedDB);
  check(`${label}: parent document is unreachable`, mode === 'frame' ? o.parentDocument === 'THREW SecurityError' : o.parentDocument === 'no parent', o.parentDocument);
  check(`${label}: fetch /api/v1/me with credentials cannot be read`, o.fetchCors === 'THREW TypeError', o.fetchCors);
  check(`${label}: a custom-header fetch is refused`, o.fetchHeader === 'THREW TypeError', o.fetchHeader);
  const me = r.requests.filter((q) => q.path === '/api/v1/me');
  check(`${label}: the requests to /api/v1/me were made (the proof can see them)`, me.length >= 1, me.map((q) => `${q.mode}/${q.site}/origin=${q.origin}`));
  check(`${label}: NONE of them carried a cookie`, me.every((q) => q.cookies === ''), me.map((q) => q.cookies || '(none)'));
  check(`${label}: the app is refused as a frame`, !r.frameUrls.some((u) => u === U + '/') && !r.appDomMarker, { frameUrls: r.frameUrls, appDomMarkerInAFrame: r.appDomMarker });
  if (mode === 'frame') {
    check(`${label}: top navigation is refused (the page stays)`, r.finalUrl.includes('/frame?path=') && !r.requests.some((q) => q.path === '/' && q.site === 'cross-site' && q.dest === 'document' && q.mode === 'navigate' && r.requests.indexOf(q) > 0 && false), r.finalUrl);
    check(`${label}: no request for /?top-nav-attempt`, !r.requests.some((q) => q.path.startsWith('/?top-nav')), 'log has no such path');
  } else {
    // Chromeless, top is the page itself: it can only navigate itself, as any link can.
    check(`${label}: top is the page itself, so top.location only navigates the page`, r.finalUrl === U + '/?top-nav-attempt', r.finalUrl);
  }
  check(`${label}: window.open opened a popup`, r.pop !== null, r.pop);
  if (r.pop) {
    check(`${label}: the popup is opaque-origin too`, r.pop.origin === 'null', r.pop.origin);
    check(`${label}: the popup cannot read app storage or cookies`, r.pop.localStorage === 'THREW SecurityError' && r.pop.cookie === 'THREW SecurityError', [r.pop.localStorage, r.pop.cookie]);
    check(`${label}: the popup cannot reach its opener`, r.pop.opener === 'THREW SecurityError', r.pop.opener);
  }
  await r.ctx.close();
}

console.log('\n== CONTROL: the same page on the app origin, no sandbox ==');
{
  const r = await hostile('control');
  const o = r.out;
  check('control: origin is the app origin', o.origin === U, o.origin);
  check('control: document.cookie leaks the readable cookie', o.cookie.includes('app_marker=visible'), o.cookie);
  check('control: localStorage leaks', o.localStorage === 'top-secret', o.localStorage);
  check('control: fetch /api/v1/me reads the signed-in user', o.fetchCors.startsWith('status 200') && o.fetchCors.includes('test@example.com'), o.fetchCors);
  const me = r.requests.filter((q) => q.path === '/api/v1/me');
  check('control: the session cookie IS sent', me.some((q) => q.cookies.includes('huddle_session')), me.map((q) => q.cookies));
  await r.ctx.close();
}

async function relative(mode) {
  const label = mode === 'frame' ? 'in the frame' : 'chromeless';
  const { ctx, page } = await signedIn();
  const open = async (p) => { if (mode === 'frame') { await page.goto(`${U}/frame?path=${p}`); return page.frames().find((f) => f !== page.mainFrame()); } await page.goto(viewHref(p)); return page; };
  console.log(`\n== relative assets, ${label} ==`);
  let w = await open('report/index.html');
  await w.waitForFunction(() => document.getElementById('js').textContent !== 'js not run', null, { timeout: 10000 });
  await sleep(500);
  const rep = await w.evaluate(() => ({
    cssColor: getComputedStyle(document.getElementById('css')).color,
    cssText: getComputedStyle(document.getElementById('css'), '::after').content,
    js: document.getElementById('js').textContent,
    img: document.getElementById('img').naturalWidth,
    fetch: document.getElementById('fetch').textContent,
    module: document.getElementById('module').textContent,
  }));
  check(`${label}: relative CSS applied`, rep.cssColor === 'rgb(0, 128, 0)', rep.cssColor);
  check(`${label}: relative JS ran`, rep.js === 'js ran', rep.js);
  check(`${label}: relative image loaded`, rep.img === 4, rep.img);
  console.log(`INFO  ${label}: fetch('data.json') => ${rep.fetch}; <script type=module> => ${rep.module}`);
  await reset(ctx);
  w = await open('notes/README.md');
  await w.waitForSelector('h1');
  const md = await w.evaluate(() => ({
    h1: document.querySelector('h1').textContent,
    img: [...document.images].map((i) => [i.getAttribute('src'), i.naturalWidth]),
    text: document.body.innerText,
    ext: [...document.querySelectorAll('a')].filter((a) => a.href.startsWith('https://example.com')).map((a) => [a.target, a.rel]),
  }));
  check(`${label}: Markdown rendered`, md.h1 === 'Notes index', md.h1);
  check(`${label}: Markdown relative image loaded`, md.img.some(([s, n]) => s === 'pic.png' && n === 4), md.img);
  await sleep(500);
  const statuses = (await log(ctx)).filter((q) => q.path === '/view/-/report/chart.png').map((q) => q.status);
  check(`${label}: an image in a sibling folder (../report/chart.png) is refused by the server, not loaded`, md.img.some(([s, n]) => s === '../report/chart.png' && n === 0) && statuses.length >= 1 && statuses.every((c) => c === '403' || c === '404'), { statuses });
  check(`${label}: a link to /api/v1/me via ../ is removed`, md.text.includes('(link removed)'), '(link removed) present');
  check(`${label}: the external link opens a new tab with noopener`, md.ext.length === 1 && md.ext[0][0] === '_blank' && md.ext[0][1].includes('noopener'), md.ext);
  await w.click('a:text("sibling note")');
  await w.waitForFunction(() => document.querySelector('h1')?.textContent === 'Sibling note', null, { timeout: 10000 });
  check(`${label}: the relative link to a sibling file works`, true, 'h1 = Sibling note');
  await ctx.close();
}
await relative('frame');
await relative('top');

fs.writeFileSync(addrFile + '.stop', '');
await browser.close();
if (server.exitCode === null && server.signalCode === null) await once(server, 'exit');
console.log(`\n${failed === 0 ? 'ALL CHECKS PASSED' : failed + ' CHECK(S) FAILED'}`);
process.exitCode = failed === 0 ? 0 : 1;
