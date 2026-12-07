import { describe, expect, it } from 'vitest';
import type { Session } from '$lib/api';
import type { SessionMessage } from '$lib/api';
import { compactable, composerPlaceholder, reopenable, composerState, contextPercent, mcpServersLabel, sessionImage, live, newConv, resumable, runningAgents, statusLabel, stoppable, takesMessages, time } from './sessionState';

function conv(status: string): Session {
	return { id: 'c1', title: 't', status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}

describe('sessionState', () => {
	it('is live with a view, or running before the harness launched', () => {
		const s = newConv(conv('idle'));
		expect(live(s)).toBe(false);
		s.view = {} as never;
		expect(live(s)).toBe(true);
		s.view = null;
		s.session = conv('running');
		expect(live(s)).toBe(true);
		s.gone = true;
		expect(live(s)).toBe(false);
		expect(live(null)).toBe(false);
	});

	it('treats a queued session (waiting for a provider slot, IMM-2413) as live, not resumable, and labels it Queued', () => {
		const q = newConv(conv('queued'));
		expect(live(q)).toBe(true);
		expect(takesMessages(q)).toBe(true);
		expect(resumable(q)).toBe(false);
		expect(statusLabel('queued')).toBe('Queued');
		for (const st of ['running', 'idle', 'stopped', 'failed', 'interrupted']) expect(statusLabel(st)).toBe(st);
	});

	it('takes messages when live, resumes when idle or interrupted, not when stopped or failed', () => {
		expect(takesMessages(newConv(conv('running')))).toBe(true);
		for (const st of ['idle', 'interrupted']) expect(resumable(newConv(conv(st)))).toBe(true);
		for (const st of ['stopped', 'failed']) expect(resumable(newConv(conv(st)))).toBe(false);
		expect(resumable(newConv(conv('running')))).toBe(false);
		const gone = newConv(conv('idle'));
		gone.gone = true;
		expect(resumable(gone)).toBe(false);
		expect(resumable(null)).toBe(false);
	});

	it('is compactable only when the harness is up and idle with nothing waiting (IMM-2455)', () => {
		const done = { completed_at: '2026-01-01T00:00:01Z', queued: false } as SessionMessage;
		const s = newConv(conv('idle'));
		s.view = {} as never;
		s.messages = [done];
		expect(compactable(s)).toBe(true);
		s.messages = [done, { completed_at: null, queued: false } as SessionMessage];
		expect(compactable(s)).toBe(false);
		s.messages = [done, { completed_at: null, queued: true } as SessionMessage];
		expect(compactable(s)).toBe(false);
		s.messages = [done];
		s.session = { ...conv('idle'), compacting: true };
		expect(compactable(s)).toBe(false);
		s.session = conv('running');
		s.view = null;
		expect(compactable(s)).toBe(false);
		expect(compactable(null)).toBe(false);
	});

	it('shows an unparseable time as it came', () => {
		expect(time('nope')).toBe('nope');
	});
});

describe('sessionImage (IMM-2484)', () => {
	const STOCK = '00000000-0000-4000-8000-000000000001';
	const ref = `192.168.77.10:30500/huddle-go-harness-coding@sha256:${'e'.repeat(64)}`;
	const named = (id: string) => (id === 'img-coding' ? { name: 'coding' } : id === STOCK ? { name: 'Stock harness' } : undefined);

	it('names an image the project still allows', () => {
		expect(sessionImage({ image_id: 'img-coding', image_reference: ref }, named)).toEqual({ name: 'coding', stock: false, reference: ref, short: `huddle-go-harness-coding@${'e'.repeat(12)}` });
	});
	it('falls back to the short reference once the image is no longer allowed', () => {
		expect(sessionImage({ image_id: 'img-gone', image_reference: ref }, named).name).toBe(`huddle-go-harness-coding@${'e'.repeat(12)}`);
	});
	it('says so when there is neither a name nor a reference', () => {
		expect(sessionImage({ image_id: 'img-gone' }, named).name).toBe('an image no longer allowed');
	});
	it('marks the stock image, named or not, and a session with no image', () => {
		expect(sessionImage({ image_id: STOCK, image_reference: 'r/huddle-go-harness-claude:x' }, named)).toMatchObject({ name: 'Stock harness', stock: true });
		expect(sessionImage({ image_id: STOCK }, () => undefined)).toMatchObject({ name: 'Stock', stock: true });
		expect(sessionImage({}, named)).toEqual({ name: 'Stock', stock: true, reference: '', short: '' });
	});
});

describe('runningAgents (IMM-2490)', () => {
	const a = (state: string, children: { state: string; children: never[] }[] = []) => ({ state, children: children as never[] });
	const v = (roots: ReturnType<typeof a>[], lost = false) => ({ lost, roots });

	it('counts the root and every sub-agent starting, working or waiting, at any depth', () => {
		const tree = [a('WORKING', [a('IDLE', [a('AWAITING_PERMISSION'), a('STARTING')] as never), a('STOPPED'), a('FAILED'), a('LOST'), a('AGENT_STATE_WORKING')] as never)];
		expect(runningAgents(v(tree))).toBe(4);
	});

	it('counts each running state, and none of the others', () => {
		for (const st of ['STARTING', 'WORKING', 'AWAITING_PERMISSION']) expect(runningAgents(v([a(st)]))).toBe(1);
		for (const st of ['IDLE', 'STOPPED', 'FAILED', 'LOST', '']) expect(runningAgents(v([a(st)]))).toBe(0);
	});

	it('is 0 with no tree, and 0 for a lost one whatever its agents last said', () => {
		expect(runningAgents(undefined)).toBe(0);
		expect(runningAgents(null)).toBe(0);
		expect(runningAgents(v([]))).toBe(0);
		expect(runningAgents(v([a('WORKING', [a('WORKING')] as never)], true))).toBe(0);
		expect(runningAgents(v([a('WORKING', [a('WORKING')] as never)], false))).toBe(2);
	});
});

describe('composerState and composerPlaceholder (IMM-2490)', () => {
	const at = (status: string, view: unknown = null, gone = false) => {
		const s = newConv(conv(status));
		s.view = view as never;
		s.gone = gone;
		return s;
	};

	it('says Ended for a session that takes no more messages', () => {
		for (const st of ['stopped', 'failed']) expect(composerState(at(st))).toBe('Ended');
		expect(composerState(at('idle', null, true))).toBe('Ended');
		expect(composerPlaceholder(at('stopped'))).toBeUndefined();
	});

	it('says Queued while the next turn waits for a slot, unless it is being stopped', () => {
		expect(composerState(at('queued', {}))).toBe('Queued');
		expect(composerState(at('queued', {}), true)).toBeNull();
		expect(composerState(at('running', {}))).toBeNull();
	});

	it('says Starting until the harness first connects, unless it is being stopped (IMM-2722)', () => {
		const s = at('running', {});
		s.session = { ...s.session, starting: true } as never;
		expect(composerState(s)).toBe('Starting');
		expect(composerState(s, true)).toBeNull();
		s.session = { ...s.session, starting: false } as never;
		expect(composerState(s)).toBeNull();
	});

	it('has no word for a dormant session: the placeholder says a message resumes it', () => {
		for (const st of ['idle', 'interrupted']) {
			expect(composerState(at(st))).toBeNull();
			expect(composerPlaceholder(at(st))).toBe('Message to resume');
		}
		expect(composerPlaceholder(at('idle', {}))).toBeUndefined();
	});
});

describe('contextPercent (IMM-2490)', () => {
	it('rounds the fill to a whole percentage, and has none without a window', () => {
		expect(contextPercent(41000, 200000)).toBe(21);
		expect(contextPercent(150000, 200000)).toBe(75);
		expect(contextPercent(0, 200000)).toBe(0);
		expect(contextPercent(10, 0)).toBeNull();
	});
});

describe('stoppable (shared by the History tab and the Sessions dashboard)', () => {
	it('is true for a running or queued session, whatever else holds', () => {
		expect(stoppable('running', false)).toBe(true);
		expect(stoppable('queued', false)).toBe(true);
	});

	it('is true for an idle session only when it is the open one with its harness up', () => {
		expect(stoppable('idle', true)).toBe(true);
		expect(stoppable('idle', false)).toBe(false);
	});

	it('is false for an ended session even when it is the open, live-looking one', () => {
		for (const status of ['stopped', 'failed', 'interrupted']) {
			expect(stoppable(status, true), status).toBe(false);
			expect(stoppable(status, false), status).toBe(false);
		}
	});
});

describe('mcpServersLabel (IMM-2678)', () => {
	it('names each server and says what is wrong with one that needs attention', () => {
		expect(mcpServersLabel(undefined)).toBe('');
		expect(mcpServersLabel([])).toBe('');
		expect(
			mcpServersLabel([
				{ name: 'a', status: 'connected' },
				{ name: 'b', status: 'needs_auth' },
				{ name: 'c', status: 'error' },
				{ name: 'd', status: 'unavailable' },
				{ name: 'e', status: 'unknown' }
			])
		).toBe('a, b (needs reconnecting in project settings), c (its last call failed), d (turned off or removed since this session started), e');
	});

	it('offers Resume for a stopped session, but not a finished sub-agent (IMM-3108)', () => {
		const stopped = newConv(conv('stopped'));
		expect(reopenable(stopped)).toBe(true);
		const child = newConv({ ...conv('stopped'), single_reply: true, parent_session_id: 'p1' } as never);
		expect(reopenable(child)).toBe(false);
	});
});
