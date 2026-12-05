import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import GoalPanel from './GoalPanel.svelte';
import GoalPanelHarness from './GoalPanelHarness.svelte';
import GoalBesideModeHarness from './GoalBesideModeHarness.svelte';
import { ApiError } from '$lib/api';
import type { GoalProposal, SessionGoal } from '$lib/api/goal';

afterEach(cleanup);

const goal = (o: Partial<SessionGoal> = {}): SessionGoal => ({
	objective: 'Ship the parser',
	criteria: '',
	evidence: '',
	reason: '',
	status: 'active',
	updated_at: '2026-12-04T00:00:00Z',
	updated_by: 'u1',
	...o
});

const proposal = (o: Partial<GoalProposal> = {}): GoalProposal => ({
	objective: 'Ship the parser and the lexer',
	criteria: 'tests pass\nPR open',
	note: 'the owner asked for both',
	proposed_by: 'agent',
	proposed_at: '2026-12-04T01:00:00.123456Z',
	...o
});

function fakeApi(initial: SessionGoal | null, pending: GoalProposal | null = null) {
	return {
		get: vi.fn().mockResolvedValue({ goal: initial, proposal: pending }),
		approve: vi.fn().mockImplementation(async (_c, _p, _s, _at) => goal({ objective: 'Ship the parser and the lexer', criteria: 'tests pass\nPR open', updated_at: '2026-12-04T02:00:00Z' })),
		reject: vi.fn().mockImplementation(async () => goal()),
		set: vi.fn().mockImplementation(async (_c, _p, _s, body) => goal({ ...body, criteria: body.criteria ?? '' })),
		clear: vi.fn().mockImplementation(async () => goal({ status: 'cleared' }))
	};
}

const mountClosed = (api: ReturnType<typeof fakeApi>, extra: Record<string, unknown> = {}) =>
	render(GoalPanel, { props: { projectID: 'p1', sessionID: 's1', api, ...extra } as never });

/** The panel opens from its button (IMM-3068): mount, wait for the button and open the dialog. */
async function mount(api: ReturnType<typeof fakeApi>, extra: Record<string, unknown> = {}) {
	mountClosed(api, extra);
	await fireEvent.click(await screen.findByTestId('goal-button'));
}

describe('GoalPanel (IMM-3059)', () => {
	it.each(['active', 'met', 'blocked', 'cleared'] as const)('renders the %s status with the objective', async (status) => {
		await mount(fakeApi(goal({ status })));
		const badge = await screen.findByTestId('goal-status');
		expect(badge.textContent).toBe({ active: 'Active', met: 'Met', blocked: 'Blocked', cleared: 'Cleared' }[status]);
		expect(badge.getAttribute('data-status')).toBe(status);
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it('shows nothing for a viewer who may not set a goal when there is none', async () => {
		const api = fakeApi(null);
		mountClosed(api, { canManage: false });
		await waitFor(() => expect(api.get).toHaveBeenCalledWith(undefined, 'p1', 's1'));
		expect(screen.queryByTestId('goal-panel')).toBeNull();
		expect(screen.queryByTestId('goal-button')).toBeNull();
	});

	it('offers only Set goal when there is none and the viewer may set one', async () => {
		await mount(fakeApi(null));
		expect(await screen.findByRole('button', { name: 'Set goal' })).toBeTruthy();
		expect(screen.queryByTestId('goal-status')).toBeNull();
	});

	it('shows the criteria and the evidence on demand, and the reason when blocked', async () => {
		await mount(fakeApi(goal({ status: 'met', criteria: 'tests pass', evidence: 'CI green' })));
		await screen.findByTestId('goal-status');
		expect(screen.queryByTestId('goal-details')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Details' }));
		const d = screen.getByTestId('goal-details').textContent;
		expect(d).toContain('tests pass');
		expect(d).toContain('Evidence. CI green');
		cleanup();
		await mount(fakeApi(goal({ status: 'blocked', reason: 'no access' })));
		await screen.findByTestId('goal-status');
		await fireEvent.click(screen.getByRole('button', { name: 'Details' }));
		expect(screen.getByTestId('goal-details').textContent).toContain('Reason. no access');
	});

	it('sets a goal with the trimmed body, leaving empty criteria out', async () => {
		const api = fakeApi(null);
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Set goal' }));
		await fireEvent.input(screen.getByLabelText('Goal objective'), { target: { value: '  Fix it  ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save goal' }));
		await waitFor(() => expect(api.set).toHaveBeenCalledTimes(1));
		expect(api.set).toHaveBeenCalledWith(undefined, 'p1', 's1', { objective: 'Fix it' });
		expect((await screen.findByTestId('goal-objective')).textContent).toBe('Fix it');
	});

	it('edits with the criteria sent, prefilled from the goal', async () => {
		const api = fakeApi(goal({ criteria: 'old' }));
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit goal' }));
		expect((screen.getByLabelText('Goal objective') as HTMLInputElement).value).toBe('Ship the parser');
		await fireEvent.input(screen.getByLabelText('Goal criteria'), { target: { value: 'new criteria' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save goal' }));
		await waitFor(() => expect(api.set).toHaveBeenCalledWith(undefined, 'p1', 's1', { objective: 'Ship the parser', criteria: 'new criteria' }));
	});

	it('clears only after an in-page confirmation', async () => {
		const api = fakeApi(goal());
		const confirm = vi.fn();
		window.confirm = confirm;
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Clear goal' }));
		expect(api.clear).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Keep goal' }));
		expect(api.clear).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Clear goal' }));
		await fireEvent.click(within(screen.getByRole('group', { name: 'Clear the goal?' })).getByRole('button', { name: 'Clear goal' }));
		await waitFor(() => expect(api.clear).toHaveBeenCalledWith(undefined, 'p1', 's1'));
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Cleared'));
		expect(confirm).not.toHaveBeenCalled();
	});

	it('turns the controls off for good on a 403 and keeps the goal read-only', async () => {
		const api = fakeApi(goal());
		api.set.mockRejectedValue(new ApiError(403, 'PUT', undefined));
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit goal' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save goal' }));
		await waitFor(() => expect(screen.queryByRole('button', { name: 'Edit goal' })).toBeNull());
		expect(screen.queryByRole('button', { name: 'Clear goal' })).toBeNull();
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it('is read-only up front when the viewer may not manage', async () => {
		await mount(fakeApi(goal()), { canManage: false });
		await screen.findByTestId('goal-status');
		expect(screen.queryByRole('button', { name: 'Edit goal' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Clear goal' })).toBeNull();
	});

	it('reads the goal again when a goal_changed notice arrives, and not for another notice', async () => {
		const api = fakeApi(goal());
		render(GoalPanelHarness, { props: { api, push: ['other', 'goal_changed'] } as never });
		await screen.findByTestId('goal-status');
		expect(api.get).toHaveBeenCalledTimes(1);
		api.get.mockResolvedValue({ goal: goal({ status: 'met', evidence: 'done' }), proposal: null });
		await fireEvent.click(screen.getByRole('button', { name: 'push other' }));
		await new Promise((r) => setTimeout(r, 20));
		expect(api.get).toHaveBeenCalledTimes(1);
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_changed' }));
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Met'));
		expect(api.get).toHaveBeenCalledTimes(2);
	});

	it('reads again for every goal_changed notice, not just the first', async () => {
		const api = fakeApi(goal());
		render(GoalPanelHarness, { props: { api, push: ['goal_changed'] } as never });
		await screen.findByTestId('goal-status');
		const push = screen.getByRole('button', { name: 'push goal_changed' });
		await fireEvent.click(push);
		await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
		await fireEvent.click(push);
		await waitFor(() => expect(api.get).toHaveBeenCalledTimes(3));
	});

	it('keeps the newer read when an older one answers late', async () => {
		let late!: (g: SessionGoal) => void;
		const api = fakeApi(null);
		api.get.mockReturnValueOnce(new Promise<{ goal: SessionGoal; proposal: null }>((r) => (late = (g) => r({ goal: g, proposal: null })))).mockResolvedValue({ goal: goal({ status: 'met' }), proposal: null });
		render(GoalPanelHarness, { props: { api, push: ['goal_changed'] } as never });
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_changed' }));
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Met'));
		late(goal({ status: 'active' }));
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.getByTestId('goal-status').textContent).toBe('Met');
	});

	it('enforces the length limits: objective 300, criteria 4000, and not empty', async () => {
		const api = fakeApi(null);
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Set goal' }));
		const save = screen.getByRole('button', { name: 'Save goal' }) as HTMLButtonElement;
		expect(save.disabled).toBe(true);
		await fireEvent.input(screen.getByLabelText('Goal objective'), { target: { value: 'a'.repeat(301) } });
		expect(save.disabled).toBe(true);
		expect(screen.getByText(/limit is 300/)).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Goal objective'), { target: { value: 'a'.repeat(300) } });
		expect(save.disabled).toBe(false);
		await fireEvent.input(screen.getByLabelText('Goal criteria'), { target: { value: 'b'.repeat(4001) } });
		expect(save.disabled).toBe(true);
		expect(screen.getByText(/limit is 4000/)).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Goal criteria'), { target: { value: 'b'.repeat(4000) } });
		expect(save.disabled).toBe(false);
		await fireEvent.click(save);
		await waitFor(() => expect(api.set).toHaveBeenCalledTimes(1));
	});
});

describe('GoalPanel, the button (IMM-3068)', () => {
	const dialog = () => screen.getByTestId('goal-backdrop');

	it('is a compact button that keeps the panel closed until it is pressed', async () => {
		mountClosed(fakeApi(goal()));
		const button = await screen.findByTestId('goal-button');
		expect(dialog().hidden).toBe(true);
		expect(button.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(button);
		expect(dialog().hidden).toBe(false);
		expect(button.getAttribute('aria-expanded')).toBe('true');
		expect(within(dialog()).getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it.each(['active', 'met', 'blocked', 'cleared'] as const)('shows the %s status on the button, by a dot and in its name', async (status) => {
		mountClosed(fakeApi(goal({ status })));
		const button = await screen.findByTestId('goal-button');
		expect(button.getAttribute('aria-label')).toBe(`Session goal: ${status}`);
		expect(screen.getByTestId('goal-dot').getAttribute('data-status')).toBe(status);
	});

	it.each([
		['active', 'filled', ''],
		['met', 'check', '\u2713'],
		['blocked', 'bang', '!'],
		['cleared', 'ring', '']
	] as const)('draws %s as its own shape, not only a colour', async (status, shape, mark) => {
		mountClosed(fakeApi(goal({ status })));
		const dot = await screen.findByTestId('goal-dot');
		expect(dot.getAttribute('data-shape')).toBe(shape);
		expect(dot.textContent).toBe(mark);
		expect(dot.getAttribute('aria-hidden')).toBe('true');
	});

	it('draws a pending proposal as a "?" mark, apart from every goal state', async () => {
		mountClosed(fakeApi(goal(), proposal()));
		const dot = await screen.findByTestId('goal-proposal-dot');
		expect(dot.getAttribute('data-shape')).toBe('question');
		expect(dot.textContent).toBe('?');
		expect(dot.getAttribute('aria-hidden')).toBe('true');
	});

	it('does not repeat the dialog title as a second landmark name on the panel', async () => {
		await mount(fakeApi(goal()));
		expect(screen.getByTestId('goal-panel').hasAttribute('aria-label')).toBe(false);
	});

	it('says no goal is set, with no dot, for a viewer who may set one', async () => {
		mountClosed(fakeApi(null));
		const button = await screen.findByTestId('goal-button');
		expect(button.getAttribute('aria-label')).toBe('Session goal: none set');
		expect(screen.queryByTestId('goal-dot')).toBeNull();
		expect(screen.queryByTestId('goal-proposal-dot')).toBeNull();
	});

	it('shows a pending proposal from the button, without opening the panel', async () => {
		mountClosed(fakeApi(goal(), proposal()));
		const button = await screen.findByTestId('goal-button');
		await screen.findByTestId('goal-proposal-dot');
		expect(button.getAttribute('data-proposal')).toBe('pending');
		expect(button.getAttribute('aria-label')).toContain('proposal pending');
		expect(screen.queryByTestId('goal-dot')).toBeNull();
		expect(dialog().hidden).toBe(true);
	});

	it('shows the pending proposal for a viewer who may not manage, without approve or reject', async () => {
		mountClosed(fakeApi(null, proposal()), { canManage: false });
		await fireEvent.click(await screen.findByTestId('goal-button'));
		expect(screen.getByTestId('goal-proposal-dot')).toBeTruthy();
		expect(within(dialog()).getByTestId('proposal-readonly')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Approve proposal' })).toBeNull();
	});

	it('has no button for a viewer who may not manage when there is nothing to read', async () => {
		const api = fakeApi(null);
		mountClosed(api, { canManage: false });
		await waitFor(() => expect(api.get).toHaveBeenCalled());
		expect(screen.queryByTestId('goal-button')).toBeNull();
	});
});

describe('GoalPanel, beside the permission mode button (IMM-3068)', () => {
	it('sits in the same container as the permission mode control, right before it, and opens the goal', async () => {
		render(GoalBesideModeHarness, { props: { api: fakeApi(goal(), proposal()) } as never });
		const goalButton = await screen.findByTestId('goal-button');
		const mode = screen.getByTestId('permission-mode');
		expect(goalButton.closest('[data-testid="status-icons"]')).toBe(mode.closest('[data-testid="status-icons"]'));
		expect(goalButton.closest('[data-testid="status-icons"]')).not.toBeNull();
		// Directly before it: only the goal's own (hidden) dialog sits between the two.
		const entry = goalButton.closest('[data-testid="goal-entry"]')!;
		expect(entry.nextElementSibling).toBe(screen.getByTestId('goal-backdrop'));
		expect(entry.nextElementSibling!.nextElementSibling).toBe(mode);
		await screen.findByTestId('goal-proposal-dot');
		await fireEvent.click(goalButton);
		expect(screen.getByTestId('goal-backdrop').hidden).toBe(false);
		expect(within(screen.getByTestId('goal-backdrop')).getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it('is not drawn a second time: one goal panel, inside the dialog', async () => {
		render(GoalBesideModeHarness, { props: { api: fakeApi(goal()) } as never });
		await screen.findByTestId('goal-button');
		expect(screen.getAllByTestId('goal-panel')).toHaveLength(1);
		expect(screen.getByTestId('goal-panel').closest('[data-testid="goal-backdrop"]')).not.toBeNull();
	});

	it('leaves the permission rules alone: a viewer who may not manage gets no edit or clear beside the mode button', async () => {
		render(GoalBesideModeHarness, { props: { api: fakeApi(goal()), canManage: false } as never });
		await fireEvent.click(await screen.findByTestId('goal-button'));
		expect(screen.queryByRole('button', { name: 'Edit goal' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Clear goal' })).toBeNull();
		expect(screen.getByTestId('permission-mode')).toBeTruthy();
	});
});

describe('GoalPanel, focus when the goal goes away (IMM-3068)', () => {
	it('moves focus to the composer when the proposal is withdrawn under the open dialog', async () => {
		const api = fakeApi(null, proposal());
		render(GoalBesideModeHarness, { props: { api, canManage: false, push: ['goal_changed'] } as never });
		const button = await screen.findByTestId('goal-button');
		await fireEvent.click(button);
		const done = within(screen.getByTestId('goal-backdrop')).getAllByRole('button').at(-1)!;
		done.focus();
		expect(document.activeElement).toBe(done);
		api.get.mockResolvedValue({ goal: null, proposal: null });
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_changed' }));
		await waitFor(() => expect(screen.queryByTestId('goal-button')).toBeNull());
		await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('Message')));
	});
});

describe('GoalPanel, a proposed goal (IMM-3060)', () => {
	it('shows the pending proposal with its criteria and the agent note, and says nothing changes yet', async () => {
		await mount(fakeApi(goal(), proposal()));
		const box = await screen.findByTestId('goal-proposal');
		expect(within(box).getByTestId('proposal-objective').textContent).toContain('Ship the parser and the lexer');
		expect(within(box).getByTestId('proposal-criteria').textContent).toContain('tests pass');
		expect(within(box).getByTestId('proposal-note').textContent).toContain('the owner asked for both');
		expect(box.textContent).toContain('nothing changes until the owner approves');
		// The goal itself is untouched while the proposal is pending.
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it('shows a proposal for a session that has no goal, and leaves out an empty note and criteria', async () => {
		await mount(fakeApi(null, proposal({ criteria: '', note: '' })));
		const box = await screen.findByTestId('goal-proposal');
		expect(within(box).queryByTestId('proposal-criteria')).toBeNull();
		expect(within(box).queryByTestId('proposal-note')).toBeNull();
		expect(screen.queryByTestId('goal-status')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Set goal' })).toBeNull();
	});

	it('approves the proposal that was shown, by its version, and then shows it as the goal', async () => {
		const api = fakeApi(goal(), proposal());
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Approve proposal' }));
		await waitFor(() => expect(api.approve).toHaveBeenCalledWith(undefined, 'p1', 's1', '2026-12-04T01:00:00.123456Z'));
		expect(api.reject).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser and the lexer');
	});

	it('rejects the proposal by its version and keeps the goal', async () => {
		const api = fakeApi(goal(), proposal());
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Reject proposal' }));
		await waitFor(() => expect(api.reject).toHaveBeenCalledWith(undefined, 'p1', 's1', '2026-12-04T01:00:00.123456Z'));
		expect(api.approve).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it('is read-only for someone who may not manage: no approve, no reject, and says the owner decides', async () => {
		await mount(fakeApi(goal(), proposal()), { canManage: false });
		const box = await screen.findByTestId('goal-proposal');
		expect(within(box).queryByRole('button', { name: 'Approve proposal' })).toBeNull();
		expect(within(box).queryByRole('button', { name: 'Reject proposal' })).toBeNull();
		expect(within(box).getByTestId('proposal-readonly').textContent).toContain('owner decides');
	});

	it('turns the controls off after a 403 and keeps showing the proposal', async () => {
		const api = fakeApi(goal(), proposal());
		api.approve.mockRejectedValue(new ApiError(403, 'POST', undefined));
		await mount(api);
		await fireEvent.click(await screen.findByRole('button', { name: 'Approve proposal' }));
		await waitFor(() => expect(screen.queryByRole('button', { name: 'Approve proposal' })).toBeNull());
		expect(screen.getByTestId('goal-proposal')).toBeTruthy();
	});

	it('on a 409 says the proposal changed and reads the new one', async () => {
		const api = fakeApi(goal(), proposal());
		api.approve.mockRejectedValue(new ApiError(409, 'POST', undefined));
		await mount(api);
		const approve = await screen.findByRole('button', { name: 'Approve proposal' });
		api.get.mockResolvedValue({ goal: goal(), proposal: proposal({ objective: 'A newer idea', proposed_at: '2026-12-04T03:00:00Z' }) });
		await fireEvent.click(approve);
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('proposal changed'));
		await waitFor(() => expect(screen.getByTestId('proposal-objective').textContent).toContain('A newer idea'));
	});

	it('reads again when a goal_proposed notice arrives, and not for another notice', async () => {
		const api = fakeApi(goal());
		render(GoalPanelHarness, { props: { api, push: ['other', 'goal_proposed'] } as never });
		await screen.findByTestId('goal-status');
		expect(api.get).toHaveBeenCalledTimes(1);
		api.get.mockResolvedValue({ goal: goal(), proposal: proposal() });
		await fireEvent.click(screen.getByRole('button', { name: 'push other' }));
		await new Promise((r) => setTimeout(r, 20));
		expect(api.get).toHaveBeenCalledTimes(1);
		expect(screen.queryByTestId('goal-proposal')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_proposed' }));
		await screen.findByTestId('goal-proposal');
		expect(api.get).toHaveBeenCalledTimes(2);
	});
});
