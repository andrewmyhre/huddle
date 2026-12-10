import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { tick } from 'svelte';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import { listUsers, type SessionMessage, type DirectoryUser, type LabEvent } from '$lib/api';
import { visibleEntries, withToolSummary } from '$lib/displayFilter';
import { foldToolCalls } from '$lib/foldToolCalls';
import { userDirectory } from '$lib/userDirectory.svelte';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn() }));

afterEach(cleanup);

const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;

const msg = (text: string): SessionMessage =>
	({ n: 1, message: text, prompt_id: 'p', turn_id: 't', sent_at: '2026-11-18T00:00:00Z', completed_at: '2026-11-18T00:00:30Z', success: true, created_by: 'u', queued: false, consumed_at: null, fresh: false }) as unknown as SessionMessage;

function stream(messages: SessionMessage[], events: LabEvent[]) {
	return sessionStream(messages, events, false);
}

describe('SessionStream readable rows (IMM-2400)', () => {
	it('renders an assistant message whole, as markdown', () => {
		const long = 'word '.repeat(300).trim();
		const { container } = render(SessionStream, { entries: stream([], [ev(1, 'message', { text: `# Title\n\n**bold** ${long}\n\n\`\`\`\nls -la\n\`\`\`` })]) });
		expect(container.querySelector('h1')?.textContent).toBe('Title');
		expect(container.querySelector('strong')?.textContent).toBe('bold');
		expect(container.querySelector('pre code')?.textContent).toContain('ls -la');
		expect(container.querySelector('.prose')?.textContent).toContain(long);
	});

	it("renders the user's own message as markdown", () => {
		const { container } = render(SessionStream, { entries: stream([msg('please *fix* it')], []) });
		expect(container.querySelector('li[data-type="user"] em')?.textContent).toBe('fix');
	});

	it('sanitises model output before it reaches the DOM', () => {
		const { container } = render(SessionStream, {
			entries: stream([], [ev(1, 'message', { text: '<script>window.__x=1</script><img src=x onerror="window.__x=1">[l](javascript:alert(1))' })])
		});
		expect(container.querySelector('script')).toBeNull();
		expect(container.querySelector('[onerror]')).toBeNull();
		for (const a of container.querySelectorAll('a')) expect(a.getAttribute('href') ?? '').not.toMatch(/^javascript:/i);
	});

	it('shows a thought\'s full text without a click, rendered like a message', () => {
		const { container } = render(SessionStream, { entries: stream([], [ev(1, 'thought', { text: 'secret *plan*' })]) });
		expect(container.querySelector('.thought em')?.textContent).toBe('plan');
		expect(container.querySelector('[data-type="thought"] button.more')).toBeNull();
	});

	const tools = () =>
		stream([], [
			ev(1, 'tool_started', { tool_call_id: 'c1', name: 'Bash', input_summary: '{"command":"ls -la","description":"list"}' }),
			ev(2, 'tool_finished', { tool_call_id: 'c1', status: 'ERRORED', error: 'exit status 2' })
		]);

	it('shows a tool call as one summary line, collapsed, expanding to input and result', async () => {
		const { container } = render(SessionStream, { entries: tools() });
		const row = container.querySelector('li[data-key="e1"]')!;
		const btn = row.querySelector('button.more')!;
		expect(btn.textContent).toContain('Bash');
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		expect(row.querySelector('.toolbody')).toBeNull();
		await fireEvent.click(btn);
		expect(btn.getAttribute('aria-expanded')).toBe('true');
		const body = row.querySelector('.toolbody')!;
		// Pretty JSON input, and the paired result.
		expect(body.textContent).toContain('"command": "ls -la"');
		expect(body.textContent).toContain('exit status 2');
		await fireEvent.click(btn);
		expect(row.querySelector('.toolbody')).toBeNull();
	});

	it('expands to the whole input and the output as plain text, with truncation notes', async () => {
		const html = '<img src=x onerror=alert(1)>';
		const entries = stream([], [
			ev(1, 'tool_started', { tool_call_id: 'c1', name: 'Bash', input_summary: '{"command":"cut', input_json: '{"command":"echo hi","n":1}', input_truncated: true }),
			ev(2, 'tool_finished', { tool_call_id: 'c1', status: 'SUCCEEDED', output: `line1\n  **indented** ${html}`, output_truncated: true })
		]);
		const { container } = render(SessionStream, { entries });
		const row = container.querySelector('li[data-key="e1"]')!;
		await fireEvent.click(row.querySelector('button.more')!);
		const body = row.querySelector('.toolbody')!;
		expect(body.textContent).toContain('"command": "echo hi"');
		expect(body.textContent).toContain('"n": 1');
		expect(body.textContent).not.toContain('"command":"cut');
		const blocks = body.querySelectorAll('pre.block');
		expect(blocks[1].textContent).toContain('line1\n  **indented** ' + html);
		expect(body.querySelector('img')).toBeNull();
		expect(body.querySelector('strong')).toBeNull();
		const notes = [...body.querySelectorAll('.truncnote')].map((n) => n.textContent);
		expect(notes).toEqual(['Input cut at 16 KiB.', 'Output cut at 16 KiB.']);
	});

	it('shows no truncation note when nothing was cut', async () => {
		const { container } = render(SessionStream, { entries: tools() });
		await fireEvent.click(container.querySelector('li[data-key="e1"] button.more')!);
		expect(container.querySelector('.truncnote')).toBeNull();
	});

	it('marks a failed tool visibly', () => {
		const { container } = render(SessionStream, { entries: tools() });
		expect(container.querySelector('li[data-key="e1"] .turn.failed')?.textContent).toBe('error');
		expect(container.querySelector('li[data-key="e2"] .detail.failed')).not.toBeNull();
	});

	it('does not mark a successful tool', () => {
		const { container } = render(SessionStream, {
			entries: stream([], [ev(1, 'tool_started', { tool_call_id: 'c', name: 'Read', input_summary: 'a.go' }), ev(2, 'tool_finished', { tool_call_id: 'c', status: 'SUCCEEDED' })])
		});
		expect(container.querySelector('.failed')).toBeNull();
	});

	it('still applies the per-kind display filters', () => {
		const all = stream([msg('hello')], [ev(1, 'message', { text: 'reply' }), ev(2, 'thought', { text: 'hmm' }), ...tools().map((x) => x.json as LabEvent).map((e) => ({ ...e, seq: e.seq + 10 }))]);
		const { container } = render(SessionStream, {
			entries: visibleEntries(all, { messages: true, thoughts: false, tool_uses: false, hooks: true, timestamps: false })
		});
		expect(container.querySelector('li[data-type="thought"]')).toBeNull();
		expect(container.querySelector('li[data-type="tool_started"]')).toBeNull();
		expect(container.querySelector('li[data-type="assistant"]')).not.toBeNull();
		expect(container.querySelector('li[data-type="user"]')).not.toBeNull();
	});

	it('keeps long text inside its row: wrapping prose, scrolling code', () => {
		const { container } = render(SessionStream, { entries: stream([], [ev(1, 'message', { text: 'x'.repeat(5000) })]) });
		expect(container.querySelector('.prose')?.textContent).toHaveLength(5000);
	});
});

describe('SessionStream author label (IMM-2568)', () => {
	// Made-up people only.
	const me = '700000000000000000010';
	const ada: DirectoryUser = { subject: '700000000000000000001', name: 'Ada Example', email: 'ada@example.com' };
	const grace: DirectoryUser = { subject: '700000000000000000002', name: '', email: 'grace.hopper@example.com' };
	const unknown = '700000000000000000009';

	beforeEach(() => {
		userDirectory.clear();
		vi.mocked(listUsers).mockReset();
		vi.mocked(listUsers).mockImplementation(async (_client, subjects) => [ada, grace].filter((u) => subjects.includes(u.subject)));
	});

	// Each message needs its own n: the stream keys rows by it.
	let n = 0;
	const from = (created_by: string, text = 'hello') => ({ ...msg(text), n: ++n, created_by }) as SessionMessage;
	const authors = (c: HTMLElement) => [...c.querySelectorAll('li[data-type="user"] .author')].map((x) => x.textContent);

	it('labels every user message in a solo session, where only one person has sent a message (IMM-1995)', async () => {
		const { container } = render(SessionStream, { entries: stream([from(me), from(me, 'again')], []), meID: me });
		expect(container.querySelectorAll('li[data-type="user"]')).toHaveLength(2);
		// The viewer's name is not in the directory here, so each line reads "You".
		await waitFor(() => expect(authors(container)).toEqual(['You', 'You']));
	});

	it('shows the viewer\'s own name with "(you)" once the directory knows it (IMM-1995)', async () => {
		vi.mocked(listUsers).mockImplementation(async (_client, subjects) =>
			[{ subject: me, name: 'Robin Vale' }, ada, grace].filter((u) => subjects.includes(u.subject))
		);
		const { container } = render(SessionStream, { entries: stream([from(me), from(ada.subject)], []), meID: me });
		await waitFor(() => expect(authors(container)).toEqual(['Robin Vale (you)', 'Ada Example']));
	});

	it('falls back to "You" for the viewer when their name is blank', async () => {
		vi.mocked(listUsers).mockImplementation(async (_client, subjects) =>
			[{ subject: me, name: '   ' }].filter((u) => subjects.includes(u.subject))
		);
		const { container } = render(SessionStream, { entries: stream([from(me)], []), meID: me });
		await waitFor(() => expect(authors(container)).toEqual(['You']));
	});

	it('shows a label on every user message, the earlier ones too, once a second sender appears', async () => {
		const { container } = render(SessionStream, { entries: stream([from(me), from(ada.subject)], []), meID: me });
		await waitFor(() => expect(authors(container)).toEqual(['You', 'Ada Example']));
	});

	it('labels another person\'s message with their name, with the email in the tooltip', async () => {
		const { container } = render(SessionStream, { entries: stream([from(me), from(ada.subject)], []), meID: me });
		await waitFor(() => expect(authors(container)).toEqual(['You', 'Ada Example']));
		expect(container.querySelectorAll('.author')[1]?.getAttribute('title')).toContain('ada@example.com');
	});

	it('falls back to the email local part when there is no name, and to "Someone", never a raw id, when the directory does not know them', async () => {
		const { container } = render(SessionStream, { entries: stream([from(grace.subject), from(unknown)], []), meID: me });
		await waitFor(() => expect(authors(container)).toEqual(['grace.hopper', 'Someone']));
		expect(container.textContent).not.toContain(unknown);
	});

	it('shows a token sender as its token name', async () => {
		const { container } = render(SessionStream, { entries: stream([from(me), from('token:acme-app')], []), meID: me });
		await waitFor(() => expect(authors(container)).toEqual(['You', 'token:acme-app']));
	});

	it('leaves an agent message without an author label', async () => {
		const { container } = render(SessionStream, {
			entries: stream([from(me), from(ada.subject)], [ev(1, 'message', { text: 'an answer' })]),
			meID: me
		});
		await waitFor(() => expect(authors(container)).toEqual(['You', 'Ada Example']));
		expect(container.querySelector('li[data-type="assistant"] .author')).toBeNull();
	});
});

describe('message extras (IMM-2403)', () => {
	const withExtras = (extra: Record<string, unknown>) => ({ ...msg('give json'), ...extra }) as SessionMessage;

	it('shows the structured reply as pretty JSON in a pre, as plain text', () => {
		const { container } = render(SessionStream, {
			entries: stream([withExtras({ structured_output: { answer: '<img src=x onerror=1>', n: [1, 2] } })], [])
		});
		const pre = container.querySelector('pre[aria-label="Structured reply"]');
		expect(pre?.textContent).toBe(JSON.stringify({ answer: '<img src=x onerror=1>', n: [1, 2] }, null, 2));
		expect(container.querySelector('img')).toBeNull();
	});

	it('shows the temperature and schema the message was sent with, muted', () => {
		const { container } = render(SessionStream, {
			entries: stream([withExtras({ temperature: 0, output_schema: { type: 'object' } })], [])
		});
		expect(container.querySelector('.sent')?.textContent).toContain('temperature 0');
		expect(container.querySelector('.sent details pre')?.textContent).toBe('{\n  "type": "object"\n}');
		expect(container.querySelector('pre[aria-label="Structured reply"]')).toBeNull();
	});

	it('shows nothing extra for a plain message or null values', () => {
		const { container } = render(SessionStream, {
			entries: stream([withExtras({ temperature: null, output_schema: null, structured_output: null })], [])
		});
		expect(container.querySelector('.sent')).toBeNull();
		expect(container.querySelector('pre[aria-label="Structured reply"]')).toBeNull();
	});
});

describe('SessionStream goal notices (IMM-3071)', () => {
	const goalTexts: [string, string, string][] = [
		['goal_changed', 'Ada set the goal: ship v1', 'set'],
		['goal_changed', 'Ada changed the goal: ship v2', 'changed'],
		['goal_changed', 'Goal cleared', 'cleared'],
		['goal_changed', "Ada approved the agent's goal: ship v3", 'approved'],
		['goal_proposed', "Ada rejected the agent's proposed goal", 'rejected'],
		['goal_proposed', 'The agent proposed a goal: ship v4', 'proposed'],
		['goal_changed', 'The agent reported the goal met', 'met'],
		['goal_changed', 'The agent reported the goal blocked: no creds', 'blocked']
	];
	it('shows every goal change as a visible entry with its text and a flag icon', () => {
		const events = goalTexts.map(([code, text, action], i) => ({ seq: i + 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code, text, action } } }) as unknown as LabEvent);
		const { container } = render(SessionStream, { entries: stream([], events) });
		const rows = [...container.querySelectorAll('li[data-type="notice"]')];
		expect(rows).toHaveLength(goalTexts.length);
		rows.forEach((row, i) => {
			expect(row.textContent).toContain(goalTexts[i][1]);
			expect(row.getAttribute('data-tone')).toBe('goal');
			expect(row.querySelector('[data-testid="goal-notice-icon"]')).not.toBeNull();
		});
	});

	it('shows a goal notice stop limit with the goal flag and tone, not the error tone', () => {
		const notice = { seq: 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code: 'goal_stop_limit', text: 'Goal not confirmed: x' } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [notice]) });
		const row = container.querySelector('li[data-type="notice"]');
		expect(row?.getAttribute('data-tone')).toBe('goal');
		expect(row?.querySelector('[data-testid="goal-notice-icon"]')).not.toBeNull();
	});

	it('shows the criteria or evidence of a goal notice, line breaks kept, when its row is expanded', async () => {
		const detail = 'tests pass\nPR open';
		const notice = { seq: 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code: 'goal_changed', text: 'Ada set the goal: ship', detail } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [notice]) });
		expect(container.querySelector('[data-testid="goal-notice-detail"]')).toBeNull();
		await fireEvent.click(container.querySelector('li[data-type="notice"] button.arrow') as HTMLElement);
		const shown = container.querySelector('[data-testid="goal-notice-detail"]');
		expect(shown?.textContent).toBe(detail);
		const { readFileSync } = await import('node:fs');
		const css = readFileSync('src/lib/components/SessionStream.svelte', 'utf8');
		expect(css).toMatch(/\.goaldetail \{[^}]*white-space: pre-wrap/);
	});

	it('names who cleared the goal in the expanded row, not in its text', async () => {
		const notice = { seq: 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code: 'goal_changed', text: 'Goal cleared', action: 'cleared', actor: 'u1' } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [notice]), meID: 'u1' });
		const row = container.querySelector('li[data-type="notice"]') as HTMLElement;
		expect(row.textContent).toContain('Goal cleared');
		expect(container.querySelector('[data-testid="goal-notice-detail"]')).toBeNull();
		await fireEvent.click(row.querySelector('button.arrow') as HTMLElement);
		expect(container.querySelector('[data-testid="goal-notice-detail"]')?.textContent).toBe('Cleared by You');
	});

	it('gives another notice no flag icon and keeps its warning tone', () => {
		const notice = { seq: 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code: 'egress_unavailable', text: 'x' } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [notice]) });
		const row = container.querySelector('li[data-type="notice"]');
		expect(row?.querySelector('[data-testid="goal-notice-icon"]')).toBeNull();
		expect(row?.getAttribute('data-tone')).toBe('error');
	});
});

describe('SessionStream server notices (IMM-2464)', () => {
	it('shows a notice as a warning row with its text', () => {
		const text = 'This launch has none of the project\'s 2 egress allow-list entries: egress discovery is still reading the cluster.';
		const notice = { seq: 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code: 'egress_unavailable', text } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [notice]) });
		const row = container.querySelector('li[data-type="notice"]');
		expect(row?.getAttribute('data-tone')).toBe('error');
		expect(row?.textContent).toContain('egress discovery is still reading the cluster');
	});

	it('wraps a notice in full rather than cutting it to one line (IMM-2484)', () => {
		const text = `The agent did not start on image 192.168.77.10:30500/huddle-go-harness-coding@sha256:${'f'.repeat(64)}: image pull: ErrImagePull: not found.`;
		const notice = { seq: 1, kind: 'notice', received_at: '2026-11-19T00:00:01Z', event: { notice: { code: 'launch_failed', text } } } as unknown as LabEvent;
		const ended = { seq: 2, kind: 'turn_completed', received_at: '2026-11-19T00:00:02Z', event: { agent_event: { turn_completed: { turn_id: 't', success: true } } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [notice, ended]) });
		const detail = container.querySelector('li[data-type="notice"] .detail');
		expect(detail?.classList.contains('wrap')).toBe(true);
		expect(detail?.textContent).toBe(text);
		// Only a notice wraps: other one-line rows keep their ellipsis.
		expect(container.querySelector('li[data-type="turn_completed"] .detail')?.classList.contains('wrap')).toBe(false);
	});

	it('has the stylesheet rule that makes .wrap wrap (IMM-2484)', async () => {
		const { readFileSync } = await import('node:fs');
		const css = readFileSync('src/lib/components/SessionStream.svelte', 'utf8');
		const rule = /\.detail\.wrap\s*\{([^}]*)\}/.exec(css)?.[1] ?? '';
		expect(rule).toContain('white-space: normal');
		expect(rule).toContain('overflow-wrap: anywhere');
	});
});

describe('SessionStream launch audit rows (IMM-3183)', () => {
	// Kills: a volume_mount row in another tone, with other detail classes, or
	// without the check mark of a clone that worked.
	it('renders a volume mount row like a clone that worked: same tone and detail markup', () => {
		const clone = { seq: 1, kind: 'repo_clone', received_at: '2026-11-19T00:00:01Z', event: { repo_clone: { repository: 'acme/api', path: '/repos/api', status: 'cloned' } } } as unknown as LabEvent;
		const mount = { seq: 2, kind: 'volume_mount', received_at: '2026-11-19T00:00:02Z', event: { volume_mount: { name: 'data', path: '/mnt/data', read_only: false, run: 1 } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [clone, mount]) });
		const c = container.querySelector('li[data-type="repo_clone"]')!;
		const m = container.querySelector('li[data-type="volume_mount"]')!;
		expect(m.getAttribute('data-tone')).toBe(c.getAttribute('data-tone'));
		expect(m.className).toBe(c.className);
		const cd = c.querySelector('.detail')!;
		const md = m.querySelector('.detail')!;
		expect(md.className).toBe(cd.className);
		expect(md.classList.contains('wrap')).toBe(true);
		expect(md.classList.contains('failed')).toBe(false);
		expect(md.textContent).toBe('Mounted volume data at /mnt/data \u2713');
		expect(cd.textContent?.endsWith(' \u2713')).toBe(true);
	});
});

describe('SessionStream folded tool call (IMM-2571)', () => {
	const events = () => [
		ev(1, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{"command":"git status"}' }),
		ev(2, 'tool_started', { tool_call_id: 'c1', name: 'Bash', input_summary: 'git status' }),
		ev(3, 'permission_resolved', { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' }),
		ev(4, 'tool_finished', { tool_call_id: 'c1', status: 'TOOL_STATUS_SUCCEEDED', output: 'clean' })
	];

	it('is one row that expands to the output (IMM-2681)', async () => {
		const { container } = render(SessionStream, { entries: foldToolCalls(sessionStream([], events(), false)) });
		expect(container.querySelectorAll('li.entry')).toHaveLength(1);
		const btn = container.querySelector('li[data-kind="tool_call"] button.fold')!;
		expect(btn.textContent).toContain('Ran');
		expect(btn.textContent).toContain('git status');
		expect(btn.textContent).toContain('allowed');
		expect(btn.getAttribute('aria-expanded')).toBe('false');
		expect(container.querySelector('.toolbody')).toBeNull();
		await fireEvent.click(btn);
		expect(btn.getAttribute('aria-expanded')).toBe('true');
		expect(container.querySelector('.toolbody')!.textContent).toContain('clean');
		await fireEvent.click(btn);
		expect(container.querySelector('.toolbody')).toBeNull();
	});
});

describe('stale permission requests and expanded folds (IMM-2588)', () => {
	const req = () => ev(1, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{"command":"git status"}' });
	const held = { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{}', input_truncated: false, answered: false, suggestions: [], always_allow: [] };

	it('shows a stale request as one line with no Allow, Deny or card, and its input only on request', async () => {
		const { container } = render(SessionStream, { entries: stream([], [req()]), stale: new Map([['r1', 'agent stopped']]) });
		expect(container.textContent).toContain('Agent stopped');
		expect(container.textContent).not.toContain('The agent wants to run');
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(container.textContent).toContain('Not answerable: agent stopped.');
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
	});

	it('keeps a held request whole with Allow even if the stream calls it stale', () => {
		render(SessionStream, { entries: stream([], [req()]), pending: new Map([['r1', held]]), stale: new Map([['r1', 'agent stopped']]), answer: async () => {} });
		expect(screen.getByRole('button', { name: 'Allow' })).toBeTruthy();
		expect(screen.getByText(/The agent wants to run/)).toBeTruthy();
	});

	it('an expanded fold of a stopped call says why it never finished', async () => {
		const events = [ev(1, 'tool_started', { tool_call_id: 'c1', name: 'Bash', input_summary: 'sleep 9' })];
		const entries = foldToolCalls(sessionStream([], events, false), { requests: new Map(), calls: new Map([['c1', 'agent stopped']]) });
		const { container } = render(SessionStream, { entries });
		await fireEvent.click(container.querySelector('button.fold')!);
		expect(container.querySelector('.toolbody')!.textContent).toContain('Never finished: agent stopped.');
		expect(container.textContent).not.toContain('(no result yet)');
	});
});

describe('lighter event rows (IMM-2572)', () => {
	it('shows the time as hour and minute, with the full time as the title', () => {
		const { container } = render(SessionStream, { entries: stream([], [ev(1, 'agent_finished', { agent_id: 'bko0yeflg' })]), times: true });
		const at = container.querySelector('li.event time.at') as HTMLTimeElement;
		expect(at).toBeTruthy();
		// Both forms are in the row; the stylesheet shows the full one on a wide screen and this one on a phone (IMM-2590).
		expect(at.querySelector('.at-short')!.textContent).toMatch(/^\d{1,2}:\d{2}( [AP]M)?$/);
		expect(at.querySelector('.at-full')!.textContent).toMatch(/\d{1,2}:\d{2}:\d{2}/);
		expect(at.getAttribute('title')).toMatch(/\d{1,2}:\d{2}:\d{2}/);
	});

	it('puts the body on the type\'s line, as a sibling in the same row', () => {
		const { container } = render(SessionStream, { entries: stream([], [ev(1, 'agent_finished', { agent_id: 'bko0yeflg' })]) });
		const type = container.querySelector('li.event .type') as HTMLElement;
		const detail = type.parentElement!.querySelector(':scope > .detail') as HTMLElement;
		expect(detail).toBeTruthy();
		expect(detail.parentElement).toBe(type.parentElement);
		expect(type.parentElement!.classList.contains('line')).toBe(true);
	});
});

describe('SessionStream output boxes scroll instead of wrapping', () => {
	it('keeps long lines on one line in the tool output and input boxes', async () => {
		const { readFileSync } = await import('node:fs');
		const css = readFileSync('src/lib/components/SessionStream.svelte', 'utf8');
		for (const sel of ['\\.block', '\\.json']) {
			const rule = new RegExp(`\\n\\t${sel}\\s*\\{([^}]*)\\}`).exec(css)?.[1] ?? '';
			expect(rule).toContain('white-space: pre;');
			expect(rule).toContain('overflow: auto');
			expect(rule).not.toMatch(/pre-wrap|overflow-wrap|word-break/);
		}
	});
});

describe('SessionStream Copy buttons (IMM-2683)', () => {
	const LONG = Array.from({ length: 30 }, (_, i) => `out line ${i + 1}`).join('\n');
	const call = (fail = false) => [
		ev(1, 'tool_started', { tool_call_id: 'c1', name: 'Bash', input_summary: 'go test', input_json: '{"command":"go test"}' }),
		ev(2, 'tool_finished', { tool_call_id: 'c1', status: fail ? 'TOOL_STATUS_ERRORED' : 'TOOL_STATUS_SUCCEEDED', output: LONG, error: fail ? 'exit status 2' : '' })
	];
	const open = async (events: LabEvent[]) => {
		const r = render(SessionStream, { entries: foldToolCalls(sessionStream([], events, false)) });
		await fireEvent.click(r.container.querySelector('li[data-kind="tool_call"] button.fold')!);
		return r;
	};
	let writeText: ReturnType<typeof vi.fn>;
	beforeEach(() => {
		writeText = vi.fn().mockResolvedValue(undefined);
		vi.stubGlobal('navigator', { clipboard: { writeText } });
	});
	afterEach(() => {
		vi.useRealTimers();
		vi.unstubAllGlobals();
	});

	it('copies the whole output, not the 20-line view', async () => {
		const { container } = await open(call());
		expect(container.querySelector('pre.output')!.textContent).not.toContain('out line 21');
		await fireEvent.click(screen.getByRole('button', { name: /^Copy output of Ran go test$/ }));
		expect(writeText).toHaveBeenCalledWith(LONG);
	});

	it('copies the error text with the output when the call failed', async () => {
		await open(call(true));
		await fireEvent.click(screen.getByRole('button', { name: /^Copy error of Ran go test$/ }));
		expect(writeText).toHaveBeenCalledWith(`exit status 2\n${LONG}`);
	});

	it('copies the input from its own button', async () => {
		await open(call());
		expect(screen.queryByRole('button', { name: /^Copy input of Ran go test$/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Show input' }));
		await fireEvent.click(screen.getByRole('button', { name: /^Copy input of Ran go test$/ }));
		expect(writeText).toHaveBeenCalledTimes(1);
		expect(writeText.mock.calls[0][0]).toContain('"command": "go test"');
		expect(writeText.mock.calls[0][0]).not.toContain('out line');
	});

	it('copies the raw event JSON from its own button', async () => {
		const e = ev(1, 'message', { text: 'hello there' });
		render(SessionStream, { entries: stream([], [e]) });
		expect(screen.queryByRole('button', { name: /^Copy event JSON of assistant$/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Show JSON' }));
		await fireEvent.click(screen.getByRole('button', { name: /^Copy event JSON of assistant$/ }));
		expect(writeText).toHaveBeenCalledWith(JSON.stringify(e, null, 2));
	});

	it('shows Copied in a polite live region for about 2s, then clears it', async () => {
		await open(call());
		vi.useFakeTimers();
		const btn = screen.getByRole('button', { name: /^Copy output of Ran go test$/ });
		const live = btn.parentElement!.querySelector('[aria-live="polite"]')!;
		expect(live.textContent!.trim()).toBe('');
		await fireEvent.click(btn);
		await vi.advanceTimersByTimeAsync(0);
		expect(live.textContent!.trim()).toBe('Copied');
		await vi.advanceTimersByTimeAsync(1900);
		expect(live.textContent!.trim()).toBe('Copied');
		await vi.advanceTimersByTimeAsync(200);
		expect(live.textContent!.trim()).toBe('');
	});

	it('says so when the clipboard rejects', async () => {
		writeText.mockRejectedValue(new Error('denied'));
		await open(call());
		const btn = screen.getByRole('button', { name: /^Copy output of Ran go test$/ });
		await fireEvent.click(btn);
		await waitFor(() => expect(btn.parentElement!.textContent).toContain('Could not copy. Your browser refused clipboard access.'));
		expect(btn.parentElement!.textContent).not.toContain('Copied');
	});

	it('says so when there is no clipboard at all', async () => {
		vi.stubGlobal('navigator', {});
		await open(call());
		const btn = screen.getByRole('button', { name: /^Copy output of Ran go test$/ });
		await fireEvent.click(btn);
		await waitFor(() => expect(btn.parentElement!.textContent).toContain('Clipboard is not available here.'));
		expect(btn.parentElement!.textContent).not.toContain('refused');
	});

	it('sits outside the scrolling box and has a 44px phone target and focus style', async () => {
		const { readFileSync } = await import('node:fs');
		const { container } = await open(call());
		const btn = screen.getByRole('button', { name: /^Copy output of Ran go test$/ });
		expect(container.querySelector('pre.output')!.contains(btn)).toBe(false);
		const css = readFileSync('src/lib/components/CopyButton.svelte', 'utf8');
		expect(css).toMatch(/\.copybtn::after[^}]*height: var\(--touch, 44px\)/);
		expect(css).toContain('.copybtn:focus-visible');
		expect(css).toContain('forced-colors: active');
	});

	it('names each call\'s buttons apart', async () => {
		const two = [
			...call(),
			ev(3, 'tool_started', { tool_call_id: 'c2', name: 'Bash', input_summary: 'ls', input_json: '{"command":"ls"}' }),
			ev(4, 'tool_finished', { tool_call_id: 'c2', status: 'TOOL_STATUS_SUCCEEDED', output: 'a' })
		];
		const { container } = render(SessionStream, { entries: foldToolCalls(sessionStream([], two, false)) });
		// Two calls fold into one run line (IMM-3105): open it first.
		await fireEvent.click(screen.getByRole('button', { name: '2 tools' }));
		for (const b of container.querySelectorAll('li[data-kind="tool_call"] button.fold')) await fireEvent.click(b);
		expect(screen.getByRole('button', { name: 'Copy output of Ran go test' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Copy output of Ran ls' })).toBeTruthy();
	});

	describe('timer', () => {
		const click = async (b: HTMLElement) => {
			await fireEvent.click(b);
			await vi.advanceTimersByTimeAsync(0);
		};
		it('a second copy restarts the 2s window', async () => {
			const { container } = await open(call());
			vi.useFakeTimers();
			const btn = screen.getByRole('button', { name: /^Copy output of / });
			const live = container.querySelector('[aria-live="polite"]')!;
			await click(btn);
			await vi.advanceTimersByTimeAsync(1500);
			await click(btn);
			await vi.advanceTimersByTimeAsync(600); // 2.1s after the first click
			expect(live.textContent!.trim()).toBe('Copied');
			await vi.advanceTimersByTimeAsync(1500);
			expect(live.textContent!.trim()).toBe('');
		});

		it('leaves no timer pending after unmount', async () => {
			const { unmount } = await open(call());
			vi.useFakeTimers();
			await click(screen.getByRole('button', { name: /^Copy output of / }));
			expect(vi.getTimerCount()).toBe(1);
			unmount();
			expect(vi.getTimerCount()).toBe(0);
		});

		it('sets no timer when it unmounts while the write is pending', async () => {
			let release!: () => void;
			writeText.mockReturnValue(new Promise<void>((r) => (release = r)));
			const { unmount } = await open(call());
			vi.useFakeTimers();
			await fireEvent.click(screen.getByRole('button', { name: /^Copy output of / }));
			unmount();
			release();
			await vi.advanceTimersByTimeAsync(0);
			expect(vi.getTimerCount()).toBe(0);
		});
	});
});

describe('SessionStream raw provider error (IMM-2751)', () => {
	const RAW = 'API Error: 500 image input is not supported - hint: provide the mmproj';
	const rows = (events: LabEvent[]) => render(SessionStream, { entries: stream([], events) }).container;

	it('shows the friendly line and the raw text beneath it for a classified provider error', () => {
		const c = rows([ev(1, 'provider_error', { status_code: 500, kind: 'server_error', message: RAW })]);
		expect(c.querySelector('.detail')?.textContent).toContain("This model can't read images");
		expect(c.querySelector('.detail')?.textContent).not.toContain('mmproj');
		expect(c.querySelector('p.raw-error')?.textContent).toBe(RAW);
	});

	it('shows the raw text for a failed turn too', () => {
		const c = rows([ev(1, 'turn_completed', { turn_id: 'abcdef12', success: false, error: RAW })]);
		expect(c.querySelector('p.raw-error')?.textContent).toBe(RAW);
	});

	it('shows an unclassified error once, with no raw line', () => {
		const c = rows([ev(1, 'provider_error', { status_code: 500, kind: 'server_error', message: 'boom upstream' })]);
		expect(c.querySelector('.detail')?.textContent).toContain('boom upstream');
		expect(c.querySelector('p.raw-error')).toBeNull();
	});

	it('shows no raw line for a cancelled turn', () => {
		const c = rows([ev(1, 'turn_completed', { turn_id: 'abcdef12', success: false, failure: 'TURN_FAILURE_CANCELLED', error: RAW })]);
		expect(c.querySelector('p.raw-error')).toBeNull();
	});
});

describe('an arrival re-renders only new rows (IMM-2823)', () => {
	it('rows equal to the ones shown are not rendered again when the thread is derived again', async () => {
		const events = Array.from({ length: 40 }, (_, i) => ev(i + 1, 'message', { text: `step ${i + 1}` }));
		const { rerender, container } = render(SessionStream, { entries: stream([], events), times: true });
		expect(container.querySelectorAll('li.entry')).toHaveLength(40);
		const spy = vi.spyOn(Date.prototype, 'toLocaleTimeString');
		// The whole thread is derived again, as it is when an event arrives: every row is a new object.
		await rerender({ entries: stream([], [...events, ev(41, 'message', { text: 'step 41' })]) });
		expect(container.querySelectorAll('li.entry')).toHaveLength(41);
		// The new row formats its time (short, full and its title); the 40 shown are not touched.
		expect(spy.mock.calls.length).toBeLessThanOrEqual(3);
		expect(spy.mock.calls.length).toBeGreaterThan(0);
		spy.mockRestore();
	});

	it('a row whose value changed is rendered again', async () => {
		const events = [ev(1, 'message', { text: 'before' })];
		const { rerender, container } = render(SessionStream, { entries: stream([], events), times: true });
		expect(container.textContent).toContain('before');
		await rerender({ entries: stream([], [ev(1, 'message', { text: 'after' })]) });
		expect(container.textContent).toContain('after');
		expect(container.textContent).not.toContain('before');
	});
});

describe('SessionStream tool use summary row (IMM-2864)', () => {
	it('draws the client-built summary as a tool-toned line', () => {
		const entries = withToolSummary(stream([], [ev(1, 'tool_started', { tool_started: { tool_call_id: 'c', name: 'Read' } })]), [], { messages: true, thoughts: true, tool_uses: false, hooks: false, timestamps: false });
		const { container } = render(SessionStream, { entries });
		const li = container.querySelector('li[data-kind="tool_summary"]');
		expect(li?.textContent).toContain('Ran 1 tool');
		expect(li?.getAttribute('data-tone')).toBe('tool');
	});
});

describe('SessionStream expanding a tool use summary (IMM-2896)', () => {
	const OFF = { messages: true, thoughts: true, tool_uses: false, hooks: false, timestamps: false };
	const ON = { ...OFF, tool_uses: true };
	const start = (seq: number, id: string, command: string) => ev(seq, 'tool_started', { tool_call_id: id, name: 'Bash', input_summary: JSON.stringify({ command }) });
	const finish = (seq: number, id: string, output: string) => ev(seq, 'tool_finished', { tool_call_id: id, status: 'SUCCEEDED', output });
	// The page's pipeline: filter, summarise, fold.
	function entriesOf(events: LabEvent[], d = OFF) {
		const all = stream([], events);
		return foldToolCalls(withToolSummary(all, visibleEntries(all, d), d));
	}
	const summaryRow = (c: HTMLElement) => c.querySelector('li[data-kind="tool_summary"]')!;

	it('shows the run\'s tool calls as the same rows as with Tool uses on, in order', async () => {
		const events = [start(1, 'c1', 'ls -la'), finish(2, 'c1', 'total 0'), start(3, 'c2', 'pwd')];
		const { container } = render(SessionStream, { entries: entriesOf(events) });
		expect(container.querySelector('li[data-type="tool_call"]')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Show tool uses' }));
		const rows = [...summaryRow(container).querySelectorAll('li[data-type="tool_call"]')];
		expect(rows.map((r) => r.getAttribute('data-state'))).toEqual(['done', 'running']);
		expect(rows.map((r) => r.querySelector('.target')?.textContent)).toEqual(['ls -la', 'pwd']);
		// Same markup as the filter-on stream renders for those calls.
		const on = render(SessionStream, { entries: entriesOf(events, ON) });
		await fireEvent.click(on.getByRole('button', { name: '2 tools, running' }));
		const onRows = [...on.container.querySelectorAll('li[data-type="tool_call"]')];
		expect(rows.map((r) => r.querySelector('button.fold')!.getAttribute('aria-label'))).toEqual(onRows.map((r) => r.querySelector('button.fold')!.getAttribute('aria-label')));
		// A call's own expand works inside the summary.
		await fireEvent.click(rows[0].querySelector('button.fold')!);
		expect(rows[0].querySelector('.toolbody')?.textContent).toContain('total 0');
	});

	it('follows live updates: a result fills in and a new call appears', async () => {
		const { container, rerender } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls')]) });
		await fireEvent.click(screen.getByRole('button', { name: 'Show tool uses' }));
		expect(summaryRow(container).querySelector('li[data-type="tool_call"]')?.getAttribute('data-state')).toBe('running');
		await rerender({ entries: entriesOf([start(1, 'c1', 'ls'), finish(2, 'c1', 'out')]) });
		expect(summaryRow(container).querySelector('li[data-type="tool_call"]')?.getAttribute('data-state')).toBe('done');
		await rerender({ entries: entriesOf([start(1, 'c1', 'ls'), finish(2, 'c1', 'out'), start(3, 'c2', 'pwd')]) });
		// Still open after the run grew, and the new call is listed.
		expect(summaryRow(container).querySelectorAll('li[data-type="tool_call"]')).toHaveLength(2);
		expect(summaryRow(container).textContent).toContain('Running 2 tools');
	});

	describe('the run line reads Running or Ran (IMM-2948)', () => {
		const failedFinish = (seq: number, id: string) => ev(seq, 'tool_finished', { tool_call_id: id, status: 'FAILED', error: 'boom' });
		const line = (c: HTMLElement) => summaryRow(c).querySelector('[data-testid="tool-run"]')!;
		const shown = (c: HTMLElement) => line(c).querySelector(':scope > span:not([data-testid])')!.textContent;
		const status = (c: HTMLElement) => summaryRow(c).querySelector('[data-testid="tool-run-status"]')!;
		const wheel = (c: HTMLElement) => summaryRow(c).querySelector('[data-testid="tool-run-wheel"]');

		it('an all-running run reads Running N tools with a labelled wheel', () => {
			const { container } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls'), start(2, 'c2', 'pwd')]) });
			expect(shown(container)).toBe('Running 2 tools');
			expect(wheel(container)?.getAttribute('aria-hidden')).toBe('true');
			expect(wheel(container)?.getAttribute('role')).toBeNull();
			// The visible text is not live, and the status stays empty while the run goes (no announcement per growth).
			expect(line(container).querySelector('[aria-live]')).toBeNull();
			expect(status(container).textContent).toBe('');
			expect(line(container).getAttribute('title')).toBe('Running 2 tools');
		});

		it('a mixed run (one done, one running) still reads Running, counting both', () => {
			const { container } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls'), finish(2, 'c1', 'out'), start(3, 'c2', 'pwd')]) });
			expect(shown(container)).toBe('Running 2 tools');
			expect(wheel(container)).not.toBeNull();
		});

		it('an all-done run reads Ran N tools with no wheel', () => {
			const { container } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls'), finish(2, 'c1', 'out'), start(3, 'c2', 'pwd'), finish(4, 'c2', 'out')]) });
			expect(shown(container)).toBe('Ran 2 tools');
			expect(wheel(container)).toBeNull();
			expect(line(container).getAttribute('data-running')).toBeNull();
			expect(status(container).textContent).toBe('Ran 2 tools');
			expect(status(container).getAttribute('role')).toBe('status');
			expect(line(container).getAttribute('title')).toBe('Ran 2 tools');
		});

		it('a call waiting for a permission is not running, as its expanded row shows no wheel', () => {
			const events = [start(1, 'c1', 'ls'), ev(2, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash' })];
			const { container } = render(SessionStream, { entries: entriesOf(events) });
			expect(shown(container)).toContain('Ran 1 tool');
			expect(wheel(container)).toBeNull();
		});

		it('a failed call counts as finished', () => {
			const { container } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls'), failedFinish(2, 'c1')]) });
			expect(shown(container)).toBe('Ran 1 tool');
			expect(wheel(container)).toBeNull();
		});

		it('a call whose session stopped counts as finished, as its expanded row does', () => {
			const all = stream([], [start(1, 'c1', 'ls')]);
			const stale = { requests: new Map<string, string>(), calls: new Map([['c1', 'agent stopped']]) };
			const entries = foldToolCalls(withToolSummary(all, visibleEntries(all, OFF), OFF), stale);
			const { container } = render(SessionStream, { entries });
			expect(shown(container)).toBe('Ran 1 tool');
			expect(wheel(container)).toBeNull();
		});

		it('flips from Running to Ran when the last call finishes, and N follows the run as it grows', async () => {
			const { container, rerender } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls')]) });
			expect(shown(container)).toBe('Running 1 tool');
			await rerender({ entries: entriesOf([start(1, 'c1', 'ls'), start(2, 'c2', 'pwd')]) });
			expect(shown(container)).toBe('Running 2 tools');
			await rerender({ entries: entriesOf([start(1, 'c1', 'ls'), start(2, 'c2', 'pwd'), finish(3, 'c1', 'a')]) });
			expect(shown(container)).toBe('Running 2 tools');
			await rerender({ entries: entriesOf([start(1, 'c1', 'ls'), start(2, 'c2', 'pwd'), finish(3, 'c1', 'a'), finish(4, 'c2', 'b')]) });
			expect(shown(container)).toBe('Ran 2 tools');
			expect(wheel(container)).toBeNull();
			expect(status(container).textContent).toBe('Ran 2 tools');
		});
	});

	it('collapsing hides the calls again', async () => {
		const { container } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls')]) });
		await fireEvent.click(screen.getByRole('button', { name: 'Show tool uses' }));
		expect(container.querySelectorAll('li[data-type="tool_call"]')).toHaveLength(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Hide tool uses' }));
		expect(container.querySelectorAll('li[data-type="tool_call"]')).toHaveLength(0);
	});

	it('a settled permission of a call folds into its row inside the summary, with who allowed it', async () => {
		const events = [
			start(1, 'c1', 'ls'),
			ev(2, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash' }),
			ev(3, 'permission_resolved', { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON', answerer: 'u' }),
			finish(4, 'c1', 'out')
		];
		const { container } = render(SessionStream, { entries: entriesOf(events), meID: 'u' });
		await fireEvent.click(screen.getByRole('button', { name: 'Show tool uses' }));
		const rows = summaryRow(container).querySelectorAll('li[data-type="tool_call"]');
		expect(rows).toHaveLength(1);
		expect(rows[0].querySelector('button.fold')!.textContent).toContain('allowed by you');
		expect(summaryRow(container).querySelector('[aria-label="Permission prompt"]')).toBeNull();
	});

	it('asks the directory who allowed a call inside the summary', async () => {
		vi.mocked(listUsers).mockReset();
		vi.mocked(listUsers).mockImplementation(async (_c, subjects) => [{ subject: 'other', name: 'Ada Lovelace' } as DirectoryUser].filter((u) => subjects.includes(u.subject)));
		const events = [
			start(1, 'c1', 'ls'),
			ev(2, 'permission_requested', { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash' }),
			ev(3, 'permission_resolved', { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON', answerer: 'other' }),
			finish(4, 'c1', 'out')
		];
		const { container } = render(SessionStream, { entries: entriesOf(events), meID: 'u' });
		await fireEvent.click(screen.getByRole('button', { name: 'Show tool uses' }));
		await waitFor(() => expect(summaryRow(container).querySelector('button.fold')!.textContent).toContain('allowed by Ada Lovelace'));
	});

	it('with Tool uses on there is no summary and the rows render as before', () => {
		const { container } = render(SessionStream, { entries: entriesOf([start(1, 'c1', 'ls'), finish(2, 'c1', 'out')], ON) });
		expect(summaryRow(container)).toBeNull();
		expect(container.querySelectorAll('li[data-type="tool_call"]')).toHaveLength(1);
	});
});

describe('SessionStream timestamps (IMM-2927)', () => {
	const rows = () => [ev(1, 'message', { text: 'first' }), ev(2, 'message', { text: 'second' })];

	it('renders no time on any row by default', () => {
		const { container } = render(SessionStream, { entries: stream([], rows()) });
		expect(container.querySelectorAll('li.entry')).toHaveLength(2);
		expect(container.querySelectorAll('time.at')).toHaveLength(0);
	});

	it('renders the time on every row when on', () => {
		const { container } = render(SessionStream, { entries: stream([], rows()), times: true });
		const times = container.querySelectorAll('time.at');
		expect(times).toHaveLength(2);
		expect(times[0].getAttribute('datetime')).toBe('2026-11-18T00:00:01Z');
	});
});

describe('SessionStream images (IMM-2932)', () => {
	const png = 'data:image/png;base64,iVBORw0KGgo=';
	const entries = (text: string) => stream([], [ev(1, 'message', { text })]);

	it("draws a project-file image from the session's project and opens the original on a tap", async () => {
		const { container } = render(SessionStream, { entries: entries('![chart](out/chart.png)'), projectFiles: { projectID: 'p-1', slug: 'research' } });
		const img = container.querySelector('.prose img')!;
		expect(img.getAttribute('src')).toBe('/api/v1/projects/p-1/files/thumb?path=out%2Fchart.png');
		await fireEvent.click(img);
		expect(document.querySelector('img[src="/api/v1/projects/p-1/files/content?path=out%2Fchart.png"]')).not.toBeNull();
	});

	it('draws no project file when the stream has no project, and never opens an external address', async () => {
		const { container } = render(SessionStream, { entries: entries('![chart](out/chart.png) ![e](https://evil.example/x.png)') });
		expect(container.querySelector('.prose img')).toBeNull();
		await fireEvent.click(container.querySelector('.prose a')!);
		expect(document.querySelector('img[src^="https://"]')).toBeNull();
	});

	it('opens a data image on a tap', async () => {
		const { container } = render(SessionStream, { entries: entries(`![dot](${png})`) });
		await fireEvent.click(container.querySelector('.prose img')!);
		expect(document.querySelectorAll(`img[src="${png}"]`).length).toBe(2);
	});
});

describe('SessionStream repository clone audit (IMM-3041)', () => {
	it('shows a success as a plain row and a failure as an error row, both wrapped', () => {
		const ok = { seq: 1, kind: 'repo_clone', received_at: '2026-11-19T00:00:01Z', event: { repo_clone: { repository: 'acme/api', path: '/repos/api', status: 'cloned' } } } as unknown as LabEvent;
		const bad = { seq: 2, kind: 'repo_clone', received_at: '2026-11-19T00:00:01Z', event: { repo_clone: { repository: 'acme/web', path: '/repos/web', status: 'failed', reason: 'the folder holds other files' } } } as unknown as LabEvent;
		const { container } = render(SessionStream, { entries: stream([], [ok, bad]) });
		const rows = container.querySelectorAll('li[data-type="repo_clone"]');
		expect(rows.length).toBe(2);
		expect(rows[0].textContent).toContain('Cloned acme/api to /repos/api');
		expect(rows[0].getAttribute('data-tone')).not.toBe('error');
		expect(rows[1].getAttribute('data-tone')).toBe('error');
		expect(rows[1].textContent).toContain('Failed: the folder holds other files');
		expect(rows[1].querySelector('.detail')?.classList.contains('wrap')).toBe(true);
	});
});

describe('runs of tool calls keep what is open (IMM-3105)', () => {
	const call = (seq: number, id: string, cmd: string) => ev(seq, 'tool_started', { tool_call_id: id, name: 'Bash', input_summary: cmd });
	const fold = (events: LabEvent[]) => foldToolCalls(sessionStream([], events, false));

	it('an open lone running call stays open and focused when a second call arrives and it becomes a run', async () => {
		const first = [call(1, 'c1', 'sleep 9')];
		const { container, rerender } = render(SessionStream, { entries: fold(first) });
		const btn = container.querySelector<HTMLButtonElement>('li[data-kind="tool_call"] button.fold')!;
		await fireEvent.click(btn);
		btn.focus();
		expect(container.querySelector('.toolbody')).not.toBeNull();
		await rerender({ entries: fold([...first, call(2, 'c2', 'ls')]) });
		await waitFor(() => expect(container.querySelector('[data-testid="stream-run"]')).not.toBeNull());
		expect(container.querySelector('li[data-kind="tool_call"] .toolbody')).not.toBeNull();
		await waitFor(() => expect(document.activeElement?.closest('[data-testid="stream-run"]')).not.toBeNull());
	});

	it('a run nobody had open stays closed when it forms', async () => {
		const first = [call(1, 'c1', 'ls')];
		const { container, rerender } = render(SessionStream, { entries: fold(first) });
		await rerender({ entries: fold([...first, call(2, 'c2', 'ls')]) });
		expect(container.querySelector('[data-testid="stream-run"]')).not.toBeNull();
		expect(container.querySelector('li[data-kind="tool_call"]')).toBeNull();
	});

	it('rows already rendered inside an open run are not rendered again when a new entry arrives (IMM-2823)', async () => {
		const calls = (n: number) => Array.from({ length: n }, (_, i) => call(i + 1, `c${i + 1}`, `echo ${i + 1}`));
		const { container, rerender } = render(SessionStream, { entries: fold(calls(30)), times: true });
		await fireEvent.click(container.querySelector('button.runline')!);
		expect(container.querySelectorAll('li.folded').length).toBe(30);
		const spy = vi.spyOn(Date.prototype, 'toLocaleTimeString');
		await rerender({ entries: fold(calls(31)) });
		expect(container.querySelector('[data-testid="run-text"]')?.textContent).toBe('31 tools');
		expect(spy.mock.calls.length).toBeLessThanOrEqual(3);
		spy.mockRestore();
	});

	it('a call in a collapsed run that moves to pending breaks out so it is visible', async () => {
		const base = [call(1, 'c1', 'ls'), call(2, 'c2', 'rm x')];
		const { container, rerender } = render(SessionStream, { entries: fold(base) });
		expect(container.querySelector('[data-testid="stream-run"]')).not.toBeNull();
		expect(container.querySelector('li[data-kind="tool_call"]')).toBeNull();
		const req = ev(3, 'permission_requested', { request_id: 'r1', tool_call_id: 'c2', tool_name: 'Bash', input_json: '{"command":"rm x"}' });
		await rerender({ entries: fold([...base, req]) });
		expect(container.querySelector('li[data-kind="tool_call"][data-state="pending"]')).not.toBeNull();
	});

	it('the run line has its own polite status that reads Ran N tools when the run ends', async () => {
		const base = [call(1, 'c1', 'ls'), call(2, 'c2', 'pwd')];
		const { container, rerender } = render(SessionStream, { entries: fold(base) });
		const status = () => container.querySelector('[data-testid="run-status"]')!;
		expect(status().getAttribute('role')).toBe('status');
		expect(status().textContent).toBe('');
		const done = (seq: number, id: string) => ev(seq, 'tool_finished', { tool_call_id: id, status: 'TOOL_STATUS_SUCCEEDED', output: 'x' });
		await rerender({ entries: fold([...base, done(3, 'c1'), done(4, 'c2')]) });
		expect(status().textContent).toBe('Ran 2 tools');
	});

	it('a call that resolves from pending joins the run before it, which opens and keeps focus on the run line', async () => {
		const base = [call(1, 'c1', 'ls'), call(2, 'c2', 'pwd'), call(3, 'c3', 'rm x')];
		const req = ev(4, 'permission_requested', { request_id: 'r1', tool_call_id: 'c3', tool_name: 'Bash', input_json: '{"command":"rm x"}' });
		const { container, rerender } = render(SessionStream, { entries: fold([...base.slice(0, 2)]) });
		await rerender({ entries: fold([...base, req]) });
		const row = container.querySelector<HTMLElement>('li[data-kind="tool_call"][data-state="pending"]')!;
		expect(row).not.toBeNull();
		const btn = row.querySelector<HTMLButtonElement>('button.fold')!;
		await fireEvent.click(btn);
		btn.focus();
		const grant = ev(5, 'permission_resolved', { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' });
		await rerender({ entries: fold([...base, req, grant]) });
		await waitFor(() => expect(container.querySelector('button.runline')?.getAttribute('aria-expanded')).toBe('true'));
		await waitFor(() => expect(document.activeElement).toBe(container.querySelector('button.runline')));
	});

	// A person clicks Allow without expanding the row: the buttons go away when the answer is sent.
	async function answerPending(composer: boolean, slow = false) {
		const base = [call(1, 'c1', 'ls'), call(2, 'c2', 'pwd'), call(3, 'c3', 'rm x')];
		const req = ev(4, 'permission_requested', { request_id: 'r1', tool_call_id: 'c3', tool_name: 'Bash', input_json: '{"command":"rm x"}' });
		const held = { request_id: 'r1', tool_call_id: 'c3', tool_name: 'Bash', input_json: '{}', input_truncated: false, answered: false, suggestions: [], always_allow: [] };
		let release = () => {};
		const answer = vi.fn(() => (slow ? new Promise<void>((r) => (release = r)) : Promise.resolve()));
		const props = { answer, pending: new Map([['r1', held]]) };
		const { container, rerender } = render(SessionStream, { entries: fold(base.slice(0, 2)), ...props });
		await rerender({ entries: fold([...base, req]), ...props });
		const allow = (await screen.findByRole('button', { name: 'Allow' })) as HTMLButtonElement;
		allow.focus();
		await fireEvent.click(allow);
		let other: HTMLInputElement | undefined;
		if (slow) {
			// A browser moves focus to the page when the focused button is disabled, before the answer lands.
			await waitFor(() => expect(allow.disabled).toBe(true));
			// jsdom does not blur a disabled button, so move focus to the body by hand, as the browser does.
			document.body.tabIndex = -1;
			document.body.focus();
			document.body.removeAttribute('tabindex');
			expect(document.activeElement).toBe(document.body);
			if (composer) {
				other = document.createElement('input');
				document.body.appendChild(other);
				other.focus();
			}
			release();
			await tick();
		} else allow.focus();
		await rerender({ entries: fold([...base, req]), answer, pending: new Map([['r1', { ...held, answered: true }]]) });
		await waitFor(() => expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull());
		if (composer && !slow) {
			other = document.createElement('input');
			document.body.appendChild(other);
			other.focus();
		}
		const grant = ev(5, 'permission_resolved', { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' });
		await rerender({ entries: fold([...base, req, grant]), answer, pending: new Map() });
		await waitFor(() => expect(container.querySelector('[data-testid="stream-run"]')).not.toBeNull());
		return { container, other };
	}

	it('focus stays in the stream when a person answers a pending call and it joins the run before it', async () => {
		const { container } = await answerPending(false);
		await waitFor(() => expect(container.querySelector('button.runline')?.getAttribute('aria-expanded')).toBe('true'));
		await waitFor(() => expect(document.activeElement).toBe(container.querySelector('button.runline')));
	});

	it('does not take focus back from something outside the stream after the answer', async () => {
		const { container, other } = await answerPending(true);
		await tick();
		await tick();
		expect(document.activeElement).toBe(other);
		expect(container.contains(document.activeElement)).toBe(false);
		other!.remove();
	});

	it('focus ends on the run line when focus fell to the page while the answer was in flight', async () => {
		const { container } = await answerPending(false, true);
		await waitFor(() => expect(container.querySelector('button.runline')?.getAttribute('aria-expanded')).toBe('true'));
		await waitFor(() => expect(document.activeElement).toBe(container.querySelector('button.runline')));
	});

	it('does not take focus from the composer when the answer was in flight', async () => {
		const { container, other } = await answerPending(true, true);
		await tick();
		await tick();
		expect(document.activeElement).toBe(other);
		expect(container.contains(document.activeElement)).toBe(false);
		other!.remove();
	});

	it('a closed run that gains an untouched member stays closed', async () => {
		const base = [call(1, 'c1', 'ls'), call(2, 'c2', 'pwd')];
		const { container, rerender } = render(SessionStream, { entries: fold(base) });
		await fireEvent.click(container.querySelector('button.runline')!);
		await fireEvent.click(container.querySelector('button.runline')!);
		expect(container.querySelector('button.runline')?.getAttribute('aria-expanded')).toBe('false');
		await rerender({ entries: fold([...base, call(3, 'c3', 'date')]) });
		expect(container.querySelector('[data-testid="run-text"]')?.textContent).toBe('3 tools');
		expect(container.querySelector('button.runline')?.getAttribute('aria-expanded')).toBe('false');
	});

	it('a run already finished when history loads does not announce', async () => {
		const done = (seq: number, id: string) => ev(seq, 'tool_finished', { tool_call_id: id, status: 'TOOL_STATUS_SUCCEEDED', output: 'x' });
		const { container } = render(SessionStream, { entries: fold([call(1, 'c1', 'ls'), call(2, 'c2', 'pwd'), done(3, 'c1'), done(4, 'c2')]) });
		await tick();
		expect(container.querySelector('[data-testid="run-status"]')?.textContent).toBe('');
	});
});
