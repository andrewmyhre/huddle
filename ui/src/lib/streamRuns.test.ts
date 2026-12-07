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
	it('folds consecutive tools and thoughts between messages into one run with counts', () => {
		const segs = groupRuns(entries([say(1), start(2, 'a'), finish(3, 'a'), thought(4), start(5, 'b'), finish(6, 'b'), thought(7), say(8)]));
		expect(segs.map((s) => s.type)).toEqual(['row', 'run', 'row']);
		const run = segs[1];
		if (run.type !== 'run') throw new Error('run');
		expect(run.tools).toBe(2);
		expect(run.thoughts).toBe(2);
		expect(run.running).toBe(false);
		expect(runText(run.tools, run.thoughts)).toBe('2 tools, 2 thoughts');
	});

	it('leaves a lone row alone and marks a running call', () => {
		expect(groupRuns(entries([thought(1)])).map((s) => s.type)).toEqual(['row']);
		const segs = groupRuns(entries([start(1, 'a'), thought(2)]));
		expect(segs[0].type === 'run' && segs[0].running).toBe(true);
	});

	it('does not fold a pending permission, a question or a notice', () => {
		const segs = groupRuns(
			entries([
				thought(1),
				start(2, 'a'),
				finish(3, 'a'),
				ev(4, 'question_asked', { request_id: 'q', questions: [] }),
				start(5, 'b'),
				ev(6, 'permission_requested', { request_id: 'r', tool_call_id: 'b', tool_name: 'Bash' }),
				thought(7),
				thought(8)
			])
		);
		expect(segs.map((s) => s.type)).toEqual(['run', 'row', 'row', 'run']);
	});

	it('keeps the key of a run as it grows', () => {
		const a = groupRuns(entries([thought(1), thought(2)]))[0];
		const b = groupRuns(entries([thought(1), thought(2), start(3, 'a')]))[0];
		expect(a.type === 'run' && b.type === 'run' && a.key === b.key).toBe(true);
	});
});
