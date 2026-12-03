import { describe, expect, it, vi } from 'vitest';
import { ApiError, type Participant, type ParticipantYou } from '$lib/api';
import { ParticipantsController, type ParticipantsApi } from './participants.svelte';

const P = (user_id: string, role: 'owner' | 'participant', state: 'joined' | 'invited', invited_by = ''): Participant => ({
	user_id, role, state, invited_by, invited_at: '2026-11-22T00:00:00Z', joined_at: state === 'joined' ? '2026-11-22T00:00:00Z' : null
});
const YOU: ParticipantYou = { state: 'joined', can_invite: true, can_manage: true };

function rig(list: Participant[], you = YOU, over: Partial<ParticipantsApi> = {}) {
	const api = {
		list: vi.fn(async () => ({ participants: list, you })),
		members: vi.fn(async () => ['a', 'b', 'c', 'd']),
		invite: vi.fn(async () => list[0]),
		remove: vi.fn(async () => undefined),
		leave: vi.fn(async () => undefined),
		...over
	} as unknown as ParticipantsApi;
	return { api, c: new ParticipantsController('p', 's', undefined, api) };
}

describe('Participants controller (IMM-2607)', () => {
	it('counts the people in the session, not the invitations', async () => {
		const { c } = rig([P('a', 'owner', 'joined'), P('b', 'participant', 'joined', 'a'), P('c', 'participant', 'invited', 'a')]);
		await c.load();
		expect(c.count).toBe(2);
		expect(c.loaded).toBe(true);
	});

	it('offers as candidates the members who are neither in the session nor invited', async () => {
		const { c } = rig([P('a', 'owner', 'joined'), P('b', 'participant', 'invited', 'a')]);
		await c.load();
		await c.loadMembers();
		expect(c.candidates).toEqual(['c', 'd']);
	});

	it('invites, says so and reads the list again', async () => {
		const { c, api } = rig([P('a', 'owner', 'joined')]);
		await c.load();
		expect(await c.invite('c', 'Cara')).toBe(true);
		expect(api.invite).toHaveBeenCalledWith(undefined, 'p', 's', 'c');
		expect(c.notice).toBe('Invited Cara.');
		expect(api.list).toHaveBeenCalledTimes(2);
	});

	it('shows the server problem when an invite is refused, and reads the list again', async () => {
		const problem = { title: 'x', detail: 'not a member of the project' } as never;
		const { c, api } = rig([P('a', 'owner', 'joined')], YOU, { invite: vi.fn(async () => { throw new ApiError(422, 'POST x', problem); }) });
		await c.load();
		expect(await c.invite('z', 'Zed')).toBe(false);
		expect(c.actionError).toBe('not a member of the project');
		expect(c.notice).toBe('');
		await vi.waitFor(() => expect(api.list).toHaveBeenCalledTimes(2));
	});

	it('words a refusal without a body by its status', async () => {
		const { c } = rig([P('a', 'owner', 'joined')], YOU, { remove: vi.fn(async () => { throw new ApiError(403, 'DELETE x'); }) });
		await c.load();
		await c.remove(P('b', 'participant', 'joined'), 'Bo');
		expect(c.actionError).toBe('You may not remove the participant.');
	});

	it('removes a participant and cancels an invitation with their own words', async () => {
		const { c, api } = rig([P('a', 'owner', 'joined')]);
		await c.load();
		await c.remove(P('b', 'participant', 'joined'), 'Bo');
		expect(c.notice).toBe('Removed Bo.');
		await c.remove(P('c', 'participant', 'invited'), 'Cy');
		expect(c.notice).toBe('Cancelled the invitation to Cy.');
		expect(api.remove).toHaveBeenNthCalledWith(2, undefined, 'p', 's', 'c');
	});

	it('does not start a second action while one is in flight', async () => {
		const releasers: Array<() => void> = [];
		const { c, api } = rig([P('a', 'owner', 'joined')], YOU, { leave: vi.fn(() => new Promise<void>((r) => releasers.push(r))) });
		await c.load();
		const first = c.leave();
		expect(c.busy).toBe(true);
		const second = c.leave();
		// Not awaited: the guard is that nothing more reached the server while the first was in flight.
		expect(api.leave).toHaveBeenCalledTimes(1);
		releasers.forEach((r) => r());
		expect(await second).toBe(false);
		await first;
		expect(c.busy).toBe(false);
	});

	it('lets the starter or a manager remove anyone but the owner or themselves, and an inviter cancel their own invitation', async () => {
		const list = [P('a', 'owner', 'joined'), P('b', 'participant', 'joined', 'a'), P('c', 'participant', 'invited', 'b')];
		const { c } = rig(list, { state: 'joined', can_invite: true, can_manage: true });
		await c.load();
		expect(list.map((p) => c.canRemove(p, 'a'))).toEqual([false, true, true]);
		// A manager who is not the owner still cannot remove the owner.
		expect(c.canRemove(list[0], 'pam')).toBe(false);
		// A manager who has joined leaves rather than removes themselves.
		expect(c.canRemove(list[1], 'b')).toBe(false);
		const t = rig(list, { state: 'joined', can_invite: true, can_manage: false });
		await t.c.load();
		// b is a plain participant: may cancel c's invitation (made by b) but not remove a person.
		expect(list.map((p) => t.c.canRemove(p, 'b'))).toEqual([false, false, true]);
		expect(list.map((p) => t.c.canRemove(p, 'z'))).toEqual([false, false, false]);
	});

	it('does not let an inviter who has left cancel their invitation: the server would answer 403', async () => {
		const list = [P('a', 'owner', 'joined'), P('c', 'participant', 'invited', 'b')];
		const left = rig(list, { state: '', can_invite: false, can_manage: false });
		await left.c.load();
		expect(left.c.canRemove(list[1], 'b')).toBe(false);
		const invitedOnly = rig(list, { state: 'invited', can_invite: false, can_manage: false });
		await invitedOnly.c.load();
		expect(invitedOnly.c.canRemove(list[1], 'b')).toBe(false);
	});

	it('lets a joined participant who is not the owner leave', async () => {
		const { c } = rig([P('a', 'owner', 'joined'), P('b', 'participant', 'joined', 'a'), P('c', 'participant', 'invited', 'a')]);
		await c.load();
		expect([c.canLeave('a'), c.canLeave('b'), c.canLeave('c'), c.canLeave('z'), c.canLeave(undefined)]).toEqual([false, true, false, false, false]);
	});

	it('keeps the newest read when an older one answers late', async () => {
		let first: (v: { participants: Participant[]; you: ParticipantYou }) => void = () => {};
		const list = vi.fn()
			.mockImplementationOnce(() => new Promise((r) => (first = r)))
			.mockResolvedValueOnce({ participants: [P('new', 'owner', 'joined')], you: YOU });
		const { c } = rig([], YOU, { list: list as never });
		const slow = c.load();
		await c.load();
		first({ participants: [P('old', 'owner', 'joined')], you: YOU });
		await slow;
		expect(c.participants.map((p) => p.user_id)).toEqual(['new']);
	});

	it('says when the list or the members cannot be read', async () => {
		const { c } = rig([], YOU, {
			list: vi.fn(async () => { throw new Error('offline'); }),
			members: vi.fn(async () => { throw new ApiError(500, 'GET x'); })
		});
		await c.load();
		await c.loadMembers();
		expect(c.loadError).toBe('Could not read the participants.');
		expect(c.membersError).toBe('Could not read the project members (500).');
		expect(c.loaded).toBe(true);
	});

	it('ignores an answer that arrives after destroy', async () => {
		const { c } = rig([P('a', 'owner', 'joined')]);
		const p = c.load();
		c.destroy();
		await p;
		expect(c.participants).toEqual([]);
	});
});
