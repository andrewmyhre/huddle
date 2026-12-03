import { describe, expect, it } from 'vitest';
import { sessionStream } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';
import { foldToolCalls } from '$lib/foldToolCalls';
import { visibleEntries } from '$lib/displayFilter';

const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;

const requested = (seq: number, call = 'c1', req = 'r1') =>
	ev(seq, 'permission_requested', { request_id: req, tool_call_id: call, tool_name: 'Bash', input_json: '{"command":"git status"}' });
const resolved = (seq: number, outcome = 'PERMISSION_OUTCOME_ALLOWED', req = 'r1', extra: Record<string, unknown> = {}) =>
	ev(seq, 'permission_resolved', { request_id: req, outcome, answered_by: 'PERMISSION_ANSWERER_PERSON', ...extra });
const started = (seq: number, call = 'c1') => ev(seq, 'tool_started', { tool_call_id: call, name: 'Bash', input_summary: 'cd ~/src &&\n git status' });
const finished = (seq: number, call = 'c1', status = 'TOOL_STATUS_SUCCEEDED', error = '') => ev(seq, 'tool_finished', { tool_call_id: call, status, error });

const stream = (events: LabEvent[]) => sessionStream([], events, false);

describe('foldToolCalls (IMM-2571)', () => {
	const full = () => stream([requested(1), started(2), resolved(3), finished(4)]);

	it('folds request, decision, start and result into one row', () => {
		const out = foldToolCalls(full());
		expect(out).toHaveLength(1);
		const f = out[0].fold!;
		expect(f.name).toBe('Bash');
		expect(f.decision).toBe('allowed');
		expect(f.summary).toBe('cd ~/src && git status');
		expect(f.failed).toBe(false);
		expect(out[0].detail).toBe('Bash · allowed · cd ~/src && git status');
		// Expanding shows every old row, in stream order.
		expect(f.parts.map((p) => p.kind)).toEqual(['permission_requested', 'tool_started', 'permission_resolved', 'tool_finished']);
	});

	it('folds a tool and the prompt it waits on into one pending row that keeps the prompt as a part (IMM-2681)', () => {
		const out = foldToolCalls(stream([requested(1), started(2)]));
		expect(out).toHaveLength(1);
		expect(out[0].fold).toMatchObject({ state: 'pending', verb: 'Ran' });
		expect(out[0].fold!.parts.map((p) => p.kind)).toEqual(['permission_requested', 'tool_started']);
	});

	it('leaves a prompt with no tool start, as with Tool uses off, a card of its own (IMM-2681)', () => {
		const entries = stream([requested(1)]);
		expect(foldToolCalls(entries)).toEqual(entries);
	});

	it('does not fold a call with one answered prompt and one still waiting', () => {
		const out = foldToolCalls(stream([requested(1, 'c1', 'r1'), resolved(2, 'PERMISSION_OUTCOME_ALLOWED', 'r1'), requested(3, 'c1', 'r2')]));
		expect(out.map((x) => x.kind)).toEqual(['permission_requested', 'permission_resolved', 'permission_requested']);
	});

	it('leaves a lone tool result alone', () => {
		const out = foldToolCalls(stream([finished(1)]));
		expect(out.map((x) => x.kind)).toEqual(['tool_finished']);
	});

	it('folds a call whose tool is still running into a running row (IMM-2681)', () => {
		const out = foldToolCalls(stream([requested(1), started(2), resolved(3)]));
		expect(out).toHaveLength(1);
		expect(out[0].fold).toMatchObject({ state: 'running', decision: 'allowed' });
		expect(foldToolCalls(stream([started(1)]))[0].fold?.state).toBe('running');
	});

	it('folds a denied call that never started, and marks it failed', () => {
		const out = foldToolCalls(stream([requested(1), resolved(2, 'PERMISSION_OUTCOME_DENIED')]));
		expect(out).toHaveLength(1);
		expect(out[0].fold).toMatchObject({ decision: 'denied', failed: true, state: 'denied', verb: 'Ran', summary: 'git status' });
	});

	it('says timed out for a prompt the timeout denied', () => {
		const out = foldToolCalls(stream([requested(1), resolved(2, 'PERMISSION_OUTCOME_DENIED', 'r1', { answered_by: 'PERMISSION_ANSWERER_TIMEOUT' })]));
		expect(out[0].fold!.decision).toBe('timed out');
	});

	it('folds a call that needed no prompt, with no decision', () => {
		const out = foldToolCalls(stream([started(1), finished(2, 'c1', 'TOOL_STATUS_ERRORED', 'exit 2')]));
		expect(out).toHaveLength(1);
		expect(out[0].fold).toMatchObject({ decision: '', failed: true, state: 'failed', error: 'exit 2' });
	});

	it('keeps other entries and other calls in place', () => {
		const out = foldToolCalls(stream([ev(1, 'message', { text: 'hi' }), started(2, 'c1'), requested(3, 'c2', 'r2'), finished(4, 'c1'), started(5, 'c2')]));
		// c1 folds at its first row; c2 is waiting, so its row is pending and holds its prompt.
		expect(out.map((x) => x.kind)).toEqual(['message', 'tool_call', 'tool_call']);
		expect(out.map((x) => x.fold?.state)).toEqual([undefined, 'done', 'pending']);
	});

	it('always folds: a settled call is one row and there is no option to turn it off (IMM-2592)', () => {
		const out = foldToolCalls(full());
		expect(out).toHaveLength(1);
		expect(out[0].kind).toBe('tool_call');
	});

	it('with Tool uses off nothing of a settled call is left to fold: the call is hidden whole (IMM-2592)', () => {
		const shown = visibleEntries(full(), { messages: true, thoughts: true, tool_uses: false, hooks: true, timestamps: false });
		expect(shown).toEqual([]);
		expect(foldToolCalls(shown)).toEqual([]);
	});

	it('with Tool uses off, a held prompt stays whole and unfolded beside its hidden siblings', () => {
		const entries = stream([requested(1, 'c1', 'r1'), started(2, 'c1'), resolved(3, 'PERMISSION_OUTCOME_ALLOWED', 'r1'), requested(4, 'c1', 'r2')]);
		const shown = visibleEntries(entries, { messages: true, thoughts: true, tool_uses: false, hooks: true, timestamps: false }, new Set(['r2']));
		expect(shown.map((x) => x.kind)).toEqual(['permission_requested']);
		const out = foldToolCalls(shown);
		expect(out).toHaveLength(1);
		expect(out[0].fold).toBeUndefined();
	});

	it('does not change its input', () => {
		const entries = full();
		const copy = [...entries];
		foldToolCalls(entries);
		expect(entries).toEqual(copy);
	});
});
