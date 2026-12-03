import { describe, it, expect, vi, afterEach } from 'vitest';
import { readFileSync } from 'node:fs';
import type { ActivitySession, ActivitySubAgent } from '$lib/api';
import {
	CHIPS,
	LIVE_CHIPS,
	ROLLUP_ORDER,
	STATE_LABELS,
	createPoller,
	filtersQuery,
	formatSince,
	isUUID,
	resolveRef,
	groupSessions,
	passesChips,
	sessionLabel,
	stateMarker,
	statusesFor,
	subAgentRows,
	updatedSince,
	updatedWithin,
	isLive,
	parseFilters,
	rollUp,
	subsState,
	subSummary,
	headline,
	type Chip,
	type PollRun
} from './activity';

const orgA = { id: 'org-a', slug: 'acme', name: 'Acme' };
const orgB = { id: 'org-b', slug: 'beta', name: 'Beta' };

function session(over: Partial<ActivitySession> = {}): ActivitySession {
	return {
		id: 's-1',
		organization: orgA,
		project: { id: 'p-1', slug: 'huddle-go', name: 'huddle-go' },
		title: 'Fix flaky lifecycle test',
		status: 'running',
		state: 'running',
		waiting: false,
		attention: false,
		lost: false,
		detail: '',
		provider_name: 'Anthropic',
		model: 'claude-opus-5-5',
		created_by: 'u-1',
		created_at: '2026-11-15T10:00:00Z',
		updated_at: '2026-11-15T10:00:00Z',
		state_since: '2026-11-15T10:00:00Z',
		sub_agents: [],
		...over
	};
}

function agent(id: string, parent: string, over: Partial<ActivitySubAgent> = {}): ActivitySubAgent {
	return { id, parent_id: parent, name: id, model: 'm', state: 'running', waiting: false, detail: '', state_since: '2026-11-15T10:00:00Z', ...over };
}

describe('states and chips', () => {
	it('labels every state, sub-agent done included', () => {
		expect(STATE_LABELS).toEqual({
			running: 'Running',
			starting: 'Starting',
			queued: 'Queued',
			waiting: 'Waiting for input',
			stopping: 'Stopping',
			idle: 'Idle',
			lost: 'Not responding',
			stopped: 'Stopped',
			failed: 'Failed',
			interrupted: 'Interrupted',
			done: 'Done'
		});
	});

	it('offers the nine session states as chips and presses only the live ones by default', () => {
		expect(CHIPS).toEqual(['running', 'queued', 'waiting', 'stopping', 'idle', 'lost', 'stopped', 'failed', 'interrupted']);
		expect(LIVE_CHIPS).toEqual(['running', 'queued', 'waiting', 'stopping', 'idle', 'lost']);
	});

	it('asks the server for running and idle by default', () => {
		expect(statusesFor(new Set(LIVE_CHIPS))).toEqual(['running', 'queued', 'idle']);
	});

	it('asks for running and idle for Waiting alone and for Not responding alone, as they are stored that way', () => {
		expect(statusesFor(new Set<Chip>(['waiting']))).toEqual(['running', 'queued', 'idle']);
		expect(statusesFor(new Set<Chip>(['lost']))).toEqual(['running', 'queued', 'idle']);
		// Stopping is derived: a stopping session is stored running or idle (IMM-2263).
		expect(statusesFor(new Set<Chip>(['stopping']))).toEqual(['running', 'queued', 'idle']);
	});

	it('asks for running and idle for Running too, since a sub-agent can run under an idle root', () => {
		expect(statusesFor(new Set<Chip>(['running']))).toEqual(['running', 'queued', 'idle']);
	});

	it('asks for queued sessions under every live chip a queued root can roll up to (IMM-2413)', () => {
		expect(statusesFor(new Set<Chip>(['queued']))).toEqual(['queued']);
		for (const c of ['running', 'waiting', 'stopping', 'lost'] as const) expect(statusesFor(new Set<Chip>([c]))).toContain('queued');
		expect(statusesFor(new Set<Chip>(['idle']))).toEqual(['idle']);
	});

	it('shows a queued session as live and lets the Queued chip through', () => {
		expect(passesChips(session({ state: 'queued' }), new Set<Chip>(['queued']))).toBe(true);
		expect(passesChips(session({ state: 'queued' }), new Set<Chip>(['running']))).toBe(false);
		expect(isLive(session({ state: 'queued' }))).toBe(true);
	});

	it('asks for each ended status its chip names, and nothing for no chip', () => {
		expect(statusesFor(new Set<Chip>(['stopped']))).toEqual(['stopped']);
		expect(statusesFor(new Set<Chip>(['failed', 'interrupted', 'idle']))).toEqual(['idle', 'failed', 'interrupted']);
		expect(statusesFor(new Set<Chip>())).toEqual([]);
	});

	it('lets a session through when its state chip is pressed', () => {
		const live = new Set(LIVE_CHIPS);
		for (const state of ['running', 'queued', 'waiting', 'stopping', 'idle', 'lost'] as const) expect(passesChips(session({ state }), live)).toBe(true);
		for (const state of ['stopped', 'failed', 'interrupted'] as const) expect(passesChips(session({ state }), live)).toBe(false);
	});

	it('shows a starting session under the Running chip, and under no other (IMM-2722)', () => {
		expect(passesChips(session({ state: 'starting' }), new Set<Chip>(['running']))).toBe(true);
		expect(passesChips(session({ state: 'starting' }), new Set<Chip>(['queued', 'idle', 'lost']))).toBe(false);
		expect(passesChips(session({ state: 'starting' }), new Set<Chip>())).toBe(false);
		// The Running chip asks the server for running sessions, which a starting one is stored as.
		expect(statusesFor(new Set<Chip>(['running']))).toContain('running');
	});

	it('matches the Waiting chip on attention, so a running session whose sub-agent waits (c8) is found', () => {
		const c8 = session({ state: 'running', waiting: false, attention: true });
		expect(passesChips(c8, new Set<Chip>(['waiting']))).toBe(true);
		expect(passesChips(session({ state: 'running', attention: false }), new Set<Chip>(['waiting']))).toBe(false);
		// Attention alone does not pass another chip.
		expect(passesChips(c8, new Set<Chip>(['idle']))).toBe(false);
	});
});

describe('subAgentRows', () => {
	it('nests each agent under its parent, siblings in listed order, whatever order they come in', () => {
		const rows = subAgentRows([
			agent('a', 'root'),
			agent('b', 'root'),
			agent('b1', 'b'),
			agent('a1', 'a'),
			agent('a1x', 'a1'),
			agent('a2', 'a')
		]);
		expect(rows.map((r) => `${r.agent.id}:${r.depth}`)).toEqual(['a:1', 'a1:2', 'a1x:3', 'a2:2', 'b:1', 'b1:2']);
	});

	it('keeps the c8 order: done, done, then the waiting test runner, all under the root', () => {
		const rows = subAgentRows([
			agent('s1', 'root', { state: 'done' }),
			agent('s2', 'root', { state: 'done' }),
			agent('s3', 'root', { state: 'waiting', waiting: true, detail: 'Bash: pnpm test --run' })
		]);
		expect(rows.map((r) => [r.agent.id, r.depth])).toEqual([
			['s1', 1],
			['s2', 1],
			['s3', 1]
		]);
	});

	it('nests a child listed before its parent under that parent', () => {
		const rows = subAgentRows([agent('b1', 'b'), agent('a', 'root'), agent('b', 'root')]);
		expect(rows.map((r) => `${r.agent.id}:${r.depth}`)).toEqual(['a:1', 'b:1', 'b1:2']);
	});

	it('lists each agent once even in a cycle', () => {
		const rows = subAgentRows([agent('x', 'y'), agent('y', 'x')]);
		expect(rows.map((r) => r.agent.id).sort()).toEqual(['x', 'y']);
	});
});

describe('groupSessions', () => {
	const s1 = session({ id: 's1', project: { id: 'p-z', slug: 'zeta', name: 'zeta' } });
	const s2 = session({ id: 's2', project: { id: 'p-a', slug: 'alpha', name: 'alpha' } });
	const s3 = session({ id: 's3', project: { id: 'p-z', slug: 'zeta', name: 'zeta' } });
	// Same slug as s2's project, in another organization: a different project.
	const s4 = session({ id: 's4', organization: orgB, project: { id: 'p-b', slug: 'alpha', name: 'alpha' } });

	it('with one organization, has a single group with no organization and projects by name', () => {
		const g = groupSessions([s1, s2, s3, s4], false);
		expect(g).toHaveLength(1);
		expect(g[0].organization).toBeNull();
		expect(g[0].projects.map((p) => [p.project.id, p.sessions.map((s) => s.id)])).toEqual([
			['p-a', ['s2']],
			['p-b', ['s4']],
			['p-z', ['s1', 's3']]
		]);
	});

	it('with several, groups by organization by name, then project, keeping the rows newest first', () => {
		const g = groupSessions([s4, s1, s2, s3], true);
		expect(g.map((o) => o.organization?.id)).toEqual(['org-a', 'org-b']);
		expect(g[0].projects.map((p) => [p.project.id, p.sessions.map((s) => s.id)])).toEqual([
			['p-a', ['s2']],
			['p-z', ['s1', 's3']]
		]);
		expect(g[1].projects.map((p) => p.project.id)).toEqual(['p-b']);
	});
});

describe('isLive', () => {
	it('counts running, waiting, idle and not responding, and no ended state', () => {
		for (const state of ['running', 'starting', 'waiting', 'stopping', 'idle', 'lost'] as const) expect(isLive(session({ state })), state).toBe(true);
		for (const state of ['stopped', 'failed', 'interrupted'] as const) expect(isLive(session({ state })), state).toBe(false);
	});
});

describe('updatedWithin', () => {
	const now = Date.parse('2026-11-15T12:00:00Z');

	it('lets everything through for any time', () => {
		expect(updatedWithin('2020-01-01T00:00:00Z', '', now)).toBe(true);
	});

	it('compares instants: a trimmed RFC 3339 nano time and an offset time', () => {
		// 11:00:00.0001 is inside the last hour, though as text it sorts before
		// the window's start, "11:00:00.000Z" ("1" before "Z").
		expect('2026-11-15T11:00:00.0001Z' < '2026-11-15T11:00:00.000Z').toBe(true);
		expect(updatedWithin('2026-11-15T11:00:00.0001Z', '1h', now)).toBe(true);
		expect(updatedWithin('2026-11-15T11:00:00Z', '1h', now)).toBe(true);
		expect(updatedWithin('2026-11-15T10:59:59.999999999Z', '1h', now)).toBe(false);
		// 11:30 at +01:00 is 10:30 UTC: outside, though it reads later as text.
		expect(updatedWithin('2026-11-15T11:30:00+01:00', '1h', now)).toBe(false);
		// 10:30 at -01:00 is 11:30 UTC: inside, though it reads earlier as text.
		expect(updatedWithin('2026-11-15T10:30:00-01:00', '1h', now)).toBe(true);
	});

	it('drops a time it cannot read once a window is chosen', () => {
		expect(updatedWithin('soon', '24h', now)).toBe(false);
	});
});

describe('formatSince', () => {
	const now = Date.parse('2026-11-15T12:00:00Z');
	const ago = (s: number) => new Date(now - s * 1000).toISOString();

	it('reads whole seconds, minutes, hours and days, rounded down', () => {
		expect(formatSince(ago(0), now)).toBe('0s');
		expect(formatSince(ago(59), now)).toBe('59s');
		expect(formatSince(ago(59.6), now)).toBe('59s');
		expect(formatSince(ago(60), now)).toBe('1m');
		expect(formatSince(ago(3599), now)).toBe('59m');
		expect(formatSince(ago(3600), now)).toBe('1h');
		expect(formatSince(ago(86399), now)).toBe('23h');
		expect(formatSince(ago(86400), now)).toBe('1d');
		expect(formatSince(ago(10 * 86400 + 5), now)).toBe('10d');
	});

	it('reads a time ahead of this clock as 0s, and nothing for a bad time', () => {
		expect(formatSince(ago(-30), now)).toBe('0s');
		expect(formatSince('not a time', now)).toBe('');
	});
});

describe('stateMarker (IMM-2157)', () => {
	it('marks Not responding with a diamond and every other state with a dot', () => {
		const marks = Object.fromEntries(Object.keys(STATE_LABELS).map((s) => [s, stateMarker(s as keyof typeof STATE_LABELS)]));
		expect(marks).toEqual({
			running: 'dot',
			starting: 'dot',
			queued: 'dot',
			waiting: 'dot',
			stopping: 'square',
			idle: 'dot',
			lost: 'diamond',
			stopped: 'dot',
			failed: 'dot',
			interrupted: 'dot',
			done: 'dot'
		});
	});

	it('has a diamond rule wherever the marker is drawn: the panel pill', () => {
		// happy-dom draws no ::before, so this reads each rule; the headless check measures the shape.
		const diamond = /\[data-marker='diamond'\]::before\s*{[^}]*border-radius: 1px;[^}]*transform: rotate\(45deg\);/;
		// The sessions pane's rows draw the marker as the state icon's shape (StateIcon).
		// Nor is the page: its state chips were replaced by the filter panel's tuples (IMM-2785).
		for (const f of ['src/lib/components/ActivityPanel.svelte']) {
			expect(readFileSync(f, 'utf8'), f).toMatch(diamond);
		}
	});
});

describe('sessionLabel (IMM-2211)', () => {
	it('labels a row by its model, with the provider beside it, not by its title', () => {
		expect(sessionLabel(session({ title: 'Fix flaky lifecycle test', model: 'qwen3.8:27b', provider_name: 'llama-swap' }))).toEqual({
			model: 'qwen3.8:27b',
			provider: 'llama-swap'
		});
	});

	it('trims both, and reads as the provider when there is no model', () => {
		expect(sessionLabel(session({ model: ' claude-opus-5-5 ', provider_name: ' Anthropic ' }))).toEqual({ model: 'claude-opus-5-5', provider: 'Anthropic' });
		expect(sessionLabel(session({ model: '  ', provider_name: 'Anthropic' }))).toEqual({ model: 'Anthropic', provider: '' });
		expect(sessionLabel(session({ model: '', provider_name: '' }))).toEqual({ model: 'Unknown model', provider: '' });
	});
});

describe('updatedSince', () => {
	it('turns an Updated choice into a time that far back', () => {
		const now = Date.parse('2026-11-15T12:00:00Z');
		expect(updatedSince('', now)).toBeUndefined();
		expect(updatedSince('1h', now)).toBe('2026-11-15T11:00:00.000Z');
		expect(updatedSince('7d', now)).toBe('2026-11-08T12:00:00.000Z');
	});
});

describe('createPoller', () => {
	afterEach(() => {
		vi.useRealTimers();
	});

	it('runs at once, then again the interval after each run ends', async () => {
		vi.useFakeTimers();
		const tick = vi.fn(async () => {});
		const p = createPoller(tick, 2500);
		p.start();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(2499);
		expect(tick).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(1);
		expect(tick).toHaveBeenCalledTimes(2);
		p.stop();
	});

	it('leaves no timer behind once stopped', async () => {
		vi.useFakeTimers();
		const tick = vi.fn(async () => {});
		const p = createPoller(tick, 2500);
		p.start();
		await vi.advanceTimersByTimeAsync(0);
		p.stop();
		expect(vi.getTimerCount()).toBe(0);
		await vi.advanceTimersByTimeAsync(10_000);
		expect(tick).toHaveBeenCalledTimes(1);
	});

	it('marks a run in flight at stop as inactive and schedules nothing after it', async () => {
		vi.useFakeTimers();
		let release!: () => void;
		let seen: PollRun | null = null;
		const tick = vi.fn(async (run: PollRun) => {
			seen = run;
			await new Promise<void>((r) => (release = r));
		});
		const p = createPoller(tick, 2500);
		p.start();
		await vi.advanceTimersByTimeAsync(0);
		expect(seen!.active()).toBe(true);
		expect(seen!.signal.aborted).toBe(false);
		p.stop();
		expect(seen!.active()).toBe(false);
		expect(seen!.signal.aborted).toBe(true);
		release();
		await vi.advanceTimersByTimeAsync(10_000);
		expect(tick).toHaveBeenCalledTimes(1);
		expect(vi.getTimerCount()).toBe(0);
	});

	it('drops a run overtaken by now(): it reads inactive and schedules nothing, so one chain remains', async () => {
		vi.useFakeTimers();
		const releases: Array<() => void> = [];
		const runs: PollRun[] = [];
		const tick = vi.fn(async (run: PollRun) => {
			runs.push(run);
			await new Promise<void>((r) => releases.push(r));
		});
		const p = createPoller(tick, 2500);
		p.start();
		await vi.advanceTimersByTimeAsync(0);
		p.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).toHaveBeenCalledTimes(2);
		expect(runs[0].active()).toBe(false);
		// The overtaken request is aborted, so only one is ever in flight.
		expect(runs[0].signal.aborted).toBe(true);
		expect(runs[1].active()).toBe(true);
		expect(runs[1].signal.aborted).toBe(false);
		releases[0]();
		releases[1]();
		await vi.advanceTimersByTimeAsync(0);
		expect(vi.getTimerCount()).toBe(1);
		p.stop();
	});

	it('aborts each overtaken request on quick now() calls, leaving one live', async () => {
		vi.useFakeTimers();
		const runs: PollRun[] = [];
		const p = createPoller(async (run) => {
			runs.push(run);
			await new Promise<void>(() => {});
		}, 2500);
		p.start();
		for (let i = 0; i < 3; i++) p.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(runs).toHaveLength(4);
		expect(runs.map((r) => r.signal.aborted)).toEqual([true, true, true, false]);
		p.stop();
		expect(runs[3].signal.aborted).toBe(true);
	});

	it('backs off on failures, doubling to the cap, and returns to the interval after a success', async () => {
		vi.useFakeTimers();
		let fail = true;
		const at: number[] = [];
		const p = createPoller(
			async () => {
				at.push(Date.now());
				if (fail) throw new Error('503');
			},
			1000,
			5000
		);
		const t0 = Date.now();
		p.start();
		await vi.advanceTimersByTimeAsync(0);
		// Gaps after failures: 2 s, 4 s, then the 5 s cap.
		await vi.advanceTimersByTimeAsync(2000 + 4000 + 5000 + 5000);
		expect(at.map((t) => t - t0)).toEqual([0, 2000, 6000, 11000, 16000]);
		fail = false;
		await vi.advanceTimersByTimeAsync(5000);
		expect(at.length).toBe(6);
		// After a success, back to the plain interval.
		await vi.advanceTimersByTimeAsync(1000);
		expect(at.length).toBe(7);
		p.stop();
	});

	it('resets the backoff on now(), so a filter change asks at once and then at the interval', async () => {
		vi.useFakeTimers();
		let fail = true;
		const tick = vi.fn(async () => {
			if (fail) throw new Error('503');
		});
		const p = createPoller(tick, 1000, 30_000);
		p.start();
		await vi.advanceTimersByTimeAsync(2000 + 4000);
		expect(tick).toHaveBeenCalledTimes(3);
		fail = false;
		p.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).toHaveBeenCalledTimes(4);
		await vi.advanceTimersByTimeAsync(1000);
		expect(tick).toHaveBeenCalledTimes(5);
		p.stop();
	});

	it('resets the backoff on now() even while still failing', async () => {
		vi.useFakeTimers();
		const tick = vi.fn(async () => {
			throw new Error('503');
		});
		const p = createPoller(tick, 1000, 30_000);
		p.start();
		// Two failures: the next wait would be 4 s.
		await vi.advanceTimersByTimeAsync(2000);
		expect(tick).toHaveBeenCalledTimes(2);
		p.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).toHaveBeenCalledTimes(3);
		// One failure since the reset: 2 s, not 8 s.
		await vi.advanceTimersByTimeAsync(2000);
		expect(tick).toHaveBeenCalledTimes(4);
		p.stop();
	});

	it('keeps polling after a failed run', async () => {
		vi.useFakeTimers();
		const tick = vi.fn(async () => {
			throw new Error('503');
		});
		const p = createPoller(tick, 2500);
		p.start();
		await vi.advanceTimersByTimeAsync(5000);
		expect(tick).toHaveBeenCalledTimes(2);
		p.stop();
	});

	it('runs now on a filter change, replacing the pending timer rather than adding one', async () => {
		vi.useFakeTimers();
		const tick = vi.fn(async () => {});
		const p = createPoller(tick, 2500);
		p.start();
		await vi.advanceTimersByTimeAsync(1000);
		p.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).toHaveBeenCalledTimes(2);
		expect(vi.getTimerCount()).toBe(1);
		// The old schedule (2500 after the first run) is gone: next run is 2500 after this one.
		await vi.advanceTimersByTimeAsync(1600);
		expect(tick).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(900);
		expect(tick).toHaveBeenCalledTimes(3);
		p.stop();
	});

	it('does nothing on now() or a second start() when not running or already running', async () => {
		vi.useFakeTimers();
		const tick = vi.fn(async () => {});
		const p = createPoller(tick, 2500);
		p.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).not.toHaveBeenCalled();
		p.start();
		p.start();
		await vi.advanceTimersByTimeAsync(0);
		expect(tick).toHaveBeenCalledTimes(1);
		expect(vi.getTimerCount()).toBe(1);
		p.stop();
	});
});

describe('filters in the URL (IMM-2156)', () => {
	const q = (s: string) => new URLSearchParams(s);

	it('reads no query as the defaults: the live chips and no other filter', () => {
		const f = parseFilters(q(''));
		expect([...f.chips]).toEqual([...LIVE_CHIPS]);
		expect(f).toMatchObject({ orgID: '', projectID: '', model: '', updated: '' });
	});

	it('reads every filter, and an empty state as no chips', () => {
		const f = parseFilters(q('state=stopped,failed&organization=org-b&project=p-donk&model=qwen3.8%3A27b&updated=24h'));
		expect([...f.chips]).toEqual(['stopped', 'failed']);
		expect(f).toMatchObject({ orgID: 'org-b', projectID: 'p-donk', model: 'qwen3.8:27b', updated: '24h' });
		expect(parseFilters(q('state=')).chips.size).toBe(0);
	});

	it('reads a state naming only chips it does not know as the default, not as none', () => {
		expect([...parseFilters(q('state=bogus')).chips]).toEqual([...LIVE_CHIPS]);
		expect([...parseFilters(q('state=bogus,%20')).chips]).toEqual([...LIVE_CHIPS]);
		expect(parseFilters(q('state=,')).chips.size).toBe(0);
	});

	it('resolves an organization or project from a link: an id as itself, a slug by lookup', () => {
		const items = [
			{ id: 'p-1', slug: 'one' },
			{ id: 'p-2', slug: 'two' },
			{ id: 'p-3', slug: 'two' }
		];
		const uuid = '11111111-1111-4111-8111-111111111111';
		expect(resolveRef('', items, false)).toEqual({ state: 'none' });
		expect(resolveRef(uuid, [], false)).toEqual({ state: 'ok', id: uuid });
		expect(resolveRef(uuid.toUpperCase(), [], false)).toEqual({ state: 'ok', id: uuid.toUpperCase() });
		expect(resolveRef('p-2', items, false)).toEqual({ state: 'ok', id: 'p-2' });
		expect(resolveRef('one', items, false)).toEqual({ state: 'ok', id: 'p-1' });
		expect(resolveRef('two', items, true)).toEqual({ state: 'ambiguous' });
		expect(resolveRef('nope', items, false)).toEqual({ state: 'pending' });
		expect(resolveRef('nope', items, true)).toEqual({ state: 'unknown' });
		expect(isUUID(uuid)).toBe(true);
		expect(isUUID(uuid + 'a')).toBe(false);
		expect(isUUID('x' + uuid)).toBe(false);
	});

	it('drops a chip or an Updated choice it does not know, so an old or edited link still opens', () => {
		const f = parseFilters(q('state=running,bogus,%20idle&updated=3w'));
		expect([...f.chips]).toEqual(['running', 'idle']);
		expect(f.updated).toBe('');
	});

	it('writes the defaults as nothing, and chips in the chips order whatever order they were pressed in', () => {
		expect(filtersQuery(parseFilters(q('')))).toBe('');
		// The live chips pressed in another order are still the default.
		expect(filtersQuery({ ...parseFilters(q('')), chips: new Set<Chip>(['lost', 'idle', 'stopping', 'waiting', 'queued', 'running']) })).toBe('');
		expect(filtersQuery({ ...parseFilters(q('')), chips: new Set<Chip>(['failed', 'running']) })).toBe('state=running%2Cfailed');
		expect(filtersQuery({ ...parseFilters(q('')), chips: new Set<Chip>() })).toBe('state=');
	});

	it('writes one parameter per filter set, and reads back what it wrote', () => {
		const f = parseFilters(q('state=stopped&organization=org-b&project=p-donk&model=qwen3.8%3A27b&updated=7d'));
		const written = filtersQuery(f);
		expect(Object.fromEntries(q(written))).toEqual({
			state: 'stopped',
			organization: 'org-b',
			project: 'p-donk',
			model: 'qwen3.8:27b',
			updated: '7d'
		});
		expect(parseFilters(q(written))).toEqual(f);
		// Each filter on its own, so no one parameter stands in for another.
		const none = parseFilters(q('state='));
		expect(filtersQuery({ ...none, orgID: 'o' })).toBe('state=&organization=o');
		expect(filtersQuery({ ...none, projectID: 'p' })).toBe('state=&project=p');
		expect(filtersQuery({ ...none, model: 'm' })).toBe('state=&model=m');
		expect(filtersQuery({ ...none, updated: '1h' })).toBe('state=&updated=1h');
	});

	it('a set of the same size as the live chips but not the same chips is not the default', () => {
		const f = { ...parseFilters(q('')), chips: new Set<Chip>(['running', 'waiting', 'idle', 'stopped']) };
		expect(filtersQuery(f)).toBe('state=running%2Cwaiting%2Cidle%2Cstopped');
	});
});


describe('rollUp (IMM-2233)', () => {
	const waitingAgent = (over: Partial<ActivitySubAgent> = {}) =>
		agent('e3', 'root', { name: 'general-purpose', state: 'waiting', waiting: true, detail: 'Bash: pnpm test --run', ...over });

	it('shows running for an idle root with a running sub-agent, with no detail', () => {
		const r = rollUp(session({ state: 'idle', detail: 'root detail', sub_agents: [agent('g1', 'root', { name: 'Explore' })] }));
		expect(r).toMatchObject({ state: 'running', detail: '' });
	});

	it('shows waiting for a running root with a waiting sub-agent, and the detail names the sub-agent and its request', () => {
		const r = rollUp(session({ state: 'running', attention: true, sub_agents: [agent('e1', 'root', { state: 'done' }), waitingAgent()] }));
		expect(r).toMatchObject({ state: 'waiting', detail: 'general-purpose: Bash: pnpm test --run' });
	});

	it('names only the sub-agent when it waits with no request listed', () => {
		expect(rollUp(session({ state: 'running', sub_agents: [waitingAgent({ detail: '' })] }))).toMatchObject({
			state: 'waiting',
			detail: 'general-purpose'
		});
	});

	it('lets lost beat waiting, from either side', () => {
		const lostAgent = agent('l1', 'root', { name: 'Scrape', state: 'lost' });
		expect(rollUp(session({ state: 'waiting', waiting: true, detail: 'Bash: ls', sub_agents: [lostAgent] }))).toMatchObject({
			state: 'lost',
			detail: 'Scrape'
		});
		expect(rollUp(session({ state: 'lost', lost: true, sub_agents: [waitingAgent()] })).state).toBe('lost');
	});

	it('keeps a starting session starting, and lets lost and stopping beat it (IMM-2722)', () => {
		expect(rollUp(session({ state: 'starting' }))).toMatchObject({ state: 'starting' });
		expect(rollUp(session({ state: 'starting', sub_agents: [] }))).toMatchObject({ state: 'starting' });
		expect(rollUp(session({ state: 'stopping' }))).toMatchObject({ state: 'stopping' });
	});

	it('lets stopping beat waiting and running, and lost beat stopping (IMM-2263)', () => {
		expect(rollUp(session({ state: 'stopping', sub_agents: [waitingAgent()] }))).toMatchObject({ state: 'stopping' });
		expect(rollUp(session({ state: 'waiting', waiting: true, detail: 'Bash: ls', sub_agents: [agent('s1', 'root', { name: 'Stopper', state: 'stopping' })] }))).toMatchObject({
			state: 'stopping',
			detail: 'Stopper'
		});
		expect(rollUp(session({ state: 'running', sub_agents: [agent('s1', 'root', { name: 'Stopper', state: 'stopping' })] })).state).toBe('stopping');
		expect(rollUp(session({ state: 'stopping', sub_agents: [agent('l1', 'root', { state: 'lost' })] })).state).toBe('lost');
		expect(ROLLUP_ORDER).toEqual(['lost', 'stopping', 'waiting', 'running', 'queued', 'idle']);
		// A queued root (IMM-2413) outranks idle sub-agents and gives way to a running one.
		expect(rollUp(session({ state: 'queued', sub_agents: [agent('i1', 'root', { state: 'idle' })] })).state).toBe('queued');
		expect(rollUp(session({ state: 'queued', sub_agents: [agent('r1', 'root', { state: 'running' })] })).state).toBe('running');
	});

	it('keeps a failed root failed, whatever a sub-agent does', () => {
		const r = rollUp(session({ state: 'failed', detail: 'provider: connection refused', sub_agents: [waitingAgent()] }));
		expect(r).toMatchObject({ state: 'failed', detail: 'provider: connection refused' });
		expect(rollUp(session({ state: 'stopped', sub_agents: [waitingAgent()] })).state).toBe('stopped');
		expect(rollUp(session({ state: 'interrupted', sub_agents: [waitingAgent()] })).state).toBe('interrupted');
	});

	it('keeps an idle root idle when its sub-agents are only done or failed', () => {
		const r = rollUp(
			session({ state: 'idle', detail: '', sub_agents: [agent('d1', 'root', { state: 'done' }), agent('d2', 'root', { state: 'failed' })] })
		);
		expect(r).toMatchObject({ state: 'idle', detail: '' });
	});

	it('names a sub-agent with an empty name by its id', () => {
		const r = rollUp(session({ state: 'running', sub_agents: [agent('b8', 'root', { name: '', state: 'lost' })] }));
		expect(r).toMatchObject({ state: 'lost', detail: 'b8' });
		expect(rollUp(session({ state: 'idle', sub_agents: [waitingAgent({ name: '', detail: '' })] })).detail).toBe('e3');
	});

	it('takes the time in state from the sub-agent that sets the state, else the session', () => {
		const w = waitingAgent({ state_since: '2026-11-15T10:05:00Z' });
		expect(rollUp(session({ state: 'running', state_since: '2026-11-15T10:00:00Z', sub_agents: [w] })).since).toBe('2026-11-15T10:05:00Z');
		expect(rollUp(session({ state: 'running', state_since: '2026-11-15T10:00:00Z' })).since).toBe('2026-11-15T10:00:00Z');
		expect(rollUp(session({ state: 'failed', state_since: '2026-11-15T10:00:00Z', sub_agents: [w] })).since).toBe('2026-11-15T10:00:00Z');
	});

	it('keeps the root detail while the root is the state it shows', () => {
		expect(rollUp(session({ state: 'waiting', waiting: true, detail: 'Bash: go test', sub_agents: [agent('a', 'root', { state: 'running' })] }))).toMatchObject({
			state: 'waiting',
			detail: 'Bash: go test'
		});
	});

	it('reads a sub-agent whose state is waiting as waiting even without the flag', () => {
		expect(rollUp(session({ state: 'running', sub_agents: [agent('a', 'root', { state: 'waiting', waiting: false })] })).state).toBe('waiting');
	});

	it('reads a sub-agent waiting flag as waiting even when its state says running', () => {
		expect(rollUp(session({ state: 'running', sub_agents: [agent('a', 'root', { state: 'running', waiting: true })] })).state).toBe('waiting');
	});
});

describe('the rollup in the chips and the live count', () => {
	it('finds an idle root with a running sub-agent under Running, not under Idle', () => {
		const s = session({ state: 'idle', sub_agents: [agent('g1', 'root')] });
		expect(passesChips(s, new Set<Chip>(['running']))).toBe(true);
		expect(passesChips(s, new Set<Chip>(['idle']))).toBe(false);
	});

	it('counts an idle root with a running sub-agent as live, and a failed root with a waiting sub-agent as not', () => {
		expect(isLive(session({ state: 'idle', sub_agents: [agent('g1', 'root')] }))).toBe(true);
		expect(isLive(session({ state: 'failed', sub_agents: [agent('w', 'root', { state: 'waiting', waiting: true })] }))).toBe(false);
	});
});

describe('subsState and subSummary', () => {
	it('colours the chip by the highest state: lost, stopping, waiting, running, failed, idle, done', () => {
		const st = (...states: ActivitySubAgent['state'][]) => subsState(states.map((state, i) => agent(`a${i}`, 'root', { state })));
		expect(st('done', 'idle', 'failed', 'running', 'waiting', 'stopping')).toBe('stopping');
		expect(st('done', 'idle', 'failed', 'running', 'waiting', 'stopping', 'lost')).toBe('lost');
		expect(st('done', 'idle', 'failed', 'running', 'waiting')).toBe('waiting');
		expect(st('done', 'idle', 'failed', 'running')).toBe('running');
		expect(st('done', 'idle', 'failed')).toBe('failed');
		expect(st('done', 'idle')).toBe('idle');
		expect(st('done')).toBe('done');
		expect(st()).toBe('done');
		expect(subsState([agent('a', 'root', { state: 'running', waiting: true })])).toBe('waiting');
	});

	it('words the chip with each state counted, in the chip order', () => {
		const subs = [
			agent('a', 'root', { state: 'done' }),
			agent('b', 'root', { state: 'waiting', waiting: true }),
			agent('c', 'root', { state: 'done' }),
			agent('d', 'root', { state: 'lost' })
		];
		expect(subSummary(subs)).toBe('4 sub-agents, 1 not responding, 1 waiting, 2 done');
		expect(subSummary([agent('a', 'root')])).toBe('1 sub-agent, 1 running');
	});
});

describe('headline', () => {
	it('is the title when set, with no who part', () => {
		expect(headline(session({ title: 'Draft the API' }), 'you')).toEqual({ text: 'Draft the API', who: '' });
	});

	it('is the model with who started it when there is no title, and the provider without a model', () => {
		expect(headline(session({ title: '  ' }), 'Sam')).toEqual({ text: 'claude-opus-5-5', who: 'Sam' });
		expect(headline(session({ title: '', model: '', provider_name: 'llama-swap' }), 'you')).toEqual({ text: 'llama-swap', who: 'you' });
		expect(headline(session({ title: '', model: '', provider_name: '' }), 'you').text).toBe('Unknown model');
	});
});
