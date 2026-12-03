import { describe, expect, it } from 'vitest';
import type { LabAgent } from '$lib/api';
import { agentLabel, agentLook } from './agentLabel';

// IMM-2636: one test per label, then the precedence the labels depend on.

const tool = (id: string, name: string, lost = false) => ({ id, name, input_summary: '', lost });

function agent(over: Record<string, unknown> = {}): LabAgent {
	return {
		id: 'a',
		name: 'a',
		state: 'WORKING',
		activity: '',
		tools: [],
		permission_requests: [],
		question_requests: [],
		children: [],
		...over
	} as unknown as LabAgent;
}

describe('agentLabel', () => {
	it('Thinking: a model call', () => {
		expect(agentLabel(agent({ activity: 'ACTIVITY_MODEL_CALL' }))).toBe('Thinking');
	});
	it('Running <tool>: the in-flight tool', () => {
		expect(agentLabel(agent({ activity: 'ACTIVITY_TOOL', tools: [tool('t1', 'Bash')] }))).toBe('Running Bash');
	});
	it('Waiting on <sub-agent>: an Agent call, named by the child it spawned', () => {
		const child = agent({ id: 'k', name: 'code-reviewer', parent_tool_call_id: 't1' });
		expect(agentLabel(agent({ activity: 'ACTIVITY_TOOL', tools: [tool('t1', 'Agent')], children: [child] }))).toBe('Waiting on code-reviewer');
	});
	it('Waiting on <sub-agent>: a Task call, and two of them', () => {
		const kids = [agent({ id: 'k1', name: 'one', parent_tool_call_id: 't1' }), agent({ id: 'k2', name: 'two', parent_tool_call_id: 't2' })];
		expect(agentLabel(agent({ tools: [tool('t1', 'Task'), tool('t2', 'Agent')], children: kids }))).toBe('Waiting on one, two');
	});
	it('Waiting on a sub-agent: a dispatch_agent call, whose child is a session of its own (IMM-2655)', () => {
		expect(agentLabel(agent({ tools: [tool('t1', 'mcp__huddle__dispatch_agent')] }))).toBe('Waiting on a sub-agent');
	});
	it('Waiting on a sub-agent: the child has not been announced yet', () => {
		expect(agentLabel(agent({ tools: [tool('t1', 'Agent')] }))).toBe('Waiting on a sub-agent');
	});
	it('Waiting for you: a permission prompt, a question, or the state', () => {
		expect(agentLabel(agent({ state: 'AWAITING_PERMISSION' }))).toBe('Waiting for you');
		expect(agentLabel(agent({ permission_requests: [{}] }))).toBe('Waiting for you');
		expect(agentLabel(agent({ question_requests: [{}], tools: [tool('t1', 'Bash')] }))).toBe('Waiting for you');
	});
	it('Compacting and Retrying', () => {
		expect(agentLabel(agent({ activity: 'ACTIVITY_COMPACTING' }))).toBe('Compacting');
		expect(agentLabel(agent({ activity: 'ACTIVITY_RETRYING' }))).toBe('Retrying');
	});
	it('Working: nothing reported, so the UI does not guess', () => {
		expect(agentLabel(agent({ activity: 'ACTIVITY_UNSPECIFIED' }))).toBe('Working');
		expect(agentLabel(agent({ activity: '' }))).toBe('Working');
	});
	it('Idle, Finished and Failed, with or without the proto prefix', () => {
		expect(agentLabel(agent({ state: 'IDLE' }))).toBe('Idle');
		expect(agentLabel(agent({ state: 'AGENT_STATE_STOPPED' }))).toBe('Finished');
		expect(agentLabel(agent({ state: 'AGENT_STATE_FAILED' }))).toBe('Failed');
	});
	it('Lost and Starting have words too', () => {
		expect(agentLabel(agent({ state: 'LOST' }))).toBe('Lost');
		expect(agentLabel(agent({ state: 'STARTING' }))).toBe('Starting');
	});
	it('a lost tool is not in flight', () => {
		expect(agentLabel(agent({ tools: [tool('t1', 'Bash', true)] }))).toBe('Working');
	});
	it('never returns an enum name', () => {
		for (const state of ['STARTING', 'WORKING', 'IDLE', 'AWAITING_PERMISSION', 'STOPPED', 'FAILED', 'LOST']) {
			for (const activity of ['', 'ACTIVITY_UNSPECIFIED', 'ACTIVITY_MODEL_CALL', 'ACTIVITY_TOOL', 'ACTIVITY_RETRYING', 'ACTIVITY_COMPACTING']) {
				expect(agentLabel(agent({ state, activity }))).not.toMatch(/[A-Z]{2,}_|^[A-Z_]+$/);
			}
		}
	});
});

describe('agentLook tone follows the label (IMM-2636)', () => {
	const tone = (over: Record<string, unknown>) => agentLook(agent(over)).tone;
	it('Waiting for you is amber whatever the state, a held prompt on a WORKING agent included', () => {
		expect(tone({ state: 'AWAITING_PERMISSION' })).toBe('amber');
		expect(tone({ state: 'WORKING', permission_requests: [{}], tools: [{ id: 't', name: 'Bash', lost: false }] })).toBe('amber');
		expect(tone({ state: 'WORKING', question_requests: [{}] })).toBe('amber');
	});
	it('the other labels', () => {
		expect(tone({ activity: 'ACTIVITY_MODEL_CALL' })).toBe('green');
		expect(tone({ activity: 'ACTIVITY_RETRYING' })).toBe('amber');
		expect(tone({ state: 'FAILED' })).toBe('red');
		expect(tone({ state: 'LOST' })).toBe('red');
		expect(tone({ state: 'STARTING' })).toBe('blue');
		expect(tone({ state: 'IDLE' })).toBe('gray');
		expect(tone({ state: 'STOPPED' })).toBe('gray');
	});
	it('text is the label', () => {
		expect(agentLook(agent({ state: 'IDLE' })).text).toBe(agentLabel(agent({ state: 'IDLE' })));
	});
});

describe('an idle agent with working sub-agents (IMM-2636)', () => {
	const kid = (state: string, children: LabAgent[] = [], name = 'kid') => agent({ id: name, name, state, children });
	it('an idle main with a working grandchild reads working', () => {
		const main = agent({ state: 'IDLE', children: [kid('IDLE', [kid('WORKING', [], 'deep')], 'mid')] });
		expect(agentLook(main)).toEqual({ text: 'Waiting on mid', tone: 'green' });
	});
	it('a sub-agent waiting on a permission counts', () => {
		expect(agentLook(agent({ state: 'IDLE', children: [kid('AWAITING_PERMISSION')] })).text).toBe('Waiting on kid');
	});
	it('an unnamed child falls back to Working (sub-agents)', () => {
		const anon = agent({ id: '', name: '', state: 'WORKING' });
		expect(agentLook(agent({ state: 'IDLE', children: [anon] })).text).toBe('Working (sub-agents)');
	});
	it('an idle main with only finished, failed, lost or idle children reads Idle', () => {
		const main = agent({ state: 'IDLE', children: [kid('STOPPED'), kid('FAILED'), kid('LOST'), kid('IDLE')] });
		expect(agentLook(main)).toEqual({ text: 'Idle', tone: 'gray' });
	});
});
