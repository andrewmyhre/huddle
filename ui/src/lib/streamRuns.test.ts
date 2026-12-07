import { describe, expect, it } from 'vitest';
import { sessionStream } from '$lib/agentEvent';
import { foldToolCalls } from '$lib/foldToolCalls';
import { groupRuns, runText } from './streamRuns';
import type { LabEvent } from '$lib/api';

const ev = (seq: number, kind: string, body: Record<string, unknown>): LabEvent =>
	({ seq, kind, received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { agent_event: { agent_id: 'a', [kind]: body } } }) as unknown as LabEvent;
const start = (seq: number, id: string) => ev(seq, 'tool_started', { tool_call_id: id, name: 'Bash', input_summary: '{"command":"ls"}' });
const finish = (seq: number, id: string) => ev(seq, 'tool_finished', { tool_call_id: id, status: 'SUCCEEDED' });
const thought = (seq: number) => ev(seq, 'thought', { text: `t${seq}` });
const say = (seq: number) => ev(seq, 'message', { text: `m${seq}` });
const entries = (events: LabEvent[]) =>
	foldToolCalls(sessionStream([], events, false), { requests: new Map(), calls: new Map() });

describe('groupRuns (IMM-3105)', () => {
	it('folds consecutive tool calls between messages into one run with a tool count', () => {
		const segs = groupRuns(entries([say(1), start(2, 'a'), finish(3, 'a'), start(4, 'b'), finish(5, 'b'), say(6)]));
		expect(segs.map((s) => s.type)).toEqual(['row', 'run', 'row']);
		const run = segs[1];
		if (run.type !== 'run') throw new Error('run');
		expect(run.tools).toBe(2);
		expect(run.running).toBe(false);
		expect(runText(run.tools)).toBe('2 tools');
	});

	it('never folds thoughts: a run of thoughts does not exist', () => {
		expect(groupRuns(entries([thought(1), thought(2), thought(3)])).map((s) => s.type)).toEqual(['row', 'row', 'row']);
	});

	it('a thought splits a run, as a message does', () => {
		const segs = groupRuns(entries([start(1, 'a'), start(2, 'b'), thought(3), start(4, 'c'), start(5, 'd')]));
		expect(segs.map((s) => s.type)).toEqual(['run', 'row', 'run']);
		expect(segs.map((s) => (s.type === 'run' ? s.tools : 0))).toEqual([2, 0, 2]);
		const mid = segs[1];
		expect(mid.type === 'row' && mid.x.kind).toBe('thought');
	});

	it('leaves a lone call alone, even beside a thought, and marks a running call', () => {
		expect(groupRuns(entries([start(1, 'a'), thought(2)])).map((s) => s.type)).toEqual(['row', 'row']);
		const segs = groupRuns(entries([start(1, 'a'), start(2, 'b')]));
		expect(segs[0].type === 'run' && segs[0].running).toBe(true);
	});

	it('does not fold a pending permission, a question or a notice', () => {
		const segs = groupRuns(
			entries([
				start(1, 'x'),
				finish(2, 'x'),
				start(3, 'y'),
				finish(4, 'y'),
				ev(5, 'question_asked', { request_id: 'q', questions: [] }),
				start(6, 'b'),
				ev(7, 'permission_requested', { request_id: 'r', tool_call_id: 'b', tool_name: 'Bash' }),
				start(8, 'c'),
				start(9, 'd')
			])
		);
		expect(segs.map((s) => s.type)).toEqual(['run', 'row', 'row', 'run']);
	});

	it('keeps the key of a run as it grows', () => {
		const a = groupRuns(entries([start(1, 'a'), start(2, 'b')]))[0];
		const b = groupRuns(entries([start(1, 'a'), start(2, 'b'), start(3, 'c')]))[0];
		expect(a.type === 'run' && b.type === 'run' && a.key === b.key).toBe(true);
	});
});
