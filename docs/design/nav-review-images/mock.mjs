// Shared mock + server for shots.mjs: serves the built ui and fakes the API with sample data.
import { createRequire } from 'node:module';
// playwright-core lives in a scratch tools dir (PW_DIR), not in this repo.
const { chromium } = createRequire((process.env.PW_DIR || '.') + '/')('playwright-core');
import http from 'node:http';
import fs from 'node:fs';
import path from 'node:path';

export const BUILD = process.env.UI_BUILD || 'ui/build';
const T0 = Date.parse('2026-11-22T10:00:00Z');
const at = (s) => new Date(T0 + s * 1000).toISOString();
const id = (n) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;

export const orgs = [
  { id: 'o-p', slug: 'personal', name: 'Personal', personal: true, created_by: 'u-1', created_at: at(0), updated_at: at(0) },
  { id: 'o-a', slug: 'acme', name: 'Acme', created_at: at(0), updated_at: at(0) }
];
const mkProject = (n, slug, name, o) => ({ id: id(n), slug, name, organization_id: o.id, organization_slug: o.slug, allowed_providers: null, default: null, created_at: at(0), updated_at: at(0) });
export const projects = [mkProject(1, 'web', 'Web', orgs[1]), mkProject(2, 'api', 'API', orgs[1]), mkProject(3, 'notes', 'Notes', orgs[0])];
const S = [
  [11, 0, 'Fix failing server tests', 'running'],
  [12, 0, 'Add retry to the uploader', 'idle'],
  [13, 1, 'Review the auth changes', 'running'],
  [14, 1, 'Migrate to the new schema', 'idle'],
  [15, 2, 'Plan the weekend trip', 'idle'],
  [16, 0, 'Update the onboarding docs', 'stopped']
];
export const sessions = S.map(([n, p, title, status], i) => ({ n, title, status, project: projects[p], org: orgs.find((o) => o.id === projects[p].organization_id), i }));
export const SID = id(11);

const json = (body, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const sessionObj = (s) => ({ id: id(s.n), project_id: s.project.id, created_by: 'u-1', title: s.title, harness: 'claude', provider_id: 'pr-1', provider_name: 'Anthropic', model: 'claude-sonnet', status: s.status === 'idle' ? 'running' : s.status, summary: '', created_at: at(0), updated_at: at(100), unattended: false, last_seq: 4, permission_mode: 'default' });
const activityRow = (s) => ({ id: id(s.n), organization: { id: s.org.id, slug: s.org.slug, name: s.org.name }, project: { id: s.project.id, slug: s.project.slug, name: s.project.name }, title: s.title, status: s.status === 'idle' ? 'running' : s.status, state: s.status === 'running' ? 'running' : s.status === 'stopped' ? 'stopped' : 'idle', waiting: false, attention: false, lost: false, detail: '', provider_name: 'Anthropic', model: 'claude-sonnet', created_by: 'u-1', created_at: at(0), updated_at: at(100 - s.i), state_since: at(100 - s.i), sub_agents: [] });
const root0 = { id: 'root', name: 'main', parent_id: '', parent_tool_call_id: '', model: 'claude-sonnet', provider: 'Anthropic', activity: '', state: 'IDLE', turn_open: false, terminal: false, background: false, last_message: '', error: '', provider_error: '', cwd: '/work', worktree_path: '', children: [], tasks: [], permission_requests: [], question_requests: [], tools: [] };
const view = { helloed: true, harness_kind: 'claude', harness_version: '1', lost: false, stopping: false, gap: false, roots: [root0] };
const ev = [1, 2, 3, 4].map((seq) => ({ seq, kind: 'message', received_at: at(seq), event: { agent_event: { agent_id: 'root', at: at(seq), message: { text: seq % 2 ? 'Looking at the failing tests now.' : 'The fix is in, running the suite again.' } } } }));
const messages = [{ n: 1, prompt_id: 'p1', message: 'Please fix the failing server tests.', sent_at: at(0), turn_id: 't1', completed_at: at(50), success: true, created_by: 'u-1', queued: false, consumed_at: at(0), error: '', failure: '' }];

export async function start() {
  const srv = http.createServer((q, r) => {
    let p = path.join(BUILD, decodeURIComponent(q.url.split('?')[0]));
    if (!fs.existsSync(p) || fs.statSync(p).isDirectory()) p = path.join(BUILD, 'index.html');
    r.setHeader('content-type', { '.js': 'text/javascript', '.css': 'text/css', '.html': 'text/html', '.svg': 'image/svg+xml', '.json': 'application/json' }[path.extname(p)] || 'application/octet-stream');
    r.end(fs.readFileSync(p));
  }).listen(0);
  const port = srv.address().port;
  const browser = await chromium.launch({ executablePath: process.env.CHROME || undefined, args: ['--no-sandbox'] });
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true, serviceWorkers: 'block' });
  const unhandled = new Set();
  await ctx.route(/\/api\//, (route) => {
    const u = new URL(route.request().url()); const p = u.pathname; const m = route.request().method();
    if (p === '/api/v1/me') return route.fulfill(json({ id: 'u-1', name: 'Alex Owner', email: 'alex@example.dev', avatar: '', roles: [{ role: 'Organization Owner', domain: 'org:o-a' }, { role: 'Organization Owner', domain: 'org:o-p' }], multiple_organizations: true }));
    if (p === '/api/v1/orgs') return route.fulfill(json({ organizations: orgs }));
    if (p === '/api/v1/projects') return route.fulfill(json({ projects }));
    if (p === '/api/v1/activity') return route.fulfill(json({ sessions: sessions.map(activityRow) }));
    if (p === '/api/v1/activity/counts') return route.fulfill(json({ organizations: [], totals: {} }));
    if (p === '/api/v1/requests') return route.fulfill(json({ requests: [], truncated: false }));
    if (/\/stream$/.test(p)) return route.abort();
    if (/\/events$/.test(p)) return route.fulfill(json({ events: ev, next_after_seq: 4, has_more: false }));
    if (p === '/api/v1/me/settings') return route.fulfill(json({}));
    if (p === '/api/v1/session-invitations') return route.fulfill(json({ invitations: [] }));
    const pm = p.match(/^\/api\/v1\/projects\/([^/]+)$/);
    if (pm) { const pr = projects.find((x) => x.id === pm[1] || x.slug === pm[1]); return route.fulfill(pr ? json(pr) : json({}, 404)); }
    const sm = p.match(/\/sessions\/([^/]+)$/);
    if (sm) { const s = sessions.find((x) => id(x.n) === sm[1]); return route.fulfill(s ? json({ session: sessionObj(s), messages, view }) : json({}, 404)); }
    const sl = p.match(/^\/api\/v1\/projects\/([^/]+)\/sessions$/);
    if (sl) { const pr = projects.find((x) => x.id === sl[1] || x.slug === sl[1]); return route.fulfill(json({ sessions: sessions.filter((s) => s.project === pr).map((s) => sessionObj(s)) })); }
    unhandled.add(m + ' ' + p); return route.fulfill(json({}, 404));
  });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => console.log('PAGEERR', e.message));
  return { page, port, unhandled, base: `http://localhost:${port}`, close: async () => { await browser.close(); srv.close(); } };
}
