import { cleanup, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it } from 'vitest';
import type { LabAgent, LabEvent, Session, SessionMessage } from '$lib/api';
import { newConv, type Conv } from './sessionState';
import StreamStatus from './StreamStatus.svelte';
import { activityLabel, clockText, isCompacting, streamStatus, turnOutcome } from './statusLine';

afterEach(cleanup);

function agent(extra: Record<string, unknown> = {}): LabAgent {
	return { id: 'a', state: 'WORKING', children: [], tools: [], permission_requests: [], question_requests: [], ...extra } as unknown as LabAgent;
}

const ev = (...kinds: string[]) => kinds.map((kind, i) => ({ seq: i + 1, kind }) as unknown as LabEvent);

/** A live session with one turn running and the given events. */
function running(kinds: string[] = [], roots: LabAgent[] = [agent()]): Conv {
	const s = newConv({ id: 'c1', status: 'running' } as unknown as Session);
	s.view = { roots, lost: false } as never;
	s.messages = [{ turn_id: 't1', queued: false, completed_at: null, sent_at: '2026-01-01T00:00:00Z', consumed_at: '2026-01-01T00:00:10Z' } as SessionMessage];
	s.events = ev(...kinds);
	return s;
}

/** A session whose only turn has completed, with the given outcome fields on its message. */
function ended(extra: Partial<SessionMessage>, at = '2026-01-01T00:00:20Z'): Conv {
	const s = running();
	s.messages[0] = { ...s.messages[0], completed_at: at, ...extra };
	s.session = { ...s.session, status: 'idle' } as Session;
	s.view = null;
	return s;
}

const clock = (iso: string) => new Date(iso).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });

describe('activityLabel (IMM-2854)', () => {
	it('says Thinking... when the last event is a thought', () => {
		expect(activityLabel(ev('message', 'tool_started', 'tool_finished', 'thought')).label).toBe('Thinking...');
	});

	it('counts the tools started since the last non-tool event', () => {
		expect(activityLabel(ev('message', 'tool_started', 'tool_finished', 'tool_started', 'tool_finished', 'tool_started')).label).toBe('3 tool uses...');
		expect(activityLabel(ev('thought', 'tool_started', 'tool_finished', 'tool_started', 'tool_finished')).label).toBe('2 tool uses...');
		expect(activityLabel(ev('tool_started', 'thought', 'tool_started')).label).toBe('1 tool use...');
		expect(activityLabel(ev('thought', 'tool_started')).kind).toBe('tool');
	});

	it('says Working... for anything else, and before any event', () => {
		expect(activityLabel(ev('thought', 'message')).label).toBe('Working...');
		expect(activityLabel(ev('turn_started')).label).toBe('Working...');
		expect(activityLabel([]).label).toBe('Working...');
	});

	it('skips bookkeeping events: a usage report neither resets the count nor reads as Working', () => {
		expect(activityLabel(ev('tool_started', 'usage', 'tool_finished', 'context_usage', 'tool_started', 'progress')).label).toBe('2 tool uses...');
		expect(activityLabel(ev('thought', 'usage')).label).toBe('Thinking...');
	});
});

describe('waiting on background tasks (IMM-2926)', () => {
	const task = (kind: string, id = kind) => ({ id, kind, description: 'gh pr checks --watch', started_at: '2026-01-01T00:00:00Z' });
	/** A live, idle session: its turn has completed and its harness is up with the given root tasks. */
	function idleWith(tasks: unknown[], extra: Record<string, unknown> = {}): Conv {
		const s = running([], [agent({ state: 'IDLE', background_tasks: tasks, ...extra })]);
		s.messages[0] = { ...s.messages[0], completed_at: '2026-01-01T00:00:20Z', success: true };
		return s;
	}

	it('says so while idle with a task live, naming the kinds', () => {
		expect(streamStatus(idleWith([task('shell')]))).toEqual({ kind: 'background', label: 'Waiting on 1 background task (1 shell command)...' });
		expect(streamStatus(idleWith([task('shell', 'a'), task('shell', 'b'), task('monitor')]))?.label).toBe('Waiting on 3 background tasks (2 shell commands, 1 monitor)...');
	});

	it('clears when the list empties, and says nothing for a view with no tasks', () => {
		expect(streamStatus(idleWith([]))).toBeNull();
		const s = idleWith([task('shell')]);
		s.view = { roots: [agent({ state: 'IDLE', background_tasks: [] })], lost: false } as never;
		expect(streamStatus(s)).toBeNull();
	});

	it('counts every root agent', () => {
		const s = idleWith([task('shell')]);
		s.view = { roots: [agent({ background_tasks: [task('shell')] }), agent({ id: 'b', background_tasks: [task('agent')] })], lost: false } as never;
		expect(streamStatus(s)?.label).toBe('Waiting on 2 background tasks (1 shell command, 1 background agent)...');
	});

	it('is not shown on a sub-agent tab, a lost view, a session that is not live, a running turn or a waiting one', () => {
		expect(streamStatus(idleWith([task('shell')]), 'sub-1')).toBeNull();
		const lost = idleWith([task('shell')]);
		lost.view = { roots: [agent({ background_tasks: [task('shell')] })], lost: true } as never;
		expect(streamStatus(lost)).toBeNull();
		const notLive = idleWith([task('shell')]);
		notLive.view = null;
		notLive.session = { ...notLive.session, status: 'idle' } as Session;
		expect(streamStatus(notLive)).toBeNull();
		// A session that is gone (404) keeps its last view, and is not waiting on anything.
		const gone = idleWith([task('shell')]);
		gone.gone = true;
		expect(streamStatus(gone)).toBeNull();
		// A turn running reads as its activity, not as waiting.
		const turn = running([], [agent({ background_tasks: [task('shell')] })]);
		expect(streamStatus(turn)?.kind).toBe('working');
		const waiting = idleWith([task('shell')]);
		waiting.view = { roots: [agent({ background_tasks: [task('shell')], permission_requests: [{ request_id: 'r', answered: false }] })], lost: false } as never;
		expect(streamStatus(waiting)).toBeNull();
	});

	it('shows ahead of a failed last turn, which returns when the tasks end', () => {
		const s = idleWith([task('shell')]);
		s.messages[0] = { ...s.messages[0], success: false, failure: '', error: 'boom' } as SessionMessage;
		expect(streamStatus(s)?.kind).toBe('background');
		s.view = { roots: [agent({ background_tasks: [] })], lost: false } as never;
		expect(streamStatus(s)?.kind).toBe('failed');
	});

	it('draws as a status line with a turning mark', () => {
		render(StreamStatus, { s: idleWith([task('monitor')]) });
		const el = screen.getByTestId('stream-status');
		expect(el.getAttribute('data-kind')).toBe('background');
		expect(el.textContent).toContain('Waiting on 1 background task (1 monitor)...');
	});

	it('ignores background_tasks_changed events when reading the last event', () => {
		expect(activityLabel(ev('thought', 'background_tasks_changed')).label).toBe('Thinking...');
	});
});

describe('streamStatus (IMM-2854)', () => {
	it('shows the activity while a turn runs', () => {
		expect(streamStatus(running(['thought']))).toEqual({ kind: 'thinking', label: 'Thinking...' });
		expect(streamStatus(running(['message', 'tool_started']))).toEqual({ kind: 'tool', label: '1 tool use...' });
		expect(streamStatus(running([]))).toEqual({ kind: 'working', label: 'Working...' });
	});

	it('is null with nothing to show: absent, gone, a queued message, no turn', () => {
		expect(streamStatus(null)).toBeNull();
		const gone = running(['thought']);
		gone.gone = true;
		expect(streamStatus(gone)).toBeNull();
		const queued = running(['thought']);
		queued.messages[0].queued = true;
		expect(streamStatus(queued)).toBeNull();
		expect(streamStatus(newConv({ id: 'c2', status: 'idle' } as unknown as Session))).toBeNull();
	});

	it('is null while the owner is waited on: the waiting bar says so', () => {
		const s = running(['tool_started'], [agent({ permission_requests: [{ request_id: 'r1', tool_name: 'Bash' }] })]);
		expect(streamStatus(s)).toBeNull();
	});

	it('says Not responding for a lost view', () => {
		const s = running(['thought']);
		s.view = { roots: [agent()], lost: true } as never;
		expect(streamStatus(s)).toEqual({ kind: 'lost', label: 'Not responding' });
	});

	it('says the TURN failed, with its time and reason, and that an idle session can take a new message (IMM-2867)', () => {
		const at = clock('2026-01-01T00:00:20Z');
		expect(streamStatus(ended({ success: false, failure: '', error: 'Prompt is too long' }))).toEqual({
			kind: 'failed',
			label: `Turn failed ${at}: Prompt is too long. Send a message to resume.`
		});
		// No recorded error: no colon and no empty reason.
		expect(streamStatus(ended({ success: false, failure: 'unattended_tool', error: '' }))).toEqual({
			kind: 'failed',
			label: `Turn failed ${at}. Send a message to resume.`
		});
		// An unreadable time is left out.
		expect(streamStatus(ended({ success: false, failure: 'unattended_tool', error: 'boom' }, 'not a time'))?.label).toBe('Turn failed: boom. Send a message to resume.');
	});

	it('does not say the session can resume when the session itself failed or is not idle (IMM-2867)', () => {
		const s = ended({ success: false, failure: '', error: 'boom' });
		for (const status of ['failed', 'stopped'] as const) {
			s.session = { ...s.session, status } as Session;
			const label = streamStatus(s)?.label ?? '';
			expect(label, status).toBe(`Turn failed ${clock('2026-01-01T00:00:20Z')}: boom.`);
			expect(label, status).not.toContain('resume');
		}
	});

	it('read-only (IMM-3214: the workflow editor\'s agent stream) never says to send a message', () => {
		const at = clock('2026-01-01T00:00:20Z');
		expect(streamStatus(ended({ success: false, failure: 'unattended_tool', error: '' }), null, true)).toEqual({ kind: 'failed', label: `Turn failed ${at}.` });
		expect(streamStatus(ended({ success: false, failure: '', error: 'boom' }), null, true)?.label).toBe(`Turn failed ${at}: boom.`);
	});

	it('falls back to the session read\'s last_turn_error when the turn has none, and clips a long reason (IMM-2867)', () => {
		const s = ended({ success: false, failure: '', error: '' });
		s.session = { ...s.session, last_turn_error: 'from the read' } as Session;
		expect(streamStatus(s)?.label).toContain(': from the read.');
		const long = ended({ success: false, failure: '', error: 'x'.repeat(300) });
		const label = streamStatus(long)?.label ?? '';
		expect(label).toContain(`${'x'.repeat(197)}... Send a message to resume.`);
		expect(label).not.toContain('x'.repeat(198));
	});

	it('shows nothing after Done or Stopped', () => {
		expect(streamStatus(ended({ success: true, failure: '' }))).toBeNull();
		expect(streamStatus(ended({ success: false, failure: 'stopped' }))).toBeNull();
	});

	it('drops Failed once a new turn runs', () => {
		const s = ended({ success: false, failure: 'structured_output_invalid' });
		s.session = { ...s.session, status: 'running' } as Session;
		s.view = { roots: [agent()], lost: false } as never;
		s.messages.push({ turn_id: 't2', queued: false, completed_at: null, sent_at: '2026-01-01T00:00:30Z', consumed_at: '2026-01-01T00:00:31Z' } as SessionMessage);
		s.events = ev('turn_started', 'thought');
		expect(streamStatus(s)).toEqual({ kind: 'thinking', label: 'Thinking...' });
	});
});

describe('turnOutcome and clockText', () => {
	it('maps every failure name to one of the three outcomes', () => {
		expect(turnOutcome({ success: true, failure: '' })).toBe('done');
		for (const f of ['stopped', 'cancelled', 'turn_interrupted'] as const) expect(turnOutcome({ success: false, failure: f })).toBe('stopped');
		expect(turnOutcome({ success: false, failure: 'interrupted' })).toBe('failed');
		expect(turnOutcome({ success: null, failure: '' })).toBe('failed');
	});

	it('formats a time as the stream rows do, and an unknown one as empty', () => {
		expect(clockText(Date.parse('2026-01-01T00:00:20Z'))).toBe(clock('2026-01-01T00:00:20Z'));
		expect(clockText(NaN)).toBe('');
	});
});

describe('StreamStatus component (IMM-2854)', () => {
	it('draws the turning H and the label while a turn runs', () => {
		render(StreamStatus, { s: running(['tool_started', 'tool_finished', 'tool_started']) });
		const el = screen.getByTestId('stream-status');
		expect(el.getAttribute('role')).toBe('status');
		expect(el.getAttribute('data-kind')).toBe('tool');
		expect(el.textContent?.trim()).toBe('2 tool uses...');
		const svg = el.querySelector('svg')!;
		expect(svg.getAttribute('aria-hidden')).toBe('true');
		expect(svg.querySelectorAll('line')).toHaveLength(3);
		expect(svg.classList.contains('still')).toBe(false);
	});

	it('holds the H still for a failed turn', () => {
		render(StreamStatus, { s: ended({ success: false, failure: 'structured_output_invalid' }) });
		const el = screen.getByTestId('stream-status');
		expect(el.getAttribute('data-kind')).toBe('failed');
		expect(el.querySelector('svg')!.classList.contains('still')).toBe(true);
	});

	it('renders nothing after a turn that succeeded', () => {
		render(StreamStatus, { s: ended({ success: true, failure: '' }) });
		expect(screen.queryByTestId('stream-status')).toBeNull();
	});
});

describe('Compacting... (IMM-2865)', () => {
	const compaction = (seq: number, phase: string) =>
		({ seq, kind: 'compaction', event: { agent_event: { compaction: { phase } } } }) as unknown as LabEvent;
	const plain = (seq: number, kind: string) => ({ seq, kind }) as unknown as LabEvent;
	const STARTED = 'COMPACTION_PHASE_STARTED';
	const FINISHED = 'COMPACTION_PHASE_FINISHED';

	it('says Compacting... from the started phase, then Working... once it finishes', () => {
		const s = running([]);
		s.events = [plain(1, 'turn_started'), compaction(2, STARTED)];
		expect(streamStatus(s)).toEqual({ kind: 'compacting', label: 'Compacting...' });
		s.events = [...s.events, compaction(3, FINISHED)];
		expect(streamStatus(s)).toEqual({ kind: 'working', label: 'Working...' });
	});

	it.each(['turn_completed', 'provider_error', 'agent_finished', 'turn_started'])('stops on %s when the finish never arrives', (kind) => {
		expect(isCompacting([plain(1, 'turn_started'), compaction(2, STARTED)])).toBe(true);
		expect(isCompacting([plain(1, 'turn_started'), compaction(2, STARTED), plain(3, kind)])).toBe(false);
	});

	it('is a compaction of the current run only: a started one before a finished one is over', () => {
		expect(isCompacting([compaction(1, STARTED), compaction(2, FINISHED), compaction(3, STARTED)])).toBe(true);
		expect(isCompacting([compaction(1, STARTED), compaction(2, FINISHED)])).toBe(false);
		expect(isCompacting([])).toBe(false);
	});

	it('shows for a compaction with no turn running, and not for a lost view', () => {
		const idle = ended({ success: true });
		idle.view = { roots: [agent()], lost: false } as never;
		idle.events = [compaction(1, STARTED)];
		expect(streamStatus(idle)?.label).toBe('Compacting...');
		const lost = running([]);
		lost.view = { roots: [agent()], lost: true } as never;
		lost.events = [compaction(1, STARTED)];
		expect(streamStatus(lost)?.label).toBe('Not responding');
	});

	it('draws the words in the status region', () => {
		const s = running([]);
		s.events = [compaction(1, STARTED)];
		render(StreamStatus, { s });
		expect(screen.getByTestId('stream-status').textContent).toContain('Compacting...');
		expect(screen.getByTestId('stream-status').getAttribute('data-kind')).toBe('compacting');
	});

	const by = (e: LabEvent, id: string) => {
		(e as unknown as { event: { agent_event: Record<string, unknown> } }).event = { agent_event: { agent_id: id, ...((e.event as { agent_event?: object } | null)?.agent_event ?? {}) } };
		return e;
	};
	const roots = (...ids: string[]) => ids.map((id) => agent({ id }));

	it('a sub-agent compaction does not make the main stream say Compacting, and its tab does', () => {
		const s = running([], roots('main'));
		s.events = [by(compaction(1, STARTED), 'sub')];
		expect(streamStatus(s)?.label).toBe('Working...');
		expect(streamStatus(s, 'sub')?.label).toBe('Compacting...');
		expect(streamStatus(s, 'other')?.label).toBe('Working...');
	});

	it("a sub-agent's turn or end does not end the main compaction, and the main agent's does", () => {
		const s = running([], roots('main'));
		s.events = [by(compaction(1, STARTED), 'main'), by(plain(2, 'turn_completed'), 'sub'), by(plain(3, 'agent_finished'), 'sub')];
		expect(streamStatus(s)?.label).toBe('Compacting...');
		s.events = [...s.events, by(plain(4, 'turn_completed'), 'main')];
		expect(streamStatus(s)?.label).toBe('Working...');
	});

	it('is not Compacting once the session is no longer live, whatever the events say', () => {
		const s = ended({ success: true });
		s.view = null;
		s.session = { ...s.session, status: 'idle' } as Session;
		s.events = [compaction(1, STARTED)];
		expect(streamStatus(s)).toBeNull();
	});

	it("takes the server's compacting flag for a manual compaction with no events", () => {
		const s = ended({ success: true });
		s.view = { roots: [agent()], lost: false } as never;
		s.session = { ...s.session, compacting: true } as Session;
		s.events = [];
		expect(streamStatus(s)?.label).toBe('Compacting...');
	});
});

describe('state_changed idle clears Working... (IMM-3137)', () => {
	const e = (seq: number, kind: string, state = '', agent_id = 'a') =>
		({ seq, kind, received_at: '2026-01-01T00:00:00Z', event: { agent_event: { agent_id, ...(state ? { state_changed: { state } } : {}) } } }) as unknown as LabEvent;
	const turn = [e(1, 'prompt_consumed'), e(2, 'turn_started'), e(3, 'state_changed', 'AGENT_STATE_WORKING'), e(4, 'message'), e(5, 'turn_completed')];

	it('shows Working... mid-turn, then nothing once idle arrives even though the message is not yet completed', () => {
		const s = running();
		s.events = turn.slice(0, 4);
		expect(streamStatus(s)?.label).toBe('Working...');
		s.events = [...turn, e(6, 'state_changed', 'AGENT_STATE_IDLE')];
		expect(streamStatus(s)).toBeNull();
	});

	it('is not re-armed by late events of the finished turn', () => {
		const s = running();
		s.events = [...turn, e(6, 'state_changed', 'AGENT_STATE_IDLE'), e(7, 'message'), e(8, 'tool_finished'), e(9, 'usage')];
		expect(streamStatus(s)).toBeNull();
	});

	it('clears on every terminal state, and a new turn brings Working... back', () => {
		for (const state of ['AGENT_STATE_STOPPED', 'AGENT_STATE_FAILED', 'AGENT_STATE_LOST']) {
			const s = running();
			s.events = [...turn, e(6, 'state_changed', state)];
			expect(streamStatus(s)).toBeNull();
		}
		const s = running();
		s.events = [...turn, e(6, 'state_changed', 'AGENT_STATE_IDLE'), e(7, 'prompt_consumed'), e(8, 'turn_started')];
		expect(streamStatus(s)?.label).toBe('Working...');
	});

	it('ignores a sub-agent going idle while the root works', () => {
		const s = running();
		s.events = [e(1, 'turn_started'), e(2, 'state_changed', 'AGENT_STATE_IDLE', 'sub')];
		expect(streamStatus(s)?.label).toBe('Working...');
	});
});
