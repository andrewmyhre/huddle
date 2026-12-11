import { describe, expect, it } from 'vitest';
import type { SessionMessage, LabEvent } from '$lib/api';
import { contextFillText, sessionStream, permissionResolutions, questionResolutions } from './agentEvent';

function answered(seq: number, id: string, answeredBy?: string): LabEvent {
	const body = { request_id: id, outcome: 'QUESTION_OUTCOME_ANSWERED', ...(answeredBy ? { answered_by: answeredBy } : {}) };
	return { event: { agent_event: { agent_id: 'a', seq, question_answered: body } }, kind: 'question_answered', received_at: '2026-11-14T00:00:00Z', seq } as LabEvent;
}

describe('questionResolutions answeredBy (IMM-2177)', () => {
	it('reads a person, the timeout, and anything else as unknown', () => {
		const got = questionResolutions([
			answered(1, 'p', 'PERMISSION_ANSWERER_PERSON'),
			answered(2, 't', 'PERMISSION_ANSWERER_TIMEOUT'),
			answered(3, 'r', 'PERMISSION_ANSWERER_RULE'),
			answered(4, 'n')
		]);
		expect(['p', 't', 'r', 'n'].map((id) => got.get(id)?.answeredBy)).toEqual(['person', 'timeout', '', '']);
	});
});

describe('permissionResolutions answeredBy (IMM-2581)', () => {
	const resolved = (seq: number, id: string, answeredBy: string): LabEvent =>
		({
			event: { agent_event: { agent_id: 'a', seq, permission_resolved: { request_id: id, outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: answeredBy } } },
			kind: 'permission_resolved',
			received_at: '2026-11-14T00:00:00Z',
			seq
		}) as LabEvent;
	it('reads Auto mode as its own answerer, beside a person, a rule and the timeout', () => {
		const got = permissionResolutions([
			resolved(1, 'p', 'PERMISSION_ANSWERER_PERSON'),
			resolved(2, 'r', 'PERMISSION_ANSWERER_RULE'),
			resolved(3, 't', 'PERMISSION_ANSWERER_TIMEOUT'),
			resolved(4, 'a', 'PERMISSION_ANSWERER_AUTO'),
			resolved(5, 'x', 'PERMISSION_ANSWERER_SOMETHING'),
			resolved(6, 'e', 'PERMISSION_ANSWERER_AUTO_EDITS')
		]);
		expect(['p', 'r', 't', 'a', 'x', 'e'].map((id) => got.get(id)?.answeredBy)).toEqual(['person', 'rule', 'timeout', 'auto', '', 'auto_edits']);
	});
});

describe('sessionStream places a folded message (IMM-2209)', () => {
	const msg = (o: Partial<SessionMessage>): SessionMessage => ({
		n: 1, message: 'm', prompt_id: 'conv-c-1', turn_id: '', sent_at: '2026-11-14T00:00:00Z', completed_at: null,
		success: null, created_by: 'u', queued: false, consumed_at: null, output_schema: null, structured_output: null,
		error: '', failure: '', reply: '', temperature: null, fresh: false, ...o
	});
	const tool = (seq: number, at: string): LabEvent =>
		({ event: { agent_event: { agent_id: 'a', seq, tool_started: { tool_call_id: `t${seq}`, name: 'Bash' } } }, kind: 'tool_started', received_at: at, seq }) as LabEvent;
	const events = [tool(1, '2026-11-14T00:00:01Z'), tool(2, '2026-11-14T00:00:05Z')];

	it('shows it where the agent took it in, its queued mark gone', () => {
		const folded = msg({ n: 2, sent_at: '2026-11-14T00:00:02Z', consumed_at: '2026-11-14T00:00:06Z', turn_id: 'u1' });
		const got = sessionStream([msg({ turn_id: 'u1' }), folded], events);
		expect(got.map((x) => x.key)).toEqual(['m1', 'e1', 'e2', 'm2']);
		expect(got[3].at).toBe('2026-11-14T00:00:06Z');
		expect(got[3].turn).toBe('open');
	});

	it('shows a message not yet taken in where it was sent, queued', () => {
		const waiting = msg({ n: 2, sent_at: '2026-11-14T00:00:02Z', queued: true });
		const got = sessionStream([msg({ turn_id: 'u1' }), waiting], events);
		expect(got.map((x) => x.key)).toEqual(['m1', 'e1', 'm2', 'e2']);
		expect(got[2].turn).toBe('queued');
	});

	it('keeps a queued message queued on an ended session, to go on resume', () => {
		const [, x] = sessionStream([msg({ turn_id: 'u1' }), msg({ n: 2, queued: true })], [], false);
		expect(x.turn).toBe('queued');
	});
});

describe('a cancelled turn (IMM-2452)', () => {
	const msg = (o: Partial<SessionMessage>): SessionMessage => ({
		n: 1, message: 'm', prompt_id: 'conv-c-1', turn_id: 'u1', sent_at: '2026-11-19T00:00:00Z', completed_at: '2026-11-19T00:00:03Z',
		success: false, created_by: 'u', queued: false, consumed_at: '2026-11-19T00:00:01Z', output_schema: null, structured_output: null,
		error: 'cancelled', failure: 'cancelled', reply: '', temperature: null, fresh: false, ...o
	});
	const completed = (failure: string, success = false): LabEvent =>
		({
			event: { agent_event: { agent_id: 'a', seq: 9, turn_completed: { turn_id: 'u1-abcdef12', prompt_id: 'conv-c-1', success, failure, error: 'cut', cancellation: { by: 's1', at: '2026-11-19T00:00:02Z' } } } },
			kind: 'turn_completed',
			received_at: '2026-11-19T00:00:03Z',
			seq: 9
		}) as LabEvent;

	it('reads cancelled, not failed, on the message', () => {
		const [x] = sessionStream([msg({})], [], false);
		expect(x.turn).toBe('cancelled');
	});

	it('keeps any other failure failed', () => {
		const [x] = sessionStream([msg({ failure: 'turn_interrupted' })], [], false);
		expect(x.turn).toBe('failed');
	});

	it('reads cancelled with when on the turn_completed event, and failed otherwise', () => {
		const [, cancelled] = sessionStream([msg({})], [completed('TURN_FAILURE_CANCELLED')], false);
		expect(cancelled.detail).toContain('cancelled at 2026-11-19T00:00:02Z');
		expect(cancelled.detail).not.toContain('failed');
		const [, failed] = sessionStream([msg({})], [completed('TURN_FAILURE_TURN_INTERRUPTED')], false);
		expect(failed.detail).toContain('failed');
	});
});

describe('context fill and manual compaction (IMM-2455)', () => {
	const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
		({ event: { agent_event: { agent_id: 'a', seq, [kind]: body } }, kind, received_at: '2026-11-19T00:00:00Z', seq }) as LabEvent;

	it('reads a fill as tokens of the window with a percentage, about when estimated', () => {
		expect(contextFillText(41000, 200000, true)).toBe('about 41,000 of 200,000 tokens (21%)');
		expect(contextFillText(41000, 200000, false)).toBe('41,000 of 200,000 tokens (21%)');
		expect(contextFillText(41000, 0, true)).toBe('about 41,000 tokens');
	});

	it('shows a context_usage event as its fill, and a failed manual compaction with its error', () => {
		const [fill, failed] = sessionStream(
			[],
			[
				ev(1, 'context_usage', { used_tokens: '41000', window_tokens: '200000', estimated: true }),
				ev(2, 'compaction', { phase: 'COMPACTION_PHASE_FINISHED', trigger: 'COMPACTION_TRIGGER_MANUAL', request_id: 'r', error: 'Not enough messages to compact.' })
			],
			false
		);
		expect(fill.detail).toContain('about 41,000 of 200,000 tokens (21%)');
		expect(failed.detail).toBe('finished, manual: Not enough messages to compact.');
		expect(failed.detail).toContain('Not enough messages to compact.');
	});
});

describe('background_tasks_changed in the stream (IMM-2926)', () => {
	const ev = (seq: number, body: Record<string, unknown>): LabEvent =>
		({ event: { agent_event: { agent_id: 'a', seq, background_tasks_changed: body } }, kind: 'background_tasks_changed', received_at: '2026-11-19T00:00:00Z', seq }) as LabEvent;

	it('reads the kinds the way the waiting line does, and an empty list as none left', () => {
		const [two, none] = sessionStream(
			[],
			[
				ev(1, { tasks: [{ task_id: 'x', kind: 'BACKGROUND_TASK_KIND_SHELL' }, { task_id: 'y', kind: 'BACKGROUND_TASK_KIND_MONITOR' }, { task_id: 'z' }] }),
				ev(2, {})
			],
			false
		);
		expect(two.detail).toBe('a waiting on 3 background tasks (1 shell command, 1 monitor, 1 other task)');
		expect(none.detail).toBe('a no background tasks');
	});
});

describe('sessionStream shows a server notice (IMM-2464)', () => {
	it('reads its text as the detail and is never hidden', async () => {
		const { isVisible } = await import('$lib/displayFilter');
		const text = '1 egress allow-list entry gave this launch no rule: service media/jellyfin runs on the host network.';
		const notice = { event: { notice: { code: 'egress_skipped', text } }, kind: 'notice', received_at: '2026-11-19T00:00:00Z', seq: 1 } as LabEvent;
		const [entry] = sessionStream([], [notice]);
		expect(entry.type).toBe('notice');
		expect(entry.detail).toBe(text);
		expect(isVisible(entry, { messages: false, thoughts: false, tool_uses: false, hooks: false, timestamps: false })).toBe(true);
	});
});

describe('sessionStream shows the repository clone audit (IMM-3041)', () => {
	const clone = (seq: number, at: string, repo_clone: object) => ({ seq, kind: 'repo_clone', received_at: at, event: { repo_clone } }) as unknown as LabEvent;
	it('reads one line per repository with a check or a cross, and is never hidden', async () => {
		const { isVisible } = await import('$lib/displayFilter');
		const off = { messages: false, thoughts: false, tool_uses: false, hooks: false, timestamps: false };
		const entries = sessionStream(
			[],
			[
				clone(1, '2026-12-04T00:00:01Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned' }),
				clone(2, '2026-12-04T00:00:01Z', { repository: 'acme/web', path: '/repos/web', status: 'updated' }),
				clone(3, '2026-12-04T00:00:01Z', { repository: 'acme/old', path: '/repos/old', status: 'failed', reason: 'the folder holds other files' })
			]
		);
		expect(entries.map((e) => e.detail)).toEqual([
			'Cloned acme/api to /repos/api \u2713',
			'Updated acme/web in /repos/web \u2713',
			'Failed: the folder holds other files (acme/old at /repos/old) \u2717'
		]);
		expect(entries.map((e) => e.result?.failed)).toEqual([false, false, true]);
		expect(entries.every((e) => isVisible(e, off))).toBe(true);
	});

	it('shows a cloning line until its final line replaces it, keyed by repository and path (IMM-3043)', () => {
		const at = '2026-12-04T00:00:01Z';
		const live = sessionStream([], [clone(1, at, { repository: 'acme/api', path: '/repos/api', status: 'cloning' })]);
		expect(live.map((e) => e.detail)).toEqual(['Cloning acme/api\u2026']);
		expect(live[0].result?.failed).toBe(false);
		const done = sessionStream(
			[],
			[
				clone(1, at, { repository: 'acme/api', path: '/repos/api', status: 'cloning' }),
				clone(2, at, { repository: 'acme/web', path: '/repos/web', status: 'cloning' }),
				clone(3, at, { repository: 'acme/api', path: '/repos/api', status: 'cloned' }),
				clone(4, at, { repository: 'acme/web', path: '/repos/web', status: 'failed', reason: 'skipped' })
			]
		);
		expect(done.map((e) => e.detail)).toEqual(['Cloned acme/api to /repos/api \u2713', 'Failed: skipped (acme/web at /repos/web) \u2717']);
		// The same repository at another path is another line.
		const two = sessionStream(
			[],
			[
				clone(1, at, { repository: 'acme/api', path: '/repos/api', status: 'cloning' }),
				clone(2, at, { repository: 'acme/api', path: '/repos/api-2', status: 'cloned' })
			]
		);
		expect(two.map((e) => e.detail)).toEqual(['Cloning acme/api\u2026', 'Cloned acme/api to /repos/api-2 \u2713']);
	});

	it('reads a trailing cloning line as interrupted when the run is not live, and as progress when it is', () => {
		const ev = [clone(1, '2026-12-04T00:00:01Z', { repository: 'acme/api', path: '/repos/api', status: 'cloning' })];
		const [dead] = sessionStream([], ev, false);
		expect(dead.detail).toBe('Interrupted: cloning acme/api to /repos/api did not finish \u2717');
		expect(dead.result?.failed).toBe(true);
		const [alive] = sessionStream([], ev, true);
		expect(alive.detail).toBe('Cloning acme/api\u2026');
		expect(alive.result?.failed).toBe(false);
		// An outcome that arrived is shown as itself, live or not.
		const done = [...ev, clone(2, '2026-12-04T00:00:02Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned' })];
		expect(sessionStream([], done, false).map((e) => e.detail)).toEqual(['Cloned acme/api to /repos/api \u2713']);
	});

	it('says a clone was retried (IMM-3044)', () => {
		const [e] = sessionStream([], [clone(1, '2026-12-04T00:00:01Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned', reason: 'retried after an interrupted clone' })]);
		expect(e.detail).toBe('Cloned acme/api to /repos/api (retried after an interrupted clone) \u2713');
	});

	it('puts the audit at the start of the session even when it was reported after the first message', () => {
		const msg = { n: 1, message: 'hello', prompt_id: 'conv-c-1', turn_id: '', sent_at: '2026-12-04T00:00:00Z', completed_at: null, consumed_at: null, queued: false } as unknown as SessionMessage;
		const entries = sessionStream([msg], [clone(1, '2026-12-04T00:00:05Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned' })]);
		expect(entries[0].type).toBe('repo_clone');
		expect(entries.length).toBe(2);
	});
});

describe('sessionStream lists the volume mounts at the start (IMM-3182)', () => {
	const mount = (seq: number, at: string, volume_mount: object) => ({ seq, kind: 'volume_mount', received_at: at, event: { volume_mount } }) as unknown as LabEvent;
	const clone = (seq: number, at: string, repo_clone: object) => ({ seq, kind: 'repo_clone', received_at: at, event: { repo_clone } }) as unknown as LabEvent;
	const msg = { n: 1, message: 'hello', prompt_id: 'conv-c-1', turn_id: '', sent_at: '2026-12-04T00:00:00Z', completed_at: null, consumed_at: null, queued: false } as unknown as SessionMessage;

	it('reads one line per mount above the clone audit, once however many runs listed it', () => {
		const entries = sessionStream(
			[msg],
			[
				clone(1, '2026-12-04T00:00:01Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned' }),
				mount(2, '2026-12-04T00:00:02Z', { name: 'data', path: '/mnt/data', read_only: false }),
				mount(3, '2026-12-04T00:00:02Z', { name: 'cache', path: '/mnt/cache', read_only: true }),
				// A resume lists them again.
				mount(4, '2026-12-04T00:00:09Z', { name: 'data', path: '/mnt/data', read_only: false })
			]
		);
		expect(entries.map((e) => e.detail)).toEqual([
			'Mounted volume cache at /mnt/cache (read-only) ✓',
			'Mounted volume data at /mnt/data ✓',
			'Cloned acme/api to /repos/api ✓',
			'hello'
		]);
		expect(entries.slice(0, 2).every((e) => e.type === 'volume_mount')).toBe(true);
	});

	it('shows only the latest run of mounts, so an unlinked volume is gone (IMM-3183)', () => {
		const entries = sessionStream(
			[msg],
			[
				mount(1, '2026-12-04T00:00:01Z', { name: 'data', path: '/mnt/data', read_only: false, run: 1 }),
				mount(2, '2026-12-04T00:00:01Z', { name: 'old', path: '/mnt/old', read_only: false, run: 1 }),
				mount(5, '2026-12-04T00:00:09Z', { name: 'data', path: '/mnt/data', read_only: true, run: 2 })
			]
		);
		expect(entries.filter((e) => e.type === 'volume_mount').map((e) => e.detail)).toEqual(['Mounted volume data at /mnt/data (read-only) ✓']);
	});

	it('shows no mount when the latest run mounts none, by its marker (IMM-3183)', () => {
		const entries = sessionStream(
			[msg],
			[
				mount(1, '2026-12-04T00:00:01Z', { name: 'data', path: '/mnt/data', read_only: false, run: 1 }),
				mount(4, '2026-12-04T00:00:09Z', { run: 2 })
			]
		);
		expect(entries.some((e) => e.type === 'volume_mount')).toBe(false);
		expect(entries.map((e) => e.type)).toEqual(['user']);
	});

	// Kills: a volume_mount row with no ok result, a different result, or no
	// check mark, so it reads unlike a clone that worked (IMM-3183).
	it('gives a mount row the same result and check mark as a clone that worked (IMM-3183)', () => {
		const [m, c] = sessionStream(
			[],
			[
				clone(1, '2026-12-04T00:00:01Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned' }),
				mount(2, '2026-12-04T00:00:02Z', { name: 'data', path: '/mnt/data', read_only: false, run: 1 })
			]
		);
		expect(m.type).toBe('volume_mount');
		expect(c.type).toBe('repo_clone');
		expect(m.result).toEqual(c.result);
		expect(m.result).toEqual({ status: 'ok', error: '', failed: false, output: '', outputTruncated: false });
		expect(m.detail.endsWith(' \u2713')).toBe(true);
		expect(c.detail.endsWith(' \u2713')).toBe(true);
	});

	// Kills: comparing a legacy event's missing run as older or newer than a
	// named run by anything but its seq (IMM-3183).
	it('shows only the newer run when legacy mounts with no run come before named ones (IMM-3183)', () => {
		const entries = sessionStream(
			[msg],
			[
				mount(1, '2026-12-04T00:00:01Z', { name: 'legacy', path: '/mnt/legacy', read_only: false }),
				mount(2, '2026-12-04T00:00:01Z', { name: 'data', path: '/mnt/data', read_only: false }),
				mount(5, '2026-12-04T00:00:09Z', { name: 'data', path: '/mnt/data', read_only: true, run: 3 }),
				mount(6, '2026-12-04T00:00:09Z', { name: 'new', path: '/mnt/new', read_only: false, run: 3 })
			]
		);
		expect(entries.filter((e) => e.type === 'volume_mount').map((e) => e.key)).toEqual(['e5', 'e6']);
	});

	it('has no mount line when the session mounts no volume', () => {
		const entries = sessionStream([msg], [clone(1, '2026-12-04T00:00:01Z', { repository: 'acme/api', path: '/repos/api', status: 'cloned' })]);
		expect(entries.some((e) => e.type === 'volume_mount')).toBe(false);
		expect(entries.map((e) => e.type)).toEqual(['repo_clone', 'user']);
	});
});
