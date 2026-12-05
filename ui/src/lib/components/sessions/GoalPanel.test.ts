import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import GoalPanel from './GoalPanel.svelte';
import GoalPanelHarness from './GoalPanelHarness.svelte';
import ModalDialogHarness from './ModalDialogHarness.svelte';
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


const panelButtons = () => within(screen.getByTestId('goal-panel')).queryAllByRole('button').map((b) => b.textContent);
const obj = () => screen.getByLabelText('Goal objective') as HTMLInputElement;
const crit = () => screen.getByLabelText('Goal criteria') as HTMLTextAreaElement;
const setBtn = () => screen.getByRole('button', { name: 'Set' }) as HTMLButtonElement;
const clearBtn = () => screen.getByRole('button', { name: 'Clear' }) as HTMLButtonElement;

describe('GoalPanel, the dialog form (IMM-3069)', () => {
	it.each(['active', 'met', 'blocked', 'cleared'] as const)('shows the %s status as plain text', async (status) => {
		await mount(fakeApi(goal({ status })));
		const st = await screen.findByTestId('goal-status');
		expect(st.textContent).toBe({ active: 'Active', met: 'Met', blocked: 'Blocked', cleared: 'Cleared' }[status]);
		expect(st.getAttribute('data-status')).toBe(status);
	});

	it('has exactly two buttons in the dialog body: Set and Clear', async () => {
		await mount(fakeApi(goal({ criteria: 'x', status: 'met', evidence: 'ok' }), proposal()));
		await screen.findByTestId('goal-status');
		expect(panelButtons()).toEqual(['Set', 'Clear']);
	});

	it('has the same two buttons with no goal, and Clear is disabled', async () => {
		await mount(fakeApi(null));
		await screen.findByTestId('goal-panel');
		expect(panelButtons()).toEqual(['Set', 'Clear']);
		expect(screen.getByTestId('goal-status').textContent).toBe('No goal');
		expect(clearBtn().disabled).toBe(true);
	});

	it('prefills from the goal, and shows the hints', async () => {
		await mount(fakeApi(goal({ criteria: 'old criteria' })));
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		expect(crit().value).toBe('old criteria');
		expect(screen.getByText('What this session should achieve, in one line.')).toBeTruthy();
		expect(screen.getByText('Optional. The checks that prove it is done; the agent must show evidence for each before it reports the goal met.')).toBeTruthy();
		expect(clearBtn().disabled).toBe(false);
	});

	it('does not prefill a cleared goal: the fields are empty, the status reads Cleared, Set is disabled', async () => {
		await mount(fakeApi(goal({ status: 'cleared', criteria: 'old criteria' })));
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Cleared'));
		expect(obj().value).toBe('');
		expect(crit().value).toBe('');
		expect(setBtn().disabled).toBe(true);
		expect(clearBtn().disabled).toBe(true);
	});

	it('still prefills a pending proposal on a cleared goal', async () => {
		await mount(fakeApi(goal({ status: 'cleared' }), proposal()));
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		expect(crit().value).toBe('tests pass\nPR open');
	});

	it('shows the evidence or the reason as text, with no Details toggle', async () => {
		await mount(fakeApi(goal({ status: 'met', evidence: 'CI green' })));
		expect((await screen.findByTestId('goal-outcome')).textContent).toContain('Evidence. CI green');
		cleanup();
		await mount(fakeApi(goal({ status: 'blocked', reason: 'no access' })));
		expect((await screen.findByTestId('goal-outcome')).textContent).toContain('Reason. no access');
		expect(screen.queryByRole('button', { name: /details/i })).toBeNull();
	});

	it('Set sends the trimmed body, leaving empty criteria out', async () => {
		const api = fakeApi(null);
		await mount(api);
		await fireEvent.input(obj(), { target: { value: '  Fix it  ' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(api.set).toHaveBeenCalledTimes(1));
		expect(api.set).toHaveBeenCalledWith(undefined, 'p1', 's1', { objective: 'Fix it' });
		expect(api.reject).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Active'));
	});

	it('Set on an edited goal sends the criteria', async () => {
		const api = fakeApi(goal({ criteria: 'old' }));
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		await fireEvent.input(crit(), { target: { value: 'edited' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(api.set).toHaveBeenCalledWith(undefined, 'p1', 's1', { objective: 'Ship the parser', criteria: 'edited' }));
		// A successful Set closes the dialog (IMM-3070): open it again.
		await fireEvent.click(screen.getByTestId('goal-button'));
		await fireEvent.input(crit(), { target: { value: 'new criteria' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(api.set).toHaveBeenLastCalledWith(undefined, 'p1', 's1', { objective: 'Ship the parser', criteria: 'new criteria' }));
	});

	it('Clear calls DELETE at once, with no confirmation, and shows Cleared', async () => {
		const api = fakeApi(goal());
		await mount(api);
		await waitFor(() => expect(clearBtn().disabled).toBe(false));
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(api.clear).toHaveBeenCalledWith(undefined, 'p1', 's1'));
		// A successful Clear closes the dialog (IMM-3070): open it again to read the new state.
		await fireEvent.click(screen.getByTestId('goal-button'));
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Cleared'));
		expect(panelButtons()).toEqual(['Set', 'Clear']);
		// A cleared goal is not prefilled: the fields are empty (IMM-3073).
		expect(obj().value).toBe('');
		expect(crit().value).toBe('');
		expect(clearBtn().disabled).toBe(true);
	});

	it('turns the form into read-only text on a 403', async () => {
		const api = fakeApi(goal());
		api.set.mockRejectedValue(new ApiError(403, 'PUT', undefined));
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		await fireEvent.input(obj(), { target: { value: 'Ship the parser fast' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(panelButtons()).toEqual([]));
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser');
	});

	it('is read-only up front: status, objective, criteria and evidence as text, no buttons, no fields', async () => {
		await mount(fakeApi(goal({ status: 'met', criteria: 'tests pass', evidence: 'CI green' })), { canManage: false });
		await screen.findByTestId('goal-status');
		expect(panelButtons()).toEqual([]);
		expect(screen.queryByLabelText('Goal objective')).toBeNull();
		expect(screen.getByTestId('goal-objective').textContent).toBe('Ship the parser');
		expect(screen.getByTestId('goal-criteria').textContent).toContain('tests pass');
		expect(screen.getByTestId('goal-outcome').textContent).toContain('CI green');
	});

	it('shows nothing for a viewer who may not set a goal when there is none', async () => {
		const api = fakeApi(null);
		mountClosed(api, { canManage: false });
		await waitFor(() => expect(api.get).toHaveBeenCalledWith(undefined, 'p1', 's1'));
		expect(screen.queryByTestId('goal-panel')).toBeNull();
		expect(screen.queryByTestId('goal-button')).toBeNull();
	});

	it('keeps what is being typed when the goal is read again, and reseeds when it is not edited', async () => {
		const api = fakeApi(goal());
		render(GoalPanelHarness, { props: { api, push: ['goal_changed'] } as never });
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		await fireEvent.input(obj(), { target: { value: 'My edit' } });
		api.get.mockResolvedValue({ goal: goal({ objective: 'Other', updated_at: '2026-12-04T05:00:00Z' }), proposal: null });
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_changed' }));
		await waitFor(() => expect(api.get).toHaveBeenCalledTimes(2));
		await new Promise((r) => setTimeout(r, 20));
		expect(obj().value).toBe('My edit');
		await fireEvent.input(obj(), { target: { value: 'Ship the parser' } });
		api.get.mockResolvedValue({ goal: goal({ objective: 'Third', updated_at: '2026-12-04T06:00:00Z' }), proposal: null });
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_changed' }));
		await waitFor(() => expect(obj().value).toBe('Third'));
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
		await screen.findByTestId('goal-panel');
		const save = setBtn();
		expect(save.disabled).toBe(true);
		await fireEvent.input(obj(), { target: { value: 'a'.repeat(301) } });
		expect(save.disabled).toBe(true);
		expect(screen.getByText(/limit is 300/)).toBeTruthy();
		await fireEvent.input(obj(), { target: { value: 'a'.repeat(300) } });
		expect(save.disabled).toBe(false);
		await fireEvent.input(crit(), { target: { value: 'b'.repeat(4001) } });
		expect(save.disabled).toBe(true);
		expect(screen.getByText(/limit is 4000/)).toBeTruthy();
		await fireEvent.input(crit(), { target: { value: 'b'.repeat(4000) } });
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
		expect((within(dialog()).getByLabelText('Goal objective') as HTMLInputElement).value).toBe('Ship the parser');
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
		expect(within(dialog()).queryAllByRole('button')).toHaveLength(0);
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
		await waitFor(() => expect((within(screen.getByTestId('goal-backdrop')).getByLabelText('Goal objective') as HTMLInputElement).value).toBe('Ship the parser and the lexer'));
	});

	it('is not drawn a second time: one goal panel, inside the dialog', async () => {
		render(GoalBesideModeHarness, { props: { api: fakeApi(goal()) } as never });
		await screen.findByTestId('goal-button');
		expect(screen.getAllByTestId('goal-panel')).toHaveLength(1);
		expect(screen.getByTestId('goal-panel').closest('[data-testid="goal-backdrop"]')).not.toBeNull();
	});

	it('leaves the permission rules alone: a viewer who may not manage gets no buttons beside the mode button', async () => {
		render(GoalBesideModeHarness, { props: { api: fakeApi(goal()), canManage: false } as never });
		await fireEvent.click(await screen.findByTestId('goal-button'));
		expect(within(screen.getByTestId('goal-panel')).queryAllByRole('button')).toHaveLength(0);
		expect(screen.getByTestId('permission-mode')).toBeTruthy();
	});
});

describe('GoalPanel, focus when the goal goes away (IMM-3068)', () => {
	it('moves focus to the composer when the proposal is withdrawn under the open dialog', async () => {
		const api = fakeApi(null, proposal());
		render(GoalBesideModeHarness, { props: { api, canManage: false, push: ['goal_changed'] } as never });
		const button = await screen.findByTestId('goal-button');
		await fireEvent.click(button);
		const box = within(screen.getByTestId('goal-backdrop')).getByRole('dialog');
		box.focus();
		expect(document.activeElement).toBe(box);
		api.get.mockResolvedValue({ goal: null, proposal: null });
		await fireEvent.click(screen.getByRole('button', { name: 'push goal_changed' }));
		await waitFor(() => expect(screen.queryByTestId('goal-button')).toBeNull());
		await waitFor(() => expect(document.activeElement).toBe(screen.getByLabelText('Message')));
	});
});

describe('GoalPanel, review fixes (IMM-3069)', () => {
	it.each([
		['active', {}],
		['met', { evidence: 'CI green' }],
		['blocked', { reason: 'no access' }]
	] as const)('disables Set on an unchanged %s goal, and enables it once the fields differ', async (status, extra) => {
		const api = fakeApi(goal({ status, criteria: 'c', ...extra }));
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		expect(setBtn().disabled).toBe(true);
		await fireEvent.input(obj(), { target: { value: '  Ship the parser  ' } });
		expect(setBtn().disabled).toBe(true);
		await fireEvent.input(crit(), { target: { value: 'd' } });
		expect(setBtn().disabled).toBe(false);
		await fireEvent.input(crit(), { target: { value: 'c' } });
		expect(setBtn().disabled).toBe(true);
		expect(api.set).not.toHaveBeenCalled();
	});

	it('keeps Set enabled on a cleared goal once the old text is typed again', async () => {
		await mount(fakeApi(goal({ status: 'cleared' })));
		await waitFor(() => expect(screen.getByTestId('goal-status').textContent).toBe('Cleared'));
		expect(setBtn().disabled).toBe(true);
		await fireEvent.input(obj(), { target: { value: 'Ship the parser' } });
		expect(setBtn().disabled).toBe(false);
	});

	it('says the goal was saved when only dismissing the proposal fails, and a retry only rejects', async () => {
		const api = fakeApi(goal(), proposal());
		api.reject.mockRejectedValueOnce(new ApiError(500, 'POST', undefined)).mockImplementation(async () => goal());
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		await fireEvent.input(obj(), { target: { value: 'Ship only the lexer' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('Saved the goal, but could not dismiss the proposal.'));
		expect(api.set).toHaveBeenCalledTimes(1);
		await fireEvent.click(setBtn());
		await waitFor(() => expect(api.reject).toHaveBeenCalledTimes(2));
		expect(api.set).toHaveBeenCalledTimes(1);
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
	});

	it('links each hint to its field', async () => {
		await mount(fakeApi(null));
		await screen.findByTestId('goal-panel');
		for (const [field, hint] of [[obj(), 'What this session should achieve, in one line.'], [crit(), 'Optional. The checks that prove it is done; the agent must show evidence for each before it reports the goal met.']] as const) {
			const id = field.getAttribute('aria-describedby')!;
			expect(document.getElementById(id)!.textContent).toBe(hint);
		}
	});
});

describe('GoalPanel, a proposed goal (IMM-3060, IMM-3069)', () => {
	const AT = '2026-12-04T01:00:00.123456Z';

	it('prefills the fields from the proposal and says nothing changes until Set', async () => {
		await mount(fakeApi(goal(), proposal()));
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		expect(crit().value).toBe('tests pass\nPR open');
		expect(screen.getByTestId('goal-proposal').textContent).toBe('Proposed by the agent: the owner asked for both. Nothing changes until you Set it.');
		expect(panelButtons()).toEqual(['Set', 'Clear']);
		expect(clearBtn().disabled).toBe(false);
		expect(screen.getByTestId('goal-status').textContent).toBe('Active');
	});

	it('Set with the proposal unchanged approves it by its version, with no PUT', async () => {
		const api = fakeApi(goal(), proposal());
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		await fireEvent.click(setBtn());
		await waitFor(() => expect(api.approve).toHaveBeenCalledWith(undefined, 'p1', 's1', AT));
		expect(api.set).not.toHaveBeenCalled();
		expect(api.reject).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
		expect(obj().value).toBe('Ship the parser and the lexer');
	});

	it('Set with the proposal edited PUTs the edit and then rejects the proposal', async () => {
		const api = fakeApi(goal(), proposal());
		const order: string[] = [];
		api.set.mockImplementation(async (_c, _p, _s, body) => {
			order.push('set');
			return goal({ ...body, criteria: body.criteria ?? '' });
		});
		api.reject.mockImplementation(async () => {
			order.push('reject');
			return goal();
		});
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		await fireEvent.input(obj(), { target: { value: 'Ship only the lexer' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(api.reject).toHaveBeenCalledWith(undefined, 'p1', 's1', AT));
		expect(api.set).toHaveBeenCalledWith(undefined, 'p1', 's1', { objective: 'Ship only the lexer', criteria: 'tests pass\nPR open' });
		expect(api.approve).not.toHaveBeenCalled();
		expect(order).toEqual(['set', 'reject']);
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
		expect(obj().value).toBe('Ship only the lexer');
	});

	it('Clear with a proposal and an active goal rejects the proposal and clears the goal', async () => {
		const api = fakeApi(goal(), proposal());
		await mount(api);
		await waitFor(() => expect(clearBtn().disabled).toBe(false));
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(api.reject).toHaveBeenCalledWith(undefined, 'p1', 's1', AT));
		await waitFor(() => expect(api.clear).toHaveBeenCalledWith(undefined, 'p1', 's1'));
		expect(api.approve).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
	});

	it('Clear with a proposal over a goal that is not active only rejects the proposal', async () => {
		const api = fakeApi(goal({ status: 'met', evidence: 'ok' }), proposal());
		await mount(api);
		await waitFor(() => expect(clearBtn().disabled).toBe(false));
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(api.reject).toHaveBeenCalledWith(undefined, 'p1', 's1', AT));
		expect(api.clear).not.toHaveBeenCalled();
	});

	it('Clear with a proposal and no goal only rejects the proposal', async () => {
		const api = fakeApi(null, proposal());
		await mount(api);
		await waitFor(() => expect(clearBtn().disabled).toBe(false));
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(api.reject).toHaveBeenCalledWith(undefined, 'p1', 's1', AT));
		expect(api.clear).not.toHaveBeenCalled();
		await waitFor(() => expect(screen.queryByTestId('goal-proposal')).toBeNull());
	});

	it('is read-only for someone who may not manage: the proposal as text, no buttons, the owner decides', async () => {
		await mount(fakeApi(goal(), proposal()), { canManage: false });
		const box = await screen.findByTestId('goal-proposal');
		expect(panelButtons()).toEqual([]);
		expect(within(box).getByTestId('proposal-objective').textContent).toContain('Ship the parser and the lexer');
		expect(within(box).getByTestId('proposal-criteria').textContent).toContain('tests pass');
		expect(within(box).getByTestId('proposal-note').textContent).toContain('the owner asked for both');
		expect(within(box).getByTestId('proposal-readonly').textContent).toContain('owner decides');
	});

	it('turns the form read-only after a 403 and keeps showing the proposal', async () => {
		const api = fakeApi(goal(), proposal());
		api.approve.mockRejectedValue(new ApiError(403, 'POST', undefined));
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		await fireEvent.click(setBtn());
		await waitFor(() => expect(panelButtons()).toEqual([]));
		expect(screen.getByTestId('goal-proposal')).toBeTruthy();
	});

	it('on a 409 says the proposal changed and reads the new one', async () => {
		const api = fakeApi(goal(), proposal());
		api.approve.mockRejectedValue(new ApiError(409, 'POST', undefined));
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		api.get.mockResolvedValue({ goal: goal(), proposal: proposal({ objective: 'A newer idea', proposed_at: '2026-12-04T03:00:00Z' }) });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('proposal changed'));
		await waitFor(() => expect(obj().value).toBe('A newer idea'));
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

describe('GoalPanel, no Done button; Set and Clear close the dialog (IMM-3070)', () => {
	const flag = () => screen.getByTestId('goal-button');
	const dialog = () => screen.getByTestId('goal-backdrop');
	const shut = () => (screen.getByTestId('goal-backdrop') as HTMLElement).hidden;

	it('has no Done button, though ModalDialog still draws one for its other users', async () => {
		await mount(fakeApi(goal()));
		await screen.findByTestId('goal-status');
		expect(within(dialog()).queryByRole('button', { name: 'Done' })).toBeNull();
		cleanup();
		render(ModalDialogHarness, { props: {} as never });
		expect(within(screen.getByTestId('md-backdrop')).getByRole('button', { name: 'Done' })).toBeTruthy();
	});

	it('closes on a successful Set and focuses the flag button', async () => {
		const api = fakeApi(goal());
		await mount(api);
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		await fireEvent.input(obj(), { target: { value: 'Ship it faster' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(shut()).toBe(true));
		await waitFor(() => expect(document.activeElement).toBe(flag()));
		expect(api.set).toHaveBeenCalledTimes(1);
	});

	it('closes when Set approves a proposal, and when it PUTs then rejects one', async () => {
		const a = fakeApi(null, proposal());
		await mount(a);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		await fireEvent.click(setBtn());
		await waitFor(() => expect(shut()).toBe(true));
		expect(a.approve).toHaveBeenCalled();
		cleanup();
		const b = fakeApi(null, proposal());
		await mount(b);
		await waitFor(() => expect(obj().value).toBe('Ship the parser and the lexer'));
		await fireEvent.input(obj(), { target: { value: 'Something else' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(shut()).toBe(true));
		expect(b.set).toHaveBeenCalled();
		expect(b.reject).toHaveBeenCalled();
		await waitFor(() => expect(document.activeElement).toBe(flag()));
	});

	it('closes on a successful Clear of an active goal, and of a proposal', async () => {
		const a = fakeApi(goal());
		await mount(a);
		await waitFor(() => expect(clearBtn().disabled).toBe(false));
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(shut()).toBe(true));
		await waitFor(() => expect(document.activeElement).toBe(flag()));
		expect(a.clear).toHaveBeenCalled();
		cleanup();
		const b = fakeApi(null, proposal());
		await mount(b);
		await waitFor(() => expect(clearBtn().disabled).toBe(false));
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(shut()).toBe(true));
		expect(b.reject).toHaveBeenCalled();
	});

	it('stays open and shows the error when Set or Clear fails', async () => {
		const a = fakeApi(goal());
		a.set.mockRejectedValue(new Error('boom'));
		a.clear.mockRejectedValue(new Error('boom'));
		await mount(a);
		await waitFor(() => expect(obj().value).toBe('Ship the parser'));
		await fireEvent.input(obj(), { target: { value: 'Ship it faster' } });
		await fireEvent.click(setBtn());
		await waitFor(() => expect(within(dialog()).getByRole('alert').textContent).toContain('Could not save the goal'));
		expect(shut()).toBe(false);
		await fireEvent.click(clearBtn());
		await waitFor(() => expect(within(dialog()).getByRole('alert').textContent).toContain('Could not clear the goal'));
		expect(shut()).toBe(false);
	});

	it('lets a read-only viewer close with Escape or a tap on the backdrop, and returns focus to the flag', async () => {
		await mount(fakeApi(goal()), { canManage: false });
		await screen.findByTestId('goal-status');
		expect(within(dialog()).queryAllByRole('button')).toHaveLength(0);
		await fireEvent.keyDown(within(dialog()).getByRole('dialog'), { key: 'Escape' });
		await waitFor(() => expect(shut()).toBe(true));
		await waitFor(() => expect(document.activeElement).toBe(flag()));
		await fireEvent.click(flag());
		expect(shut()).toBe(false);
		await fireEvent.click(dialog().querySelector('.scrim')!);
		await waitFor(() => expect(shut()).toBe(true));
	});

	it('keeps Tab on the dialog when it holds no control', async () => {
		await mount(fakeApi(goal()), { canManage: false });
		const box = within(dialog()).getByRole('dialog');
		// fireEvent resolves false when the handler called preventDefault: Tab is held on the dialog, not let out.
		expect(await fireEvent.keyDown(box, { key: 'Tab' })).toBe(false);
		expect(await fireEvent.keyDown(box, { key: 'Tab', shiftKey: true })).toBe(false);
		expect(document.activeElement).toBe(box);
	});
});
