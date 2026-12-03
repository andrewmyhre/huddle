// Drives the message editor (IMM-2950) in a REAL Chromium under the real Content-Security-Policy, with the API mocked,
// and exits non-zero if anything differs from what it should send. happy-dom cannot type, paste with a real clipboard,
// or enforce a CSP; this is the check that does (the typed-autolink and typed-emphasis rules, the paste path, CSP reports).
//
//   pnpm build && node scripts/message-editor-browser.mjs
//
// Needs: a built ui/build, a Chromium (CHROME=/path/to/chrome-headless-shell, or one in ~/.cache/ms-playwright), and the
// `playwright-core` package (PLAYWRIGHT_CORE=/dir/with/node_modules, defaults to this repo's, then the current directory's).
// No dependency is added to ui/. Not run in CI (the CI image has no browser). Covers 1280 and 390 px.
import { createRequire } from 'node:module';
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';
import os from 'node:os';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

const ui = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const BUILD = process.env.BUILD || path.join(ui, 'build');

function loadPlaywright() {
	const bases = [process.env.PLAYWRIGHT_CORE, ui, process.cwd()].filter(Boolean);
	for (const b of bases) {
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

// The policy exactly as nginx sends it, with the build's own inline-script hashes.
const conf = fs.readFileSync(path.join(ui, '..', 'deploy', 'ui-security-headers.conf'), 'utf8');
const hashes = execFileSync('node', [path.join(ui, 'scripts', 'csp-hashes.mjs'), path.join(BUILD, 'index.html')], { encoding: 'utf8' }).trim();
const CSP = conf.match(/add_header Content-Security-Policy "([^"]*)"/)[1].replace('@SCRIPT_HASHES@', hashes);

const srv = http
	.createServer((req, res) => {
		const u = new URL(req.url, 'http://x');
		let f = path.join(BUILD, u.pathname);
		if (!fs.existsSync(f) || fs.statSync(f).isDirectory()) f = path.join(BUILD, 'index.html');
		res.setHeader('Content-Security-Policy', CSP);
		res.setHeader('content-type', { '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.json': 'application/json' }[path.extname(f)] || 'text/html');
		res.end(fs.readFileSync(f));
	})
	.listen(0);
const base = `http://127.0.0.1:${srv.address().port}`;

const T = '2020-01-01T00:00:00Z';
const SID = '11111111-1111-4111-8111-111111111111';
const me = { avatar: '', email: 'a@b.c', id: 'u1', multiple_organizations: false, name: 'Ann', roles: [{ role: 'Organization Owner', domain: 'org:o1' }] };
const orgs = [{ created_at: T, id: 'o1', name: 'Acme', personal: true, created_by: 'u1', slug: 'acme', updated_at: T }];
const projs = [{ id: 'p1', slug: 'web', name: 'Web', organization_id: 'o1', organization_slug: 'acme', created_at: T, updated_at: T }];
const sess = { id: SID, title: 'Fix login', created_by: 'u1', harness: 'claude-agent-sdk', provider_id: '11111111-1111-4111-8111-111111111112', provider_name: 'anth', model: 'claude-x', project_id: 'p1', status: 'running', summary: { end_reason: '', error_count: 0, errors: [], events: 0, final_answer: '', messages: 0, sub_agents: 0, tool_calls: 0, total_time_ms: 0, turns: 0, wall_time_ms: 0 }, unattended: false, created_at: T, updated_at: T };
const row = { id: SID, title: 'Fix login', status: 'idle', state: 'idle', waiting: false, attention: false, lost: false, detail: '', provider_name: 'anth', model: 'claude-x', created_by: 'u1', created_at: T, updated_at: new Date().toISOString(), state_since: T, sub_agents: [], organization: { id: 'o1', slug: 'acme', name: 'Acme' }, project: { id: 'p1', slug: 'web', name: 'Web' } };

// type: keys typed. paste: [html, text]. draft: a saved draft loaded on open. want: what must be POSTed.
// em / strong: counts of those elements that must be showing after the input (the typed-emphasis rules).
const TYPED = 'Vec<String> at C:\\tmp & a_b [x] 2 * 3 <path> see https://ex.com/a_b ok';
const SCEN = {
	typed: { type: TYPED, want: TYPED, noLinks: true },
	typedStars: { type: '2 * 3 * 4 and a*b*c', want: '2 * 3 * 4 and a*b*c', em: 0 },
	typedStarsBold: { type: 'a _ b _ c and 2 ** 3 ** 4', want: 'a _ b _ c and 2 ** 3 ** 4', em: 0, strong: 0 },
	typedDunder: { type: 'use __init__ and _private_var here', want: 'use __init__ and _private_var here', em: 0, strong: 0 },
	typedSnake: { type: '_snake_case_name_', want: '_snake_case_name_', em: 0, strong: 0 },
	typedBacktick: { type: 'it`s a `tick in prose', want: 'it`s a `tick in prose', code: 0 },
	typedCode: { type: 'run `ls -l` now', want: 'run `ls -l` now', code: 1 },
	typedEmphasis: { type: 'an *it* and **bo** here', want: 'an *it* and **bo** here', em: 1, strong: 1 },
	typedUrl: { type: 'go to https://ex.com/a_b now', want: 'go to https://ex.com/a_b now', noLinks: true },
	n1grep: { paste: [null, "grep -E 'foo\\.bar\\(x\\)\\$' file"], want: "grep -E 'foo\\.bar\\(x\\)\\$' file" },
	n1unc: { paste: [null, '\\\\server\\share'], want: '\\\\server\\share' },
	n1escapes: { paste: [null, 'C:\\!x and a\\*b and \\_ and \\\\'], want: 'C:\\!x and a\\*b and \\_ and \\\\' },
	n2stars: { paste: [null, '2 * 3 * 4 and a*b*c'], want: '2 * 3 * 4 and a*b*c' },
	unclosedFence: { paste: [null, '```js\nconst a = 1;\nno closing'], want: '```js\nconst a = 1;\nno closing', noPre: true },
	mixed: { paste: [null, 'Here is the log:\n# not heading?\n**bold** and\n  indented line\n- item\nERROR x'], want: 'Here is the log:\n# not heading?\n**bold** and\n  indented line\n- item\nERROR x' },
	trace: { paste: [null, 'Traceback:\n  File "a.py", line 1\n    x = 1\nValueError: bad'], want: 'Traceback:\n  File "a.py", line 1\n    x = 1\nValueError: bad', noLinks: true },
	fence: { paste: [null, '```js\nconst a = 1;\nif (a) {\n  go();\n}\n```'], want: '```js\nconst a = 1;\nif (a) {\n  go();\n}\n```' },
	list: { paste: [null, '- one\n- two\n  - nested'], want: '- one\n- two\n  - nested' },
	mdtable: { paste: [null, '| a | b |\n|---|---|\n| 1 | 2 |'], want: '| a | b |\n|---|---|\n| 1 | 2 |' },
	htmltable: { paste: ['<table><tr><th>name</th><th>qty</th></tr><tr><td>apple</td><td>3</td></tr></table>', 'name\tqty\napple\t3'], want: 'name\tqty\napple\t3' },
	hostile: { paste: ['<p onclick="alertX()" style="color:red">hi<img src=x onerror="alertX()"><script>alertX()</script><style>p{color:red}</style><a href="javascript:alertX()">lnk</a><iframe src="//x"></iframe></p>', 'hi lnk'], want: 'hi lnk', hostile: true },
	draftTable: { draft: '| a | b |\n|---|---|\n| 1 | 2 |', want: '| a | b |\n|---|---|\n| 1 | 2 |' },
	draftPath: { draft: 'use <path> and Vec<String> here', want: 'use <path> and Vec<String> here' },
	draftIndent: { draft: 'code:\n    x = 1\n    y = 2', want: 'code:\n    x = 1\n    y = 2' },
	draftHtml: { draft: '<div>\n\nhello\n</div>', want: '<div>\n\nhello\n</div>' },
	draftBackslash: { draft: 'C:\\!x and a\\*b', want: 'C:\\!x and a\\*b' },
	draftGrep: { draft: "grep -E 'foo\\.bar\\(x\\)\\$' file", want: "grep -E 'foo\\.bar\\(x\\)\\$' file" }
};

// IMM-2951: mentions, drop and paste. `steps` run after the click, in order: {type}, {press, times}, {wait}, {options: names that
// the list must show}, {paste: [html, text]}, {pasteFile}, {drop: with text too}, {ime}. `mentions` are the ids the first POST must carry
// (and the resend must carry the same); `thumbs` the attachments showing; `text` (with `noSend`) what the field shows when nothing is sent.
const L = (n) => ({ press: 'ArrowLeft', times: n });
const ADA = 'Ada Lovelace In this session';
Object.assign(SCEN, {
	mentionEnd: { steps: [{ type: 'hi @ad' }, { options: [ADA] }, { press: 'Enter' }], want: 'hi @Ada Lovelace ', mentions: ['u2'] },
	mentionMid: { steps: [{ type: 'hello world' }, L(5), { type: '@ad' }, { options: [ADA] }, { press: 'Enter' }], want: 'hello @Ada Lovelace world', mentions: ['u2'] },
	mentionTap: { steps: [{ type: 'hello world' }, L(5), { type: '@bea' }, { options: ['Bea Shaw Invited'] }, { tap: 'Bea Shaw' }], want: 'hello @Bea Shaw world', mentions: ['u3'] },
	mentionSecondLine: { steps: [{ type: 'one' }, { press: 'Shift+Enter' }, { type: 'say now' }, L(3), { type: '@ad' }, { options: [ADA] }, { press: 'Tab' }], want: 'one\nsay @Ada Lovelace now', mentions: ['u2'] },
	mentionEmail: { steps: [{ type: 'mail bob@ad' }, { wait: 200 }, { options: [] }], want: 'mail bob@ad', mentions: [] },
	mentionUndo: { steps: [{ type: 'say now' }, L(3), { type: '@ad' }, { options: [ADA] }, { press: 'Enter' }, { wait: 100 }, { press: 'Control+z' }], want: 'say @adnow', mentions: [] },
	mentionEdited: { steps: [{ type: 'hi @ad' }, { options: [ADA] }, { press: 'Enter' }, { press: 'Backspace', times: 3 }], want: 'hi @Ada Lovela', mentions: [] },
	// A restored draft mentions who was picked (the ids are stored with it), unless the name was edited after, and an old draft with no ids still loads.
	mentionDraft: { draft: 'hello @Ada Lovelace world', draftMentions: [{ id: 'u2', name: 'Ada Lovelace' }], want: 'hello @Ada Lovelace world', mentions: ['u2'] },
	mentionDraftEdited: { draft: 'hello @Ada Lovela world', draftMentions: [{ id: 'u2', name: 'Ada Lovelace' }], want: 'hello @Ada Lovela world', mentions: [] },
	mentionDraftOld: { draft: 'hello @Ada Lovelace world', want: 'hello @Ada Lovelace world', mentions: [] },
	pasteCaption: { steps: [{ pasteFile: 'shot.png', html: '<p>Caption text here</p><img src="https://x/a.png">' }], noSend: true, text: 'Caption text here', thumbs: 0 },
	// Shift+Enter is one newline character in the text, like the textarea's: sent, sent again after a failed send, and the same as shown.
	shiftMid: { steps: [{ type: 'ab cd' }, L(2), { press: 'Shift+Enter' }], want: 'ab \ncd' },
	shiftEnd: { steps: [{ type: 'one' }, { press: 'Shift+Enter' }, { type: 'two' }], want: 'one\ntwo' },
	shiftTrailing: { steps: [{ type: 'one' }, { press: 'Shift+Enter' }], want: 'one\n' },
	shiftTwice: { steps: [{ type: 'one' }, { press: 'Shift+Enter', times: 2 }, { type: 'two' }], want: 'one\n\ntwo' },
	shiftList: { steps: [{ type: '- one' }, { press: 'Shift+Enter' }, { type: 'more' }], want: '- one\nmore' },
	shiftListDraft: { draft: '- one\nmore', want: '- one\nmore' },
	shiftCode: { steps: [{ type: '``` x' }, { press: 'Shift+Enter' }, { type: 'y' }], want: '```\nx\ny\n```' },
	shiftDraft: { draft: 'one\ntwo', want: 'one\ntwo' },
	imeTapEnd: { steps: [{ type: 'hi ' }, { imeTap: '@ad', pick: 'Ada Lovelace' }, { type: 'ok' }], want: 'hi @Ada Lovelace ok', mentions: ['u2'] },
	imeTapMid: { steps: [{ type: 'hello world' }, L(5), { imeTap: '@ad', pick: 'Ada Lovelace' }, { type: 'ok' }], want: 'hello @Ada Lovelace okworld', mentions: ['u2'] },
	pasteMid: { steps: [{ type: 'ab cd' }, L(2), { paste: [null, 'XY'] }], want: 'ab XYcd' },
	pasteRich: { steps: [{ paste: ['<p>Hello <b>bold</b> and <a href="https://ex.com/x">link</a></p>', 'Hello bold and link'] }], want: 'Hello **bold** and [link](https://ex.com/x)' },
	pasteImage: { steps: [{ type: 'see this' }, { pasteFile: 'shot.png' }], noSend: true, text: 'see this', thumbs: 1 },
	dropFile: { steps: [{ type: 'see this' }, { drop: 'a.txt' }], noSend: true, text: 'see this', thumbs: 1 },
	dropFileNamed: { steps: [{ type: 'see this' }, { drop: 'a.txt', alsoText: 'a.txt' }], noSend: true, text: 'see this', thumbs: 1 },
	imeComposition: { steps: [{ type: 'x ' }, { ime: '@ad' }], want: 'x @ad', mentions: [] }
});

async function pasteInto(ed, [html, text]) {
	await ed.evaluate(
		(e, [html, text]) => {
			const dt = new DataTransfer();
			if (html) dt.setData('text/html', html);
			if (text != null) dt.setData('text/plain', text);
			e.focus();
			e.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
		},
		[html, text]
	);
}

const { chromium } = loadPlaywright();
const browser = await chromium.launch({ executablePath: findChrome() });
const failures = [];
const table = [];
// The one report the page raises without the editor (a `style-src-attr` from the shell): more than that is the editor's.
const BASELINE_REPORTS = 1;

for (const [w, h] of [[1280, 800], [390, 800]]) {
	for (const [name, sc] of Object.entries(SCEN)) {
		if (process.env.ONLY && !new RegExp(process.env.ONLY).test(name)) continue;
		const ctx = await browser.newContext({ viewport: { width: w, height: h }, hasTouch: w < 500, isMobile: w < 500 });
		const p = await ctx.newPage();
		const posts = [];
		const bodies = [];
		await p.addInitScript(([draft, sid, picked]) => {
			window.__v = [];
			window.__x = 0;
			window.alertX = () => window.__x++;
			document.addEventListener('securitypolicyviolation', (e) => window.__v.push(e.violatedDirective));
			if (draft) localStorage.setItem('huddle.drafts.v1', JSON.stringify({ ['u1/s/' + sid]: { t: draft, at: Date.now(), ...(picked ? { m: picked } : {}) } }));
		}, [sc.draft || null, SID, sc.draftMentions || null]);
		await p.route('**/api/v1/**', (r) => {
			const u = r.request().url();
			const m = r.request().method();
			const j = (o, s = 200) => r.fulfill({ status: s, contentType: 'application/json', body: JSON.stringify(o) });
			if (/\/me(\?|$)/.test(u)) return j(me);
			if (/\/sessions\/[^/]+\/participants(\?|$)/.test(u)) return j({ participants: [{ user_id: 'u1', role: 'owner', state: 'joined', invited_at: T, invited_by: '', joined_at: T }, { user_id: 'u2', role: 'participant', state: 'joined', invited_at: T, invited_by: 'u1', joined_at: T }, { user_id: 'u3', role: 'participant', state: 'invited', invited_at: T, invited_by: 'u1', joined_at: null }], you: { can_invite: true, can_manage: true, state: 'joined' } });
			if (/\/projects\/[^/]+\/members(\?|$)/.test(u)) return j({ members: [{ user_id: 'u1' }, { user_id: 'u2' }, { user_id: 'u3' }] });
			if (/\/users(\?|$)/.test(u)) return j({ users: [{ subject: 'u1', name: 'Ann' }, { subject: 'u2', name: 'Ada Lovelace' }, { subject: 'u3', name: 'Bea Shaw' }] });
			if (/\/orgs(\?|$)/.test(u)) return j({ organizations: orgs });
			if (/\/activity(\?|$)/.test(u)) return j({ sessions: [row], items: [row] });
			if (/\/projects(\?|$)/.test(u)) return j({ projects: projs });
			if (/\/providers(\?|$)/.test(u)) return j({ providers: [{ id: sess.provider_id, name: 'anth', models: ['claude-x'], accepts_temperature: false, tier: 'organization' }], default: null });
			if (/\/events/.test(u)) return j({ events: [], next_after_seq: 0, has_more: false });
			if (m === 'POST' && /messages/.test(u)) {
				const body = JSON.parse(r.request().postData());
				posts.push(body.message);
				bodies.push(body);
				return j({}, 500); // a failed send: the text comes back
			}
			if (new RegExp('/sessions/' + SID + '(\\?|$)').test(u)) return j({ session: sess, messages: [], view: { roots: [], lost: false } });
			if (/\/sessions(\?|$)/.test(u)) return j({ sessions: [sess], items: [sess], next_cursor: null });
			if (/session-invitations/.test(u)) return j({ invitations: [] });
			return j({}, 404);
		});
		await p.goto(base + '/?session=' + SID);
		await p.waitForTimeout(2200);
		const ed = p.locator('[role=textbox]').first();
		const where = `${w}px ${name}`;
		if ((await ed.count()) === 0) {
			failures.push(`${where}: no editor on the page`);
			await ctx.close();
			continue;
		}
		await ed.click();
		if (sc.type) await p.keyboard.type(sc.type);
		if (sc.paste) await pasteInto(ed, sc.paste);
		const stepBad = [];
		for (const st of sc.steps ?? []) {
			if (st.type !== undefined) await p.keyboard.type(st.type);
			else if (st.press) for (let i = 0; i < (st.times ?? 1); i++) await p.keyboard.press(st.press);
			else if (st.wait) await p.waitForTimeout(st.wait);
			else if (st.options) {
				await p.waitForTimeout(250);
				const got = await p.locator('[role=option]').evaluateAll((os) => os.map((o) => o.textContent.replace(/\s+/g, ' ').trim()));
				if (JSON.stringify(got) !== JSON.stringify(st.options)) stepBad.push(`options ${JSON.stringify(got)} want ${JSON.stringify(st.options)}`);
			} else if (st.tap) await p.locator('[role=option]', { hasText: st.tap }).first().click();
			else if (st.paste) await pasteInto(ed, st.paste);
			else if (st.pasteFile) await ed.evaluate((e, [name, html]) => {
				const dt = new DataTransfer();
				dt.items.add(new File([new Uint8Array([137, 80, 78, 71])], name, { type: 'image/png' }));
				dt.setData('text/html', html || '<img src="file:///x/' + name + '">');
				e.focus();
				e.dispatchEvent(new ClipboardEvent('paste', { clipboardData: dt, bubbles: true, cancelable: true }));
			}, [st.pasteFile, st.html]);
			else if (st.drop) await ed.evaluate((e, [name, also]) => {
				const dt = new DataTransfer();
				dt.items.add(new File(['hello'], name, { type: 'text/plain' }));
				if (also) {
					dt.setData('text/uri-list', 'file:///x/' + also);
					dt.setData('text/plain', also);
				}
				const r = e.getBoundingClientRect();
				const at = { clientX: r.left + 10, clientY: r.top + 10 };
				for (const t of ['dragenter', 'dragover', 'drop']) e.dispatchEvent(new DragEvent(t, { dataTransfer: dt, bubbles: true, cancelable: true, ...at }));
			}, [st.drop, st.alsoText]);
			else if (st.imeTap) {
				// A tap on a suggestion while the keyboard's composition of the `@ad` is still open (a phone keyboard's usual state).
				const cdp = await ctx.newCDPSession(p);
				await cdp.send('Input.imeSetComposition', { text: st.imeTap, selectionStart: st.imeTap.length, selectionEnd: st.imeTap.length });
				await p.waitForTimeout(300);
				const opt = p.locator('[role=option]', { hasText: st.pick }).first();
				const box = await opt.boundingBox();
				if (!box) stepBad.push('no suggestion to tap during the composition');
				else {
					await p.mouse.click(box.x + box.width / 2, box.y + box.height / 2);
					await p.waitForTimeout(500);
				}
			} else if (st.ime) {
				const cdp = await ctx.newCDPSession(p);
				await cdp.send('Input.imeSetComposition', { text: st.ime, selectionStart: st.ime.length, selectionEnd: st.ime.length });
				await p.waitForTimeout(250);
				// An Enter while composing (keyCode 229) is the IME's, not a pick and not a send.
				await ed.evaluate((e) => e.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', keyCode: 229, isComposing: true, bubbles: true, cancelable: true })));
				await p.keyboard.insertText(st.ime);
			}
		}
		for (const b of stepBad) failures.push(`${where}: ${b}`);
		await p.waitForTimeout(150);
		const dom = await ed.evaluate((e) => ({ links: e.querySelectorAll('a').length, pre: e.querySelectorAll('pre').length, em: e.querySelectorAll('em').length, code: e.querySelectorAll('code').length, strong: e.querySelectorAll('strong').length }));
		const send = p.getByRole('button', { name: /^Send/ });
		if (sc.noSend) {
			const shown = (await ed.evaluate((e) => e.innerText)).replace(/\n+$/, '');
			const thumbs = await p.locator('ul[aria-label=Attachments] li').count();
			const nb = [...stepBad];
			if (shown !== sc.text) nb.push(`field shows ${JSON.stringify(shown)} want ${JSON.stringify(sc.text)}`);
			if (thumbs !== sc.thumbs) nb.push(`${thumbs} attachment(s), want ${sc.thumbs}`);
			for (const b of nb.slice(stepBad.length)) failures.push(`${where}: ${b}`);
			table.push(`${nb.length ? 'FAIL' : 'ok  '} ${where}  field ${JSON.stringify(shown)} attachments ${thumbs}`);
			await ctx.close();
			continue;
		}
		if (!(await send.isEnabled().catch(() => false))) {
			const shown = await ed.evaluate((e) => e.innerText);
			failures.push(`${where}: Send is disabled (nothing to send?) with ${JSON.stringify(shown)} showing`);
			table.push(`FAIL ${where}  Send disabled`);
			await ctx.close();
			continue;
		}
		await send.click({ timeout: 5000 });
		await p.waitForTimeout(450);
		const first = posts[0] ?? null;
		const after = await ed.evaluate((e) => e.innerText);
		await send.click({ timeout: 2000 }).catch(() => {});
		await p.waitForTimeout(350);
		const second = posts[1] ?? null;
		const rep = await p.evaluate(() => ({ v: window.__v, x: window.__x, bad: document.querySelectorAll('.ProseMirror script, .ProseMirror style, .ProseMirror iframe, .ProseMirror [onclick], .ProseMirror [style]').length }));

		const bad = [];
		if (first !== sc.want) bad.push(`POST ${JSON.stringify(first)} want ${JSON.stringify(sc.want)}`);
		if (second !== first) bad.push(`resend after a failed send posted ${JSON.stringify(second)}`);
		if (sc.mentions) {
			const m1 = JSON.stringify(bodies[0]?.mentions ?? []);
			const m2 = JSON.stringify(bodies[1]?.mentions ?? []);
			if (m1 !== JSON.stringify(sc.mentions)) bad.push(`mentions sent ${m1} want ${JSON.stringify(sc.mentions)}`);
			if (m2 !== m1) bad.push(`resend carried mentions ${m2}, first carried ${m1}`);
		}
		if (after.replace(/\n+$/, '') === '' && sc.want !== '') bad.push('the text was gone after a failed send');
		if (sc.noLinks && dom.links) bad.push(`${dom.links} link(s) made`);
		if (sc.noPre && dom.pre) bad.push('a code block was made');
		if (sc.em !== undefined && dom.em !== sc.em) bad.push(`${dom.em} <em>, want ${sc.em}`);
		if (sc.strong !== undefined && dom.strong !== sc.strong) bad.push(`${dom.strong} <strong>, want ${sc.strong}`);
		if (sc.code !== undefined && dom.code !== sc.code) bad.push(`${dom.code} <code>, want ${sc.code}`);
		if (sc.hostile && (rep.x || rep.bad)) bad.push(`hostile paste reached the document: ${JSON.stringify(rep)}`);
		if (rep.v.length > BASELINE_REPORTS) bad.push(`CSP reports: ${rep.v.join(', ')}`);
		for (const b of bad) failures.push(`${where}: ${b}`);
		table.push(`${bad.length ? 'FAIL' : 'ok  '} ${where}  POST ${JSON.stringify(first)}`);
		await ctx.close();
	}
}
await browser.close();
srv.close();
console.log(table.join('\n'));
if (failures.length) {
	console.error(`\n${failures.length} mismatch(es):\n` + failures.map((f) => '  ' + f).join('\n'));
	process.exit(1);
}
console.log(`\nall ${table.length} cases match`);
