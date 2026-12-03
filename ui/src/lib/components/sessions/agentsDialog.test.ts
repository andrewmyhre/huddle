import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { ApiError, dismissSessionAgent, type Session, type LabAgent } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { dismissable, newConv, runningAgents, shownAgents } from './sessionState';
import AgentsDialog from './AgentsDialog.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, dismissSessionAgent: vi.fn() };
});

afterEach(cleanup);

// IMM-2625: the Agents dialog lists only agents that are not stopped, a failed one with Dismiss.

function agent(id: string, state: string, children: LabAgent[] = [], model = ''): LabAgent {
	return { id, name: id, state, model, activity: '', error: '', provider_error: '', children } as unknown as LabAgent;
}

/** main > [stopped parent > [running child], failed, stopped leaf]. */
function tree(): LabAgent[] {
	return [
		agent('main', 'IDLE', [
			agent('stopped-parent', 'STOPPED', [agent('running-child', 'WORKING', [], 'claude-haiku-4-5')]),
			agent('failed-one', 'FAILED'),
			agent('stopped-leaf', 'STOPPED')
		])
	];
}

function dialog(roots = tree()) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv({ id: 'c1', title: 'c1', status: 'running', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session);
	ctrl.session.view = { roots, lost: false } as never;
	render(AgentsDialog, { open: true, s: ctrl.session, ctrl });
	return ctrl;
}

const listed = () => [...document.querySelectorAll('[data-agent-id]')].map((e) => e.getAttribute('data-agent-id'));

describe('shownAgents', () => {
	it('hides a stopped leaf and never the main agent', () => {
		const shown = shownAgents([agent('main', 'STOPPED', [agent('leaf', 'STOPPED'), agent('idle', 'IDLE')])]);
		expect(shown.map((a) => a.id)).toEqual(['main']);
		expect(shown[0].children.map((a) => a.id)).toEqual(['idle']);
	});

	it('attaches a running child of a stopped parent to the nearest agent that is shown', () => {
		const shown = shownAgents(tree());
		expect(shown[0].children.map((a) => a.id)).toEqual(['running-child', 'failed-one']);
		// A shown ancestor below a stopped one keeps the child under itself, not under main.
		const deep = shownAgents([agent('main', 'IDLE', [agent('a', 'WORKING', [agent('b', 'STOPPED', [agent('c', 'WORKING')])])])]);
		expect(deep[0].children[0].children.map((x) => x.id)).toEqual(['c']);
	});

	it('does not change what it is given', () => {
		const t = tree();
		shownAgents(t);
		expect(t[0].children).toHaveLength(3);
	});

	it('takes the prefixed state names too', () => {
		expect(shownAgents([agent('main', 'IDLE', [agent('x', 'AGENT_STATE_STOPPED')])])[0].children).toEqual([]);
	});
});

describe('a dispatched sub-agent (IMM-2899)', () => {
	it('is never dismissable: it is a session of its own and the parent\'s harness has no agent of that id', () => {
		const kid = { ...agent('kid', 'FAILED'), session_id: 'kid' } as unknown as LabAgent;
		expect(dismissable(kid)).toBe(false);
		expect(dismissable(agent('kid', 'FAILED'))).toBe(true);
	});

	it('shows no Dismiss button in the Agents dialog, while an in-process failed agent keeps it', () => {
		const kid = { ...agent('kid', 'FAILED'), session_id: 'kid' } as unknown as LabAgent;
		dialog([agent('main', 'IDLE', [kid, agent('inproc', 'FAILED')])]);
		expect(screen.queryByRole('button', { name: /Dismiss kid/ })).toBeNull();
		expect(screen.getByRole('button', { name: /Dismiss inproc/ })).toBeTruthy();
	});
});

describe('dismissable', () => {
	it('is true for a failed agent with only finished agents below it, and false otherwise', () => {
		expect(dismissable(agent('f', 'FAILED'))).toBe(true);
		expect(dismissable(agent('f', 'FAILED', [agent('s', 'STOPPED'), agent('g', 'FAILED')]))).toBe(true);
		expect(dismissable(agent('f', 'FAILED', [agent('w', 'WORKING')]))).toBe(false);
		expect(dismissable(agent('f', 'FAILED', [agent('i', 'IDLE')]))).toBe(false);
		expect(dismissable(agent('f', 'FAILED', [agent('s', 'STOPPED', [agent('w', 'WORKING')])]))).toBe(false);
		for (const st of ['STOPPED', 'WORKING', 'IDLE', 'LOST']) expect(dismissable(agent('x', st))).toBe(false);
	});
});

describe('the Agents dialog', () => {
	it('lists the main agent, a running child of a stopped parent and a failed agent, not the stopped ones', () => {
		dialog();
		expect(listed()).toEqual(['main', 'running-child', 'failed-one']);
		expect(screen.getByText('claude-haiku-4-5')).toBeTruthy();
	});

	it('omits the model of an agent whose model is unknown, and shows the others', () => {
		dialog([agent('main', 'IDLE', [agent('unknown', 'WORKING'), agent('known', 'WORKING', [], 'claude-sonnet-5-5')], 'claude-opus-5-5')]);
		expect(document.querySelectorAll('.model')).toHaveLength(2);
		expect(within(document.querySelector('[data-agent-id="unknown"]') as HTMLElement).queryByText(/claude/)).toBeNull();
	});

	it('counts the agents the status row says are running: the running ones the dialog lists', () => {
		const roots = tree();
		dialog(roots);
		const shown = shownAgents(roots);
		const running = (as: LabAgent[]): number => as.reduce((n, a) => n + (['STARTING', 'WORKING', 'AWAITING_PERMISSION'].includes(a.state) ? 1 : 0) + running(a.children), 0);
		expect(runningAgents({ lost: false, roots })).toBe(1);
		expect(runningAgents({ lost: false, roots: shown })).toBe(runningAgents({ lost: false, roots }));
		expect(running(shown)).toBe(runningAgents({ lost: false, roots }));
	});

	it('shows Dismiss on the failed agent only', () => {
		dialog();
		const buttons = screen.getAllByRole('button', { name: /^Dismiss/ });
		expect(buttons).toHaveLength(1);
		expect(within(document.querySelector('[data-agent-id="failed-one"]') as HTMLElement).getByRole('button', { name: 'Dismiss failed-one' })).toBe(buttons[0]);
	});

	it('Dismiss sends the agent id, removes it, and it stays removed when the view is read again', async () => {
		vi.mocked(dismissSessionAgent).mockResolvedValue(undefined);
		const ctrl = dialog();
		await fireEvent.click(screen.getByRole('button', { name: 'Dismiss failed-one' }));
		expect(vi.mocked(dismissSessionAgent).mock.calls[0].slice(1)).toEqual(['proj', 'c1', 'failed-one']);
		await vi.waitFor(() => expect(listed()).toEqual(['main', 'running-child']));
		// A refetch reads the server's tree, which no longer holds the agent.
		ctrl.session!.view = { roots: [agent('main', 'IDLE', [agent('stopped-parent', 'STOPPED', [agent('running-child', 'WORKING')])])], lost: false } as never;
		await vi.waitFor(() => expect(listed()).toEqual(['main', 'running-child']));
		expect(screen.queryByRole('button', { name: /^Dismiss/ })).toBeNull();
	});

	it('says why when the server refuses, and keeps the agent listed', async () => {
		vi.mocked(dismissSessionAgent).mockRejectedValue(new ApiError(409, 'POST x', { title: 'Conflict', detail: 'only a finished sub-agent can be retired' } as never));
		dialog();
		await fireEvent.click(screen.getByRole('button', { name: 'Dismiss failed-one' }));
		expect((await screen.findByRole('alert')).textContent).toContain('only a finished sub-agent can be retired');
		expect(listed()).toContain('failed-one');
	});

	it('treats an agent the server no longer holds as dismissed', async () => {
		vi.mocked(dismissSessionAgent).mockRejectedValue(new ApiError(404, 'POST x', { title: 'Not Found' } as never));
		dialog();
		await fireEvent.click(screen.getByRole('button', { name: 'Dismiss failed-one' }));
		await vi.waitFor(() => expect(listed()).not.toContain('failed-one'));
		expect(screen.queryByRole('alert')).toBeNull();
	});
});

describe('IMM-2636: the dialog prints words, not enum names', () => {
	it('shows each agent by what it is doing', () => {
		const child = { ...agent('researcher', 'WORKING'), parent_tool_call_id: 't1', activity: 'ACTIVITY_MODEL_CALL' } as unknown as LabAgent;
		const main = {
			...agent('main', 'WORKING', [child]),
			activity: 'ACTIVITY_TOOL',
			tools: [{ id: 't1', name: 'Agent', input_summary: '', lost: false }]
		} as unknown as LabAgent;
		dialog([main]);
		const text = (id: string) => document.querySelector(`[data-agent-id="${id}"] .card .state`)?.textContent;
		expect(text('main')).toBe('Waiting on researcher');
		expect(text('researcher')).toBe('Thinking');
		expect(document.body.textContent).not.toMatch(/ACTIVITY_|AGENT_STATE_/);
	});
	it('colours a WORKING agent holding a prompt amber and keeps the full label as its title', () => {
		const held = { ...agent('main', 'WORKING'), permission_requests: [{}], tools: [] } as unknown as LabAgent;
		dialog([held]);
		const el = document.querySelector('[data-agent-id="main"] .card .state') as HTMLElement;
		expect(el.dataset.tone).toBe('amber');
		expect(el.title).toBe('Waiting for you');
	});
});
