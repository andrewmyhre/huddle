import { describe, expect, it, vi } from 'vitest';
import { ApiError } from './index';
import { approveGoalProposal, rejectGoalProposal, getSessionGoalState, goalCanManage, clearSessionGoal, getSessionGoal, goalBody, goalProblems, setSessionGoal } from './goal';

const res = (ok: boolean, status = 200) => ({ ok, status }) as Response;

describe('the session goal client (IMM-3059)', () => {
	it('reads, sets and clears on the goal route and maps a refusal to ApiError', async () => {
		const g = { objective: 'o' };
		const client = {
			GET: vi.fn().mockResolvedValue({ data: { goal: g }, response: res(true) }),
			PUT: vi.fn().mockResolvedValue({ data: { goal: g }, response: res(true) }),
			DELETE: vi.fn().mockResolvedValue({ error: undefined, response: res(false, 403) })
		};
		const c = client as never;
		expect(await getSessionGoal(c, 'p', 's')).toBe(g);
		expect(client.GET).toHaveBeenCalledWith('/api/v1/projects/{projectID}/sessions/{sessionID}/goal', { params: { path: { projectID: 'p', sessionID: 's' } } });
		await setSessionGoal(c, 'p', 's', { objective: 'o', criteria: 'c' });
		expect(client.PUT.mock.calls[0][1].body).toEqual({ objective: 'o', criteria: 'c' });
		await expect(clearSessionGoal(c, 'p', 's')).rejects.toMatchObject({ status: 403 });
		await expect(clearSessionGoal(c, 'p', 's')).rejects.toBeInstanceOf(ApiError);
	});

	it('reads the pending proposal with the goal, and decides it by version on its own routes (IMM-3060)', async () => {
		const p = { objective: 'o', proposed_at: '2026-12-04T01:00:00Z' };
		const g = { objective: 'g' };
		const client = {
			GET: vi.fn().mockResolvedValue({ data: { goal: g, proposal: p }, response: res(true) }),
			POST: vi.fn().mockResolvedValue({ data: { goal: g }, response: res(true) })
		};
		const c = client as never;
		expect(await getSessionGoalState(c, 'p', 's')).toEqual({ goal: g, proposal: p });
		expect(await getSessionGoal(c, 'p', 's')).toBe(g);
		expect(await approveGoalProposal(c, 'p', 's', p.proposed_at)).toBe(g);
		expect(client.POST).toHaveBeenLastCalledWith('/api/v1/projects/{projectID}/sessions/{sessionID}/goal/proposal/approve', {
			params: { path: { projectID: 'p', sessionID: 's' } },
			body: { proposed_at: p.proposed_at }
		});
		await rejectGoalProposal(c, 'p', 's', p.proposed_at);
		expect(client.POST).toHaveBeenLastCalledWith('/api/v1/projects/{projectID}/sessions/{sessionID}/goal/proposal/reject', {
			params: { path: { projectID: 'p', sessionID: 's' } },
			body: { proposed_at: p.proposed_at }
		});
		client.POST.mockResolvedValue({ error: undefined, response: res(false, 409) });
		await expect(approveGoalProposal(c, 'p', 's', 'x')).rejects.toMatchObject({ status: 409 });
		await expect(rejectGoalProposal(c, 'p', 's', 'x')).rejects.toBeInstanceOf(ApiError);
	});

	it('answers a null proposal when none is pending', async () => {
		const client = { GET: vi.fn().mockResolvedValue({ data: { goal: null, proposal: null }, response: res(true) }) };
		expect(await getSessionGoalState(client as never, 'p', 's')).toEqual({ goal: null, proposal: null });
	});

	it('answers null for a session that never had a goal', async () => {
		const client = { GET: vi.fn().mockResolvedValue({ data: { goal: null }, response: res(true) }) };
		expect(await getSessionGoal(client as never, 'p', 's')).toBeNull();
	});

	it('validates at the server limits, counting characters', () => {
		expect(goalProblems('', '')).toHaveProperty('objective');
		expect(goalProblems(' '.repeat(5), '')).toHaveProperty('objective');
		expect(goalProblems('a'.repeat(300), '')).toEqual({});
		expect(goalProblems('a'.repeat(301), '')).toHaveProperty('objective');
		expect(goalProblems('\u{1F600}'.repeat(300), '')).toEqual({});
		expect(goalProblems('a\nb', '')).toHaveProperty('objective');
		expect(goalProblems('a', 'b'.repeat(4000))).toEqual({});
		expect(goalProblems('a', 'b'.repeat(4001))).toHaveProperty('criteria');
	});

	it('trims and leaves empty criteria out of the body', () => {
		expect(goalBody(' x ', '  ')).toEqual({ objective: 'x' });
		expect(goalBody('x', ' y ')).toEqual({ objective: 'x', criteria: 'y' });
	});

	it('reports the viewer right only after a successful participants read', () => {
		const you = (m: boolean) => ({ can_manage: m });
		expect(goalCanManage(null)).toBeUndefined();
		expect(goalCanManage({ loaded: false, loadError: '', you: you(false) })).toBeUndefined();
		// A failed read leaves `you` empty: the controls must stay, so this is unknown, not false.
		expect(goalCanManage({ loaded: true, loadError: 'Could not read the participants (500).', you: you(false) })).toBeUndefined();
		expect(goalCanManage({ loaded: true, loadError: '', you: you(false) })).toBe(false);
		expect(goalCanManage({ loaded: true, loadError: '', you: you(true) })).toBe(true);
	});
});
