// Regenerates docs/design/nav-review-images/*.png for docs/design/nav-review.md.
//   Build the ui from origin/main (pnpm install && pnpm build in ui/), then:
//   UI_BUILD=<ui>/build PW_DIR=<dir with node_modules/playwright-core> node shots.mjs [r1 r2 ...]
// "Before" is the real UI at 390x844 with the API mocked (mock.mjs). "After" injects DOM and CSS into the same page
// using the app's own tokens (var(--surface), var(--accent), ...) so it reads as native. Nothing here is shipped code.
import { start, SID, sessions } from './mock.mjs';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const OUT = path.dirname(fileURLToPath(import.meta.url));
const only = process.argv.slice(2);
const want = (id) => only.length === 0 || only.includes(id);
const h = await start();
const { page } = h;
const report = [];

// ---- helpers ----
async function save(name, clip, parts) {
  // clip: {x,y,width,height} in CSS px; parts: optional list of clips stacked into one image with labels.
  const tmp = path.join(OUT, `.tmp-${name}.png`);
  await page.screenshot({ path: tmp, clip });
  const out = path.join(OUT, `${name}.png`);
  execFileSync('python3', ['-c', `from PIL import Image;i=Image.open('${tmp}').convert('RGB');i.quantize(48,method=Image.Quantize.MEDIANCUT,dither=Image.Dither.NONE).save('${out}',optimize=True)`]);
  fs.unlinkSync(tmp);
  const size = fs.statSync(out).size;
  report.push(`${name}.png ${size}`);
  if (size > 50000) console.log('WARN over 50KB', name, size);
}
// Stack several clips into one image, each with a small caption strip above it.
async function saveStack(name, items) {
  const files = [];
  for (let i = 0; i < items.length; i++) {
    const f = path.join(OUT, `.tmp-${name}-${i}.png`);
    await page.screenshot({ path: f, clip: items[i].clip });
    files.push([f, items[i].label]);
  }
  const out = path.join(OUT, `${name}.png`);
  const py = `
from PIL import Image, ImageDraw, ImageFont
import sys, json
files = json.loads(sys.argv[1]); out = sys.argv[2]
try: font = ImageFont.truetype('/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf', 22)
except Exception: font = ImageFont.load_default()
ims = [Image.open(f).convert('RGB') for f, _ in files]
W = max(i.width for i in ims); strip = 36
H = sum(i.height + strip for i in ims) + 8 * (len(ims) - 1)
c = Image.new('RGB', (W, H), 'white'); d = ImageDraw.Draw(c); y = 0
for (f, label), im in zip(files, ims):
    d.rectangle([0, y, W, y + strip], fill=(232, 234, 240)); d.text((10, y + 6), label, fill=(60, 66, 80), font=font)
    c.paste(im, (0, y + strip)); y += im.height + strip + 8
c.quantize(48, method=Image.Quantize.MEDIANCUT, dither=Image.Dither.NONE).save(out, optimize=True)
`;
  execFileSync('python3', ['-c', py, JSON.stringify(files), out]);
  files.forEach(([f]) => fs.unlinkSync(f));
  const size = fs.statSync(out).size;
  report.push(`${name}.png ${size}`);
  if (size > 50000) console.log('WARN over 50KB', name, size);
}
const checks = [];
async function must(label, sel, minChildren = 0) {
  const n = await page.evaluate(([s, m]) => { const e = document.querySelector(s); if (!e) return -1; const r = e.getBoundingClientRect(); return r.width > 0 && r.height > 0 ? Math.max(m, e.childElementCount || 1) : 0; }, [sel, minChildren]);
  checks.push(`${label}: ${sel} -> ${n > 0 ? 'ok' : 'MISSING/EMPTY'}`);
  if (n <= 0) throw new Error(`DOM check failed: ${label} ${sel}`);
}
const rect = (sel) => page.evaluate((s) => { const r = document.querySelector(s).getBoundingClientRect(); return { x: 0, y: Math.max(0, r.top), width: 390, height: r.height }; }, sel);
const go = async (p, wait = 2200) => { await page.goto(h.base + p); await page.waitForTimeout(wait); };
const css = (text) => page.addStyleTag({ content: text });
const ico = (d) => `<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="${d}"/></svg>`;
const BACK = 'M19 12H5M11 6l-6 6 6 6';
const CARET = 'M6 9l6 6 6-6';
const openMenu = async () => { await page.click('.menu-toggle'); await page.waitForTimeout(600); };
const closeAll = async () => { await page.keyboard.press('Escape'); await page.keyboard.press('Escape'); await page.waitForTimeout(300); };
const sheetBtn = (label) => `.menu-sheet button.entry:has(.label:text-is("${label}"))`;

// ================= R1: project and org in the session bar =================
if (want('r1')) {
  await go(`/?session=${SID}`);
  await must('R1 before bar', 'header.topbar .bar-title');
  const clip = { x: 0, y: 0, width: 390, height: 98 };
  await save('r1-before', clip);
  // Owner's layout: the bar is unchanged (44px, full title); the link is the first line of the page body, 44px tall, scrolls away.
  await page.evaluate(() => {
    const stage = document.querySelector('section.stage') || document.querySelector('main.dash');
    const a = document.createElement('a'); a.className = 'r1-chip'; a.href = '/projects/web';
    a.setAttribute('style', 'display:flex;align-items:center;gap:.35rem;height:44px;color:var(--accent-text);text-decoration:none;font-size:.95rem');
    a.innerHTML = '<span style="text-decoration:underline">Acme</span><span style="color:var(--ink-dim)">/</span><span style="text-decoration:underline">Web</span>';
    stage.insertBefore(a, stage.firstChild);
  });
  await must('R1 after chip', '.r1-chip');
  await save('r1-after', { x: 0, y: 0, width: 390, height: 260 });
}

// ================= R2: resume the last session =================
if (want('r2')) {
  await go('/');
  await must('R2 before form', '.new-inline');
  const clip = { x: 0, y: 52, width: 390, height: 330 };
  await save('r2-before', clip);
  await page.evaluate(() => {
    const sec = document.querySelector('.new-inline');
    const card = document.createElement('a'); card.href = '/?session=x'; card.id = 'r2-card';
    card.setAttribute('style', 'display:flex;align-items:center;gap:.6rem;justify-content:space-between;margin:0 0 .9rem;padding:.6rem .75rem;border:1px solid var(--accent);border-radius:var(--radius-m,12px);background:var(--surface);color:var(--ink);text-decoration:none');
    card.innerHTML = '<span style="min-width:0"><span style="display:block;font-size:.7rem;color:var(--ink-dim);text-transform:uppercase;letter-spacing:.04em">Resume</span><strong style="display:block;overflow:hidden;white-space:nowrap;text-overflow:ellipsis">Fix failing server tests</strong><span style="font-size:.75rem;color:var(--ink-dim)">Web &middot; Acme &middot; working</span></span><span style="flex:none;background:var(--accent);color:var(--text-on-accent);border-radius:var(--radius-s,8px);padding:.45rem .8rem;font-weight:600">Resume</span>';
    sec.insertBefore(card, sec.firstChild);
  });
  await must('R2 after card', '#r2-card');
  await save('r2-after', { x: 0, y: 52, width: 390, height: 400 });
}

// ================= R3: one org picker =================
if (want('r3')) {
  // Three pickers today: the switcher in the bar, the native select on /projects, the OrgFilter link in the Sessions popout.
  // the stack must be screenshotted while each state is live, so capture per-state clips immediately
  const capture = async (suffix) => {
    const files = [];
    const take = async (label, clip) => { const f = path.join(OUT, `.tmp-r3-${suffix}-${files.length}.png`); await page.screenshot({ path: f, clip }); files.push([f, label]); };
    await go('/?session=' + SID, 1500); // selects Acme, as the session's organization
    await go('/projects'); await must('R3 select', 'select');
    if (suffix === 'after') await page.evaluate(() => {
      const s = document.querySelector('select'); const host = s.closest('label,div,p') || s; host.id = 'r3-host';
      host.innerHTML = '<div style="display:flex;flex-direction:column;gap:.45rem;align-items:flex-start"><span><span style="color:var(--ink-dim)">Working in: </span><button type="button" style="background:none;border:0;padding:0;color:var(--accent-text);text-decoration:underline;font:inherit;cursor:pointer">Acme</button></span><label style="display:flex;gap:.45rem;align-items:center;font-size:.9rem"><input type="checkbox" style="width:1.1rem;height:1.1rem"> Show all organizations <span style="color:var(--ink-dim)">(view filter)</span></label></div>';
    });
    await take('1. Top bar: organization switcher (global)', { x: 0, y: 0, width: 390, height: 52 });
    const r = await page.evaluate(() => { let e = document.querySelector('#r3-host'); if (!e) { const s = document.querySelector('select'); e = s.closest('label,div,p') || s; } const b = e.getBoundingClientRect(); return { y: Math.max(52, b.top - 10), h: b.height + 20 }; });
    await take(suffix === 'before' ? '2. /projects: its own native select' : '2. /projects: same OrgFilter, as a view filter', { x: 0, y: r.y, width: 390, height: Math.min(r.h, 110) });
    await go('/?session=' + SID, 1800); await openMenu();
    await page.click(sheetBtn('Sessions')); await page.waitForTimeout(700);
    if (suffix === 'after') await page.evaluate(() => { const el = [...document.querySelectorAll('button')].find((b) => b.textContent.trim() === 'Acme' && b.getBoundingClientRect().top > 60); if (el) el.textContent = 'Showing: Acme'; });
    const p = await page.evaluate(() => { const b = [...document.querySelectorAll('button')].find((x) => /^(Showing: )?Acme$/.test(x.textContent.trim()) && x.getBoundingClientRect().top > 60); if (!b) return null; const r = b.getBoundingClientRect(); return { y: r.top - 8, h: r.height + 16 }; });
    if (!p) throw new Error('R3: popout OrgFilter not found');
    await take('3. Sessions popout: OrgFilter link', { x: 0, y: p.y, width: 390, height: p.h });
    return files;
  };
  for (const suffix of ['before', 'after']) {
    const files = await capture(suffix);
    const out = path.join(OUT, `r3-${suffix}.png`);
    const py = `
from PIL import Image, ImageDraw, ImageFont
import sys, json
files = json.loads(sys.argv[1]); out = sys.argv[2]
try: font = ImageFont.truetype('/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf', 20)
except Exception: font = ImageFont.load_default()
ims = [Image.open(f).convert('RGB') for f, _ in files]
W = max(i.width for i in ims); strip = 32
H = sum(i.height + strip for i in ims) + 8 * (len(ims) - 1)
c = Image.new('RGB', (W, H), 'white'); d = ImageDraw.Draw(c); y = 0
for (f, label), im in zip(files, ims):
    d.rectangle([0, y, W, y + strip], fill=(232, 234, 240)); d.text((10, y + 5), label, fill=(60, 66, 80), font=font)
    c.paste(im, (0, y + strip)); y += im.height + strip + 8
c.quantize(48, method=Image.Quantize.MEDIANCUT, dither=Image.Dither.NONE).save(out, optimize=True)
`;
    execFileSync('python3', ['-c', py, JSON.stringify(files), out]);
    files.forEach(([f]) => fs.unlinkSync(f));
    report.push(`r3-${suffix}.png ${fs.statSync(out).size}`);
  }
}

// ================= R4: bottom tab bar =================
if (want('r4')) {
  await go(`/?session=${SID}`);
  await openMenu();
  await must('R4 before sheet', '.menu-sheet');
  await save('r4-before', { x: 0, y: 0, width: 390, height: 520 });
  await closeAll();
  await go(`/?session=${SID}`);
  // Sessions as a bottom sheet: open the real popout, then re-seat it above the bar.
  await openMenu(); await page.click(sheetBtn('Sessions')); await page.waitForTimeout(700);
  await page.evaluate(() => { document.querySelectorAll('.menu-sheet, .menu-sheet *').forEach(() => {}); });
  const popSel = await page.evaluate(() => { const c = [...document.querySelectorAll('[popover]')].find((e) => e.matches(':popover-open') && /sessions/.test(e.id)); return c ? '#' + c.id : null; });
  checks.push('R4 popout selector: ' + popSel);
  await css(`
    .menu-sheet { display:none !important }
    ${popSel} { top:auto !important; bottom:60px !important; left:0 !important; right:0 !important; width:auto !important; max-height:58vh !important; border-radius:var(--radius-l,14px) var(--radius-l,14px) 0 0 !important; box-shadow:0 -6px 24px var(--shadow) !important }
    .r4-bar { inset:auto 0 0 0; margin:0; width:auto; border:0; padding:0; position:fixed; height:60px; display:flex; background:var(--page); border-top:1px solid var(--divider); z-index:2147483000 }
    .r4-bar button { flex:1; display:flex; flex-direction:column; align-items:center; justify-content:center; gap:2px; background:none; border:0; color:var(--ink-dim); font:inherit; font-size:.72rem }
    .r4-bar button[aria-current] { color:var(--accent-text); font-weight:600 }
    .r4-bar .plus { color:var(--text-on-accent); background:var(--accent); border-radius:50%; width:30px; height:30px; display:flex; align-items:center; justify-content:center; font-size:1.2rem; line-height:1 }
  `);
  await page.evaluate(() => {
    const g = (d) => `<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">${d}</svg>`;
    const bar = document.createElement('nav'); bar.className = 'r4-bar'; bar.id = 'r4-bar'; bar.setAttribute('aria-label', 'Primary');
    bar.innerHTML = `<button aria-current="page">${g('<rect x="3" y="4" width="7" height="16" rx="1"/><path d="M14 6h7M14 12h7M14 18h7"/>')}Sessions</button><button>${g('<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>')}Projects</button><button><span class="plus">+</span>New</button><button>${g('<circle cx="5" cy="12" r="1.5"/><circle cx="12" cy="12" r="1.5"/><circle cx="19" cy="12" r="1.5"/>')}More</button>`;
    // the popover is in the top layer: put the bar in it too, so it paints above the page
    bar.setAttribute('popover', 'manual'); document.body.appendChild(bar); bar.showPopover();
    // hide the top menu bar's hamburger: the bar replaces it; the org switcher stays
    document.querySelector('.menu-toggle').style.display = 'none';
  });
  await must('R4 after bar', '#r4-bar');
  await save('r4-after', { x: 0, y: 0, width: 390, height: 844 });
}

// ================= R5: New session on the project page =================
if (want('r5')) {
  await go('/projects/web');
  await must('R5 before project page', 'h1');
  const clip = { x: 0, y: 52, width: 390, height: 250 };
  await save('r5-before', clip);
  await page.evaluate(() => {
    const links = [...document.querySelectorAll('p.lede a')].find((a) => /Edit project/.test(a.textContent));
    const host = links.parentElement;
    const b = document.createElement('a'); b.id = 'r5-new'; b.href = '/?project=web';
    b.setAttribute('style', 'display:inline-flex;align-items:center;min-height:44px;padding:0 .9rem;background:var(--accent);color:var(--text-on-accent);border-radius:var(--radius-s,8px);font-weight:600;text-decoration:none;margin-left:auto');
    b.textContent = 'New session';
    host.style.display = 'flex'; host.style.alignItems = 'center'; host.style.gap = '1rem'; host.appendChild(b);
  });
  await must('R5 after button', '#r5-new');
  await save('r5-after', clip);
}

// ================= R6: org switch says so =================
if (want('r6')) {
  // A deep link to a Personal session while Acme was selected: the switcher flips with no word. Start in Acme, then follow the link in-app.
  await go('/?session=' + SID, 1800);
  const other = sessions.find((s) => s.org.slug === 'personal');
  await page.evaluate((n) => { const a = document.createElement('a'); a.href = `/?session=00000000-0000-4000-8000-0000000000${n}`; a.id = 'r6-link'; document.body.appendChild(a); a.click(); }, other.n);
  await page.waitForTimeout(2200);
  await must('R6 before bar', '.org-button');
  const clip = { x: 0, y: 0, width: 390, height: 330 };
  checks.push('R6 org now: ' + (await page.textContent('.org-name')));
  await save('r6-before', clip);
  await page.evaluate(() => {
    const t = document.createElement('div'); t.id = 'r6-toast'; t.setAttribute('role', 'status');
    t.setAttribute('style', 'position:fixed;left:12px;right:12px;top:110px;z-index:50;background:var(--ink);color:var(--page);border-radius:var(--radius-m,12px);padding:.65rem .85rem;box-shadow:0 4px 16px var(--shadow);display:flex;justify-content:space-between;gap:.75rem;font-size:.9rem');
    t.innerHTML = '<span>Switched to <strong>Personal</strong>, the organization of this session.</span><button style="background:none;border:0;color:inherit;text-decoration:underline;font:inherit">Undo</button>';
    document.body.appendChild(t);
  });
  await must('R6 after toast', '#r6-toast');
  await save('r6-after', clip);
}

// ================= R7: one breadcrumb =================
if (want('r7')) {
  await go('/projects/web');
  await must('R7 before backs', 'p.lede a');
  const clip = { x: 0, y: 52, width: 390, height: 250 };
  await save('r7-before', clip);
  await page.evaluate(() => {
    const links = [...document.querySelectorAll('p.lede a')].find((a) => /Back to projects/.test(a.textContent));
    const host = links.parentElement;
    host.innerHTML = '<nav id="r7-crumb" aria-label="Breadcrumb" style="display:flex;align-items:center;gap:.35rem;min-height:44px;font-size:.95rem"><a href="/projects" style="display:inline-flex;align-items:center;gap:.25rem;color:var(--accent-text);text-decoration:none"><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M19 12H5M11 6l-6 6 6 6"/></svg>Acme</a><span style="color:var(--ink-dim)">/</span><strong>Web</strong></nav>';
    const edit = document.createElement('a'); edit.href = '/projects?edit=x'; edit.textContent = 'Edit project'; host.appendChild(edit);
    const h1 = document.querySelector('h1'); if (h1) h1.style.marginBottom = '.25rem';
  });
  await must('R7 after crumb', '#r7-crumb');
  await save('r7-after', clip);
}

// ================= R8: current state for popout entries =================
if (want('r8')) {
  await go('/projects/web');
  await openMenu();
  await must('R8 before sheet', '.menu-sheet ul');
  const clip = { x: 0, y: 0, width: 390, height: 270 };
  await save('r8-before', clip);
  // Same look the Sessions entry gets when current (aria-current=page); Projects is current under /projects*.
  await page.evaluate(() => {
    const projects = [...document.querySelectorAll('.menu-sheet button.entry')].find((b) => /Projects/.test(b.textContent));
    projects.setAttribute('aria-current', 'page');
  });
  await must('R8 after current', '.menu-sheet button.entry[aria-current=page]');
  await save('r8-after', clip);
}

// ================= R9: one vocabulary =================
if (want('r9')) {
  await go('/?session=' + SID, 1800);
  await openMenu(); await page.click(sheetBtn('Sessions')); await page.waitForTimeout(800);
  const pop = await page.evaluate(() => { const e = [...document.querySelectorAll('[popover]')].find((x) => x.matches(':popover-open') && /sessions/.test(x.id)); const r = e.getBoundingClientRect(); return { x: 0, y: r.top, width: 390, height: Math.min(r.height, 330) }; });
  await must('R9 before popout', '[popover]:popover-open[id$=sessions]');
  await save('r9-before', pop);
  const n = await page.evaluate(() => {
    let n = 0;
    const root = [...document.querySelectorAll('[popover]')].find((x) => x.matches(':popover-open') && /sessions/.test(x.id));
    const w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    const map = [[/^\s*Needs you and running\s*$/i, 'Active'], [/^\s*History\s*$/, 'Closed']];
    const nodes = []; while (w.nextNode()) nodes.push(w.currentNode);
    for (const t of nodes) for (const [re, to] of map) if (re.test(t.nodeValue)) { t.nodeValue = to; n++; }
    return n;
  });
  checks.push('R9 renamed text nodes: ' + n);
  if (n < 2) throw new Error('R9: expected 2 renames, got ' + n);
  await save('r9-after', pop);
}

// ================= B1: command palette =================
if (want('b1')) {
  await go('/projects/web');
  await page.click('.org-button'); await page.waitForTimeout(600);
  await must('B1 before switcher', '.org-button[aria-expanded=true]');
  await save('b1-before', { x: 0, y: 0, width: 390, height: 190 });
  await page.keyboard.press('Escape'); await page.waitForTimeout(300);
  await page.evaluate((rows) => {
    const bar = document.createElement('button'); bar.id = 'b1-trigger';
    const veil = document.createElement('div'); veil.id = 'b1-palette'; veil.setAttribute('popover', 'manual'); veil.setAttribute('role', 'dialog'); veil.setAttribute('aria-label', 'Go to');
    veil.setAttribute('style', 'inset:0;margin:0;width:100%;height:100%;max-width:none;max-height:none;border:0;padding:0;background:var(--scrim);display:block');
    const glyph = { running: '◐', idle: '○', stopped: '■' };
    const row = (g, name, sub, tag) => `<div style="display:flex;align-items:center;gap:.6rem;min-height:48px;padding:0 .75rem;border-bottom:1px solid var(--divider)"><span style="width:1.2rem;text-align:center;color:var(--ink-dim)">${g}</span><span style="flex:1;min-width:0"><span style="display:block;overflow:hidden;white-space:nowrap;text-overflow:ellipsis;font-weight:600">${name}</span>${sub ? `<span style="font-size:.72rem;color:var(--ink-dim)">${sub}</span>` : ''}</span><span style="font-size:.7rem;color:var(--ink-dim);text-transform:uppercase;letter-spacing:.04em">${tag}</span></div>`;
    const grp = (t) => `<div style="padding:.5rem .75rem .25rem;font-size:.7rem;color:var(--ink-dim);text-transform:uppercase;letter-spacing:.05em;background:var(--surface)">${t}</div>`;
    const ss = rows.map((s) => row(glyph[s.status] || '○', s.title, `${s.project.name} &middot; ${s.org.name}`, s.status)).join('');
    veil.innerHTML = `<div style="margin:8px;background:var(--surface-raised);border:1px solid var(--divider);border-radius:var(--radius-l,14px);box-shadow:0 10px 30px var(--shadow);overflow:hidden;color:var(--ink)">
      <div style="display:flex;align-items:center;gap:.5rem;padding:.55rem .75rem;border-bottom:1px solid var(--divider)"><span style="color:var(--ink-dim)">&#128269;</span><div style="flex:1;min-height:40px;display:flex;align-items:center"><span style="color:var(--ink-dim)">Go to a session, project or page&hellip;</span></div><span title="Dictate" style="width:40px;height:40px;display:flex;align-items:center;justify-content:center;border:1px solid var(--border);border-radius:var(--radius-s,8px)">&#127908;</span></div>
      ${grp('Sessions, recent first (all organizations)')}${ss}${grp('Projects')}${row('▤', 'Web', 'Acme', 'project')}${row('▤', 'Notes', 'Personal', 'project')}${grp('Organizations and pages')}${row('▣', 'Personal', '', 'org')}${row('⚙', 'Settings', '', 'page')}</div>`;
    document.body.appendChild(veil); veil.showPopover();
  }, sessions.slice(0, 5));
  await must('B1 after palette', '#b1-palette');
  await save('b1-after', { x: 0, y: 0, width: 390, height: 640 });
}

// ================= B2: breadcrumb switcher =================
if (want('b2')) {
  await go('/projects/web');
  await must('B2 before bar', '.org-button');
  await save('b2-before', { x: 0, y: 0, width: 390, height: 130 });
  await page.evaluate((rows) => {
    const nav = document.querySelector('nav.menu');
    const seg = (t, strong, id) => `<button type="button" id="${id}" style="display:inline-flex;align-items:center;gap:2px;min-height:40px;padding:0 .45rem;background:${strong ? 'var(--surface)' : 'none'};border:1px solid ${strong ? 'var(--border)' : 'transparent'};border-radius:var(--radius-s,8px);color:var(--ink);font:inherit;font-weight:${strong ? 600 : 400};white-space:nowrap">${t}<svg viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2"><path d="M6 9l6 6 6-6"/></svg></button>`;
    const sep = '<span style="color:var(--ink-dim)">/</span>';
    const crumb = document.createElement('div'); crumb.id = 'b2-crumb'; crumb.setAttribute('style', 'display:flex;align-items:center;gap:.1rem;flex:1;min-width:0;margin-left:.5rem');
    crumb.innerHTML = `<button type="button" aria-label="Acme" style="min-height:40px;padding:0 .4rem;background:none;border:0;color:var(--ink-dim);font:inherit">&hellip;</button>${sep}${seg('Web', true, 'b2-project')}`;
    nav.querySelector('.org-switcher').replaceWith(crumb);
    const b = document.querySelector('#b2-project').getBoundingClientRect();
    const dd = document.createElement('div'); dd.id = 'b2-dd'; dd.setAttribute('popover', 'manual');
    dd.setAttribute('style', `inset:auto;margin:0;top:${Math.round(b.bottom) + 4}px;left:60px;width:300px;background:var(--surface-raised);color:var(--ink);border:1px solid var(--divider);border-radius:var(--radius-m,12px);box-shadow:0 8px 24px var(--shadow);padding:.25rem 0;overflow:hidden`);
    const item = (t, sub, cur) => `<div style="display:flex;align-items:center;justify-content:space-between;min-height:44px;padding:0 .75rem;${cur ? 'background:var(--selected);font-weight:600' : ''}"><span>${t}</span><span style="font-size:.75rem;color:var(--ink-dim)">${sub}</span></div>`;
    const grp = (t) => `<div style="padding:.4rem .75rem .15rem;font-size:.7rem;color:var(--ink-dim);text-transform:uppercase;letter-spacing:.05em">${t}</div>`;
    dd.innerHTML = `${grp('Projects in Acme')}${item('Web', '3 sessions', true)}${item('API', '2 sessions')}<div style="border-top:1px solid var(--divider);margin:.25rem 0"></div>${grp('Switch organization')}${item('Personal', '1 project')}${item('Acme', 'current', false)}`;
    document.body.appendChild(dd); dd.showPopover();
  }, null);
  await must('B2 after dropdown', '#b2-dd');
  await save('b2-after', { x: 0, y: 0, width: 390, height: 380 });
}

console.log(report.join('\n'));
console.log(checks.join('\n'));
console.log('UNHANDLED(non-participants etc.)', [...h.unhandled].filter((x) => !/participants|providers|images|users|read$/.test(x)).join(' | '));
await h.close();
