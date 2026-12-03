import { describe, expect, it } from 'vitest';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import type { BackgroundTask } from '$lib/api';
import {
	endedWithoutStop,
	idleAfterFailedTurn,
	lastTurnFailedSuffix,
	failureReason,
	isListed,
	isOpen,
	selectedSessionID,
	selectedTab,
	sessionHref,
	sessionImage,
	sessionNote,
	sessionState,
	sessionTabHref,
	legacyFilesLink,
	sessionStateText,
	waitingOnBackground,
	backgroundWaitText,
	sortSessions,
	SESSION_STATE_GLYPHS,
	SESSION_STATE_LABELS,
	SESSION_STATES
} from './sessions';

const ID = '3f2b8c1e-9a4d-4e57-8b1c-0d6e5f7a8b9c';

describe('sessionState', () => {
	it('is needs input for a root agent waiting on a person (status running, state waiting)', () => {
		expect(sessionState(row({ status: 'running', state: 'waiting', waiting: true }))).toBe('needs-input');
	});

	it('is needs input when only a sub-agent waits (attention)', () => {
		expect(sessionState(row({ status: 'running', state: 'running', attention: true }))).toBe('needs-input');
		expect(sessionState(row({ status: 'idle', state: 'idle', attention: true }))).toBe('needs-input');
	});

	it('is not needs input when the harness is lost or a stop is under way, whatever is open', () => {
		expect(sessionState(row({ state: 'lost', attention: true }))).toBe('working');
		expect(sessionState(row({ state: 'stopping', attention: true, waiting: true }))).toBe('working');
	});

	it('is idle with unread only for an idle session whose unread flag is true', () => {
		expect(sessionState(row({ status: 'idle', state: 'idle', unread: true }))).toBe('unread');
		expect(sessionState(row({ status: 'idle', state: 'idle', unread: false }))).toBe('idle');
	});

	it('reads an absent unread flag as not unread (IMM-2505 is not built yet)', () => {
		const r = row({ status: 'idle', state: 'idle' });
		expect('unread' in r).toBe(false);
		expect(sessionState(r)).toBe('idle');
	});

	it('keeps a working session working however unread it is', () => {
		expect(sessionState(row({ status: 'running', state: 'running', unread: true }))).toBe('working');
	});

	it('counts running, queued, lost and stopping as working', () => {
		for (const state of ['running', 'queued', 'lost', 'stopping'] as const) {
			expect(sessionState(row({ state })), state).toBe('working');
		}
	});

	it('gives every state a text label, a glyph and a distinct place in the order', () => {
		expect(SESSION_STATES).toEqual(['needs-input', 'unread', 'working', 'starting', 'idle', 'interrupted', 'failed', 'stopped']);
		expect(new Set(SESSION_STATES.map((s) => SESSION_STATE_LABELS[s])).size).toBe(8);
		expect(new Set(SESSION_STATES.map((s) => SESSION_STATE_GLYPHS[s])).size).toBe(8);
		expect(SESSION_STATE_LABELS.stopped).toBe('Stopped');
		expect(SESSION_STATE_LABELS['needs-input']).toBe('Needs input');
		expect(SESSION_STATE_LABELS.unread).toBe('Idle, unread');
	});
});

describe('a stopped session (IMM-2947)', () => {
	it('is its own state, whatever its live fields say, and is not working', () => {
		expect(sessionState(row({ status: 'stopped', state: 'stopped' }))).toBe('stopped');
		expect(sessionState(row({ status: 'stopped', state: 'running' }))).toBe('stopped');
		expect(sessionStateText(row({ status: 'stopped', state: 'stopped' }))).toBe('Stopped');
		expect(sessionState(row({ status: 'running', state: 'running' }))).toBe('working');
	});
});

describe('waiting on background tasks (IMM-2926)', () => {
	const t = (kind: string) => ({ id: `t-${kind}`, kind, description: 'd', started_at: '2026-01-01T00:00:00Z' }) as BackgroundTask;
	const idle = (tasks: unknown[], over: Record<string, unknown> = {}) => row({ status: 'idle', state: 'idle', background_tasks: tasks, ...over } as never);

	it('is only for an idle or idle-unread session with a task live', () => {
		expect(waitingOnBackground(idle([t('shell')]))).toBe(true);
		expect(waitingOnBackground(idle([t('shell')], { unread: true }))).toBe(true);
		expect(waitingOnBackground(idle([]))).toBe(false);
		expect(waitingOnBackground(row({ status: 'idle', state: 'idle' }))).toBe(false);
		expect(waitingOnBackground(row({ background_tasks: [t('shell')] } as never))).toBe(false);
		expect(waitingOnBackground(row({ state: 'waiting', waiting: true, background_tasks: [t('shell')] } as never))).toBe(false);
		expect(waitingOnBackground(row({ status: 'failed', state: 'failed', background_tasks: [t('shell')] } as never))).toBe(false);
	});

	it('counts the tasks and names each kind present, in a fixed order', () => {
		expect(backgroundWaitText([t('shell')])).toBe('waiting on 1 background task (1 shell command)');
		expect(backgroundWaitText([t('monitor'), t('shell'), t('shell')])).toBe('waiting on 3 background tasks (2 shell commands, 1 monitor)');
		expect(backgroundWaitText([t('workflow'), t('agent'), t('other')])).toBe('waiting on 3 background tasks (1 background agent, 1 workflow, 1 other task)');
		expect(backgroundWaitText([t('agent'), t('agent')])).toBe('waiting on 2 background tasks (2 background agents)');
		// A kind a newer server adds reads as other.
		expect(backgroundWaitText([t('teleporter')])).toBe('waiting on 1 background task (1 other task)');
	});

	it('adds its words to the state text, after a failed last turn, and nothing for an idle session without tasks', () => {
		expect(sessionStateText(idle([t('shell')]))).toBe('Idle, waiting on 1 background task (1 shell command)');
		expect(sessionStateText(idle([t('shell')], { unread: true }))).toBe('Idle, unread, waiting on 1 background task (1 shell command)');
		expect(sessionStateText(idle([t('monitor')], { last_turn_failed: true }))).toBe('Idle, last turn failed, waiting on 1 background task (1 monitor)');
		expect(sessionStateText(idle([]))).toBe('Idle');
	});
});

describe('Starting (IMM-2722)', () => {
	it('shows a session whose harness has not connected as Starting, not Working', () => {
		expect(sessionState(row({ state: 'starting' }))).toBe('starting');
		expect(sessionStateText(row({ state: 'starting' }))).toBe('Starting');
		expect(sessionState(row({ state: 'running' }))).toBe('working');
	});

	it('does not mask a failure or a stop under way', () => {
		expect(sessionState(row({ state: 'failed', status: 'failed' }))).toBe('failed');
		expect(sessionState(row({ state: 'stopping' }))).toBe('working');
		expect(sessionState(row({ state: 'lost' }))).toBe('working');
	});
});

describe('sessionNote', () => {
	it('names the working states that are not simply working', () => {
		expect(sessionNote(row({ state: 'lost' }))).toBe('Not responding');
		expect(sessionNote(row({ state: 'stopping' }))).toBe('Stopping');
		expect(sessionNote(row({ state: 'queued' }))).toBe('Queued');
		expect(sessionNote(row({ state: 'running' }))).toBe('');
	});
});

describe('isOpen', () => {
	it('is true for running, queued and idle, false once ended', () => {
		for (const status of ['running', 'queued', 'idle'] as const) expect(isOpen(row({ status })), status).toBe(true);
		for (const status of ['failed', 'interrupted', 'stopped'] as const) expect(isOpen(row({ status })), status).toBe(false);
	});
});

describe('failed and interrupted sessions (IMM-2618)', () => {
	it('are their own states, whatever the live state says', () => {
		expect(sessionState(row({ status: 'failed', state: 'failed' }))).toBe('failed');
		expect(sessionState(row({ status: 'interrupted', state: 'interrupted' }))).toBe('interrupted');
		// A stale waiting flag cannot make a dead session ask for input.
		expect(sessionState(row({ status: 'failed', state: 'failed', attention: true }))).toBe('failed');
	});

	it('say "Failed: out of memory" when the harness pod was OOMKilled, else just "Failed"', () => {
		expect(sessionStateText(row({ status: 'failed', state: 'failed', detail: 'kube: harness pod failed: OOMKilled exit 137' }))).toBe('Failed: out of memory');
		expect(sessionStateText(row({ status: 'failed', state: 'failed', detail: 'harness stream ended mid-turn' }))).toBe('Failed');
		expect(sessionStateText(row({ status: 'failed', state: 'failed' }))).toBe('Failed');
		expect(sessionStateText(row({ status: 'interrupted', state: 'interrupted' }))).toBe('Interrupted');
		expect(sessionStateText(row({ state: 'lost' }))).toBe('Working, Not responding');
	});

	it('failureReason names only a reason it knows', () => {
		expect(failureReason('OOMKilled exit 137')).toBe('out of memory');
		expect(failureReason('container ran out of memory')).toBe('out of memory');
		expect(failureReason('boom')).toBe('');
		expect(failureReason(undefined)).toBe('');
	});

	it('are listed but not open; a stopped session is neither', () => {
		for (const status of ['failed', 'interrupted'] as const) {
			expect(isListed(row({ status })), status).toBe(true);
			expect(isOpen(row({ status })), status).toBe(false);
			expect(endedWithoutStop(row({ status })), status).toBe(true);
		}
		expect(isListed(row({ status: 'stopped' }))).toBe(false);
		expect(endedWithoutStop(row({ status: 'idle' }))).toBe(false);
	});

	it('sort after every open session, interrupted before failed', () => {
		const rows = [
			row({ id: 'f', status: 'failed', state: 'failed', updated_at: '2026-11-20T12:00:00Z' }),
			row({ id: 'i', status: 'interrupted', state: 'interrupted', updated_at: '2026-11-20T12:00:00Z' }),
			row({ id: 'idle', status: 'idle', state: 'idle', updated_at: '2026-11-20T08:00:00Z' })
		];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['idle', 'i', 'f']);
	});
});

describe('sortSessions', () => {
	it('orders needs input, then unread, then working, then idle', () => {
		const rows = [
			row({ id: 'idle', status: 'idle', state: 'idle' }),
			row({ id: 'work', status: 'running', state: 'running' }),
			row({ id: 'unread', status: 'idle', state: 'idle', unread: true }),
			row({ id: 'need', status: 'running', state: 'waiting', waiting: true })
		];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['need', 'unread', 'work', 'idle']);
	});

	it('orders each group by most recent activity first', () => {
		const rows = [
			row({ id: 'old', updated_at: '2026-11-20T09:00:00Z' }),
			row({ id: 'new', updated_at: '2026-11-20T11:00:00Z' }),
			row({ id: 'mid', updated_at: '2026-11-20T10:00:00Z' })
		];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['new', 'mid', 'old']);
	});

	it('compares the instants, not the text, so an offset does not sort wrong', () => {
		const rows = [
			row({ id: 'a', updated_at: '2026-11-20T10:00:00Z' }),
			row({ id: 'b', updated_at: '2026-11-20T12:30:00+02:00' })
		];
		// 12:30+02:00 is 10:30Z: later than a.
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['b', 'a']);
	});

	it('breaks a tie by id, so the order never flickers between polls', () => {
		const rows = [row({ id: 'b' }), row({ id: 'a' })];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['a', 'b']);
	});

	it('does not let a recent idle row outrank an older working one', () => {
		const rows = [
			row({ id: 'idle-new', status: 'idle', state: 'idle', updated_at: '2026-11-20T12:00:00Z' }),
			row({ id: 'work-old', updated_at: '2026-11-20T08:00:00Z' })
		];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['work-old', 'idle-new']);
	});

	it('drops stopped sessions and does not change its input', () => {
		const rows = [row({ id: 'x', status: 'stopped', state: 'stopped' }), row({ id: 'y' })];
		const copy = [...rows];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['y']);
		expect(rows).toEqual(copy);
	});

	it('treats an unreadable time as the oldest', () => {
		const rows = [row({ id: 'bad', updated_at: 'garbage' }), row({ id: 'ok' })];
		expect(sortSessions(rows).map((r) => r.id)).toEqual(['ok', 'bad']);
	});
});

describe('sessionImage', () => {
	it('is the image name when the listing carries one, else empty', () => {
		expect(sessionImage(row({ image_name: ' coding ' }))).toBe('coding');
		expect(sessionImage(row())).toBe('');
	});
});

describe('the selection in the URL', () => {
	it('reads a uuid from ?session= and nothing else', () => {
		expect(selectedSessionID(new URLSearchParams(`session=${ID}`))).toBe(ID);
		expect(selectedSessionID(new URLSearchParams('session=not-a-uuid'))).toBe('');
		expect(selectedSessionID(new URLSearchParams(''))).toBe('');
	});

	it('writes /?session=<id>, or / for none, and the two round trip', () => {
		expect(sessionHref(ID)).toBe(`/?session=${ID}`);
		expect(sessionHref('')).toBe('/');
		expect(selectedSessionID(new URL(sessionHref(ID), 'https://x.test').searchParams)).toBe(ID);
	});
});

describe('the open tab in the URL (IMM-2607, IMM-2779)', () => {
	it('reads participants, and anything else is chat: files is no session tab', () => {
		expect(selectedTab(new URLSearchParams('tab=participants'))).toBe('participants');
		expect(selectedTab(new URLSearchParams('tab=files'))).toBe('chat');
		expect(selectedTab(new URLSearchParams('tab=nonsense'))).toBe('chat');
		expect(selectedTab(new URLSearchParams(''))).toBe('chat');
	});

	it('writes each tab and round trips it', () => {
		expect(sessionTabHref(ID, 'chat')).toBe(`/?session=${ID}`);
		expect(sessionTabHref(ID, 'participants')).toBe(`/?session=${ID}&tab=participants`);
		for (const t of ['chat', 'participants'] as const) {
			expect(selectedTab(new URL(sessionTabHref(ID, t), 'https://x.test').searchParams)).toBe(t);
		}
		// No session, no tab.
		expect(sessionTabHref('', 'participants')).toBe('/');
	});
});

describe('an old session Files URL (IMM-2779)', () => {
	const q = (s: string) => new URLSearchParams(s);
	it('names its folder and file, the file as a path from the root', () => {
		expect(legacyFilesLink(q(`session=${ID}&tab=files`))).toEqual({ path: '', file: '' });
		expect(legacyFilesLink(q(`session=${ID}&tab=files&path=docs%2Fa%20b`))).toEqual({ path: 'docs/a b', file: '' });
		expect(legacyFilesLink(q(`session=${ID}&tab=files&path=docs&file=n.md`))).toEqual({ path: 'docs', file: 'docs/n.md' });
		expect(legacyFilesLink(q(`session=${ID}&tab=files&file=n.md`))).toEqual({ path: '', file: 'n.md' });
	});

	it('is no such URL without the files tab or without a session id', () => {
		expect(legacyFilesLink(q(`session=${ID}`))).toBeNull();
		expect(legacyFilesLink(q(`session=${ID}&tab=participants&path=docs`))).toBeNull();
		expect(legacyFilesLink(q('tab=files&path=docs'))).toBeNull();
		expect(legacyFilesLink(q('session=nope&tab=files'))).toBeNull();
	});
});

describe('an idle session whose last turn failed (IMM-2867)', () => {
	it('reads "Idle, last turn failed", and "Idle, unread, last turn failed" when unread', () => {
		expect(sessionStateText(row({ status: 'idle', state: 'idle', last_turn_failed: true }))).toBe('Idle, last turn failed');
		expect(sessionStateText(row({ status: 'idle', state: 'idle', unread: true, last_turn_failed: true }))).toBe('Idle, unread, last turn failed');
	});

	it('keeps an idle session whose last turn did not fail reading Idle', () => {
		expect(sessionStateText(row({ status: 'idle', state: 'idle' }))).toBe('Idle');
		expect(sessionStateText(row({ status: 'idle', state: 'idle', last_turn_failed: false }))).toBe('Idle');
	});

	it('keeps a failed session reading Failed, whatever the flag says', () => {
		expect(sessionStateText(row({ status: 'failed', state: 'failed', last_turn_failed: true }))).toBe('Failed');
		expect(sessionStateText(row({ status: 'failed', state: 'failed', last_turn_failed: true, detail: 'OOMKilled' }))).toBe('Failed: out of memory');
	});

	it('does not touch a working, needs-input or interrupted session', () => {
		expect(sessionStateText(row({ status: 'running', state: 'running', last_turn_failed: true }))).toBe('Working');
		expect(sessionStateText(row({ status: 'idle', state: 'waiting', waiting: true, last_turn_failed: true }))).toBe('Needs input');
		expect(sessionStateText(row({ status: 'interrupted', state: 'interrupted', last_turn_failed: true }))).toBe('Interrupted');
	});

	it('leaves the state itself alone: it is still idle, so sorting and glyphs do not change', () => {
		const r = row({ status: 'idle', state: 'idle', last_turn_failed: true });
		expect(sessionState(r)).toBe('idle');
		expect(idleAfterFailedTurn(r)).toBe(true);
		expect(idleAfterFailedTurn(row({ status: 'idle', state: 'idle' }))).toBe(false);
	});
});

describe('lastTurnFailedSuffix (IMM-2867)', () => {
	it('is the suffix for an idle status with the flag, and nothing otherwise', () => {
		expect(lastTurnFailedSuffix({ status: 'idle', last_turn_failed: true })).toBe(', last turn failed');
		expect(lastTurnFailedSuffix({ status: 'idle' })).toBe('');
		expect(lastTurnFailedSuffix({ status: 'idle', last_turn_failed: false })).toBe('');
		for (const status of ['failed', 'interrupted', 'running', 'stopped']) expect(lastTurnFailedSuffix({ status, last_turn_failed: true }), status).toBe('');
	});
});
