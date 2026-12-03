import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { ApiError, type Participant, type ParticipantYou } from '$lib/api';
import { userDirectory } from '$lib/userDirectory.svelte';
import ParticipantsPanel from './ParticipantsPanel.svelte';
import { ParticipantsController, type ParticipantsApi } from './participants.svelte';

afterEach(cleanup);

const P = (user_id: string, role: 'owner' | 'participant', state: 'joined' | 'invited', invited_by = ''): Participant => ({
	user_id, role, state, invited_by, invited_at: '2026-11-22T00:00:00Z', joined_at: state === 'joined' ? '2026-11-22T00:00:00Z' : null
});
const MANAGER: ParticipantYou = { state: 'joined', can_invite: true, can_manage: true };
const GUEST: ParticipantYou = { state: 'joined', can_invite: true, can_manage: false };
const READER: ParticipantYou = { state: '', can_invite: false, can_manage: false };

// Names the directory would know; the panel shows these and never a raw id.
function names(map: Record<string, string>) {
	vi.spyOn(userDirectory, 'want').mockImplementation(() => {});
	vi.spyOn(userDirectory, 'author').mockImplementation((s: string, me?: string) => (me && s === me ? `${map[s]} (you)` : (map[s] ?? 'Someone')));
}

async function mount(list: Participant[], you: ParticipantYou, meID: string, over: Partial<ParticipantsApi> = {}) {
	const api = {
		list: vi.fn(async () => ({ participants: list, you })),
		members: vi.fn(async () => ['ann', 'bob', 'cat', 'dan']),
		invite: vi.fn(async () => list[0]),
		remove: vi.fn(async () => undefined),
		leave: vi.fn(async () => undefined),
		...over
	} as unknown as ParticipantsApi;
	const ctrl = new ParticipantsController('p', 's', undefined, api);
	await ctrl.load();
	render(ParticipantsPanel, { ctrl, meID });
	return { ctrl, api };
}

const NAMES = { ann: 'Ann', bob: 'Bob', cat: 'Cat', dan: 'Dan' };
const LIST = [P('ann', 'owner', 'joined'), P('bob', 'participant', 'joined', 'ann'), P('cat', 'participant', 'invited', 'ann')];

describe('the Participants tab (IMM-2607)', () => {
	it('lists the owner, the joined and the invited with their state', async () => {
		names(NAMES);
		await mount(LIST, MANAGER, 'ann');
		const rows = within(screen.getByRole('list', { name: 'People in this session' })).getAllByRole('listitem');
		expect(rows.map((r) => r.textContent?.replace(/\s+/g, ' ').trim())).toEqual([
			expect.stringMatching(/^Ann \(you\) Owner/),
			expect.stringMatching(/^Bob Joined/),
			expect.stringMatching(/^Cat Not joined yet Invited by you/)
		]);
	});

	it('offers Remove for a joined person and Cancel invitation for an invited one, never for the owner', async () => {
		names(NAMES);
		await mount(LIST, MANAGER, 'ann');
		expect(screen.getByRole('button', { name: 'Remove Bob' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Cancel invitation to Cat' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Remove Ann|Remove you/ })).toBeNull();
	});

	it('removes only after a second press, and Keep removes nothing', async () => {
		names(NAMES);
		const { api } = await mount(LIST, MANAGER, 'ann');
		await fireEvent.click(screen.getByRole('button', { name: 'Remove Bob' }));
		expect(api.remove).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Keep' }));
		expect(api.remove).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Remove Bob' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Remove Bob' }));
		await waitFor(() => expect(api.remove).toHaveBeenCalledWith(undefined, 'p', 's', 'bob'));
		expect((await screen.findByRole('status')).textContent).toBe('Removed Bob.');
	});

	it('cancels an invitation in one press', async () => {
		names(NAMES);
		const { api } = await mount(LIST, MANAGER, 'ann');
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel invitation to Cat' }));
		await waitFor(() => expect(api.remove).toHaveBeenCalledWith(undefined, 'p', 's', 'cat'));
	});

	it('a plain participant may cancel only the invitations they made, and cannot remove', async () => {
		names(NAMES);
		await mount([...LIST, P('dan', 'participant', 'invited', 'bob')], GUEST, 'bob');
		expect(screen.queryByRole('button', { name: /^Remove / })).toBeNull();
		expect(screen.getByRole('button', { name: 'Cancel invitation to Dan' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Cancel invitation to Cat' })).toBeNull();
	});

	it('lets a joined participant leave after a second press, never the owner', async () => {
		names(NAMES);
		const { api } = await mount(LIST, GUEST, 'bob');
		await fireEvent.click(screen.getByRole('button', { name: 'Leave' }));
		expect(api.leave).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Leave the session' }));
		await waitFor(() => expect(api.leave).toHaveBeenCalledTimes(1));
		cleanup();
		await mount(LIST, MANAGER, 'ann');
		expect(screen.queryByRole('button', { name: /Leave/ })).toBeNull();
	});

	it('draws no Invite for someone who may not invite', async () => {
		names(NAMES);
		await mount(LIST, READER, 'zed');
		expect(screen.queryByRole('button', { name: 'Invite' })).toBeNull();
	});

	it('invites from a picker of the members who are not in the session, filtered by name', async () => {
		names(NAMES);
		const { api } = await mount(LIST, MANAGER, 'ann');
		const open = screen.getByRole('button', { name: 'Invite' });
		expect(open.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(open);
		expect(open.getAttribute('aria-expanded')).toBe('true');
		const picker = await screen.findByRole('list', { name: 'Project members who are not in this session' });
		// ann (owner), bob (joined) and cat (invited) are in; only dan can be offered.
		expect(within(picker).getAllByRole('listitem').map((li) => li.textContent?.replace(/\s+/g, ' ').trim())).toEqual(['Dan Invite']);
		await fireEvent.input(screen.getByLabelText('Find a project member'), { target: { value: 'zzz' } });
		expect(screen.getByText(/No member matches/)).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Find a project member'), { target: { value: 'da' } });
		await fireEvent.click(await screen.findByRole('button', { name: 'Invite Dan' }));
		await waitFor(() => expect(api.invite).toHaveBeenCalledWith(undefined, 'p', 's', 'dan'));
		expect((await screen.findByRole('status')).textContent).toBe('Invited Dan.');
	});

	it('says so when everyone is already in, and when the members cannot be read', async () => {
		names(NAMES);
		await mount(LIST, MANAGER, 'ann', { members: vi.fn(async () => ['ann', 'bob']) });
		await fireEvent.click(screen.getByRole('button', { name: 'Invite' }));
		expect(await screen.findByText('Everyone in the project is already in this session.')).toBeTruthy();
		cleanup();
		await mount(LIST, MANAGER, 'ann', { members: vi.fn(async () => { throw new ApiError(500, 'GET x'); }) });
		await fireEvent.click(screen.getByRole('button', { name: 'Invite' }));
		expect((await screen.findByRole('alert')).textContent).toBe('Could not read the project members (500).');
	});

	it('shows the server refusal of an action as an alert', async () => {
		names(NAMES);
		await mount(LIST, MANAGER, 'ann', {
			remove: vi.fn(async () => { throw new ApiError(409, 'DELETE x', { title: 'Conflict', detail: 'the starter cannot be removed' } as never); })
		});
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel invitation to Cat' }));
		expect((await screen.findByRole('alert')).textContent).toBe('the starter cannot be removed');
	});

	it('names the Cancel button so its label contains its visible text (WCAG 2.5.3)', async () => {
		names(NAMES);
		await mount(LIST, MANAGER, 'ann');
		const btn = screen.getByRole('button', { name: 'Cancel invitation to Cat' });
		expect(btn.getAttribute('aria-label')).toContain(btn.textContent?.trim());
	});

	it('moves focus to the confirm button, and back to the trigger on Keep', async () => {
		names(NAMES);
		await mount(LIST, MANAGER, 'ann');
		const trigger = screen.getByRole('button', { name: 'Remove Bob' });
		trigger.focus();
		await fireEvent.click(trigger);
		const group = screen.getByRole('group', { name: 'Remove Bob?' });
		await waitFor(() => expect(document.activeElement).toBe(within(group).getByRole('button', { name: 'Remove Bob' })));
		await fireEvent.click(within(group).getByRole('button', { name: 'Keep' }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Remove Bob' })));
		expect(screen.queryByRole('group', { name: 'Remove Bob?' })).toBeNull();
	});

	it('does the same for Leave and Stay', async () => {
		names(NAMES);
		await mount(LIST, GUEST, 'bob');
		const trigger = screen.getByRole('button', { name: 'Leave' });
		trigger.focus();
		await fireEvent.click(trigger);
		const group = screen.getByRole('group', { name: 'Leave this session?' });
		await waitFor(() => expect(document.activeElement).toBe(within(group).getByRole('button', { name: 'Leave the session' })));
		await fireEvent.click(within(group).getByRole('button', { name: 'Stay' }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Leave' })));
	});

	it('says it is loading before the first read answers', () => {
		names(NAMES);
		const ctrl = new ParticipantsController('p', 's', undefined, {} as ParticipantsApi);
		render(ParticipantsPanel, { ctrl, meID: 'ann' });
		expect(screen.getByText('Loading the participants…')).toBeTruthy();
		expect(screen.queryByRole('list', { name: 'People in this session' })).toBeNull();
	});

	it('gives the list focus after a removal, since the pressed button is gone', async () => {
		names(NAMES);
		let list = [...LIST];
		await mount(list, MANAGER, 'ann', {
			list: vi.fn(async () => ({ participants: list, you: MANAGER })),
			remove: vi.fn(async () => { list = list.filter((p) => p.user_id !== 'cat'); })
		});
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel invitation to Cat' }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('list', { name: 'People in this session' })));
	});
});

describe('adding a newcomer from a personal project session (IMM-2739)', () => {
	async function open(over: Partial<ParticipantsApi> = {}, personal = true) {
		names(NAMES);
		const bind = vi.fn(async () => undefined);
		const got = await mount(LIST, MANAGER, 'ann', { bind, ...over } as Partial<ParticipantsApi>);
		if (personal) got.ctrl.addToProjectIn = 'u-abc';
		await fireEvent.click(screen.getByRole('button', { name: 'Invite' }));
		return { ...got, bind };
	}
	const form = () => screen.queryByRole('form', { name: 'Invite someone who is not in the project' });
	const box = () => within(form()!).getByRole('checkbox') as HTMLInputElement;
	const send = () => within(form()!).getByRole('button', { name: 'Invite' }) as HTMLButtonElement;
	const typeId = (id: string) => fireEvent.input(within(form()!).getByLabelText(/their user id/), { target: { value: id } });
	const submit = async (id: string, tick = true) => {
		await typeId(id);
		if (tick && !box().checked) await fireEvent.click(box());
		await fireEvent.submit(form()!);
	};

	it('is not offered when the project is not in a personal organization', async () => {
		await open({}, false);
		expect(form()).toBeNull();
	});

	it('leaves the consent box unticked and says what ticking it does', async () => {
		await open();
		expect(box().checked).toBe(false);
		const text = within(form()!).getByRole('checkbox').closest('label')!.textContent!;
		expect(text).toContain('become a project member at once');
		expect(text).toContain('can see the project');
		expect(text).toContain('can leave the project at any time');
	});

	it('keeps Invite disabled until the box is ticked, and says why', async () => {
		const { api } = await open();
		await typeId('zed');
		expect(send().disabled).toBe(true);
		expect(send().getAttribute('aria-describedby')).toBe('newcomer-why');
		expect(document.getElementById('newcomer-why')!.textContent).toContain('Tick the box to continue');
		await fireEvent.submit(form()!);
		expect(api.invite).not.toHaveBeenCalled();
		expect(api.bind).not.toHaveBeenCalled();
		await fireEvent.click(box());
		expect(send().disabled).toBe(false);
	});

	it('adds the person to the project as Contributor, then invites them, in that order, and clears the field', async () => {
		const calls: string[] = [];
		const { api } = await open({
			bind: vi.fn(async () => void calls.push('bind')),
			invite: vi.fn(async () => (calls.push('invite'), LIST[0]))
		});
		await submit(' zed ');
		await waitFor(() => expect(calls).toEqual(['bind', 'invite']));
		expect(api.bind).toHaveBeenCalledWith(undefined, 'u-abc', { subject: 'zed', role: 'Contributor', project: 'p' });
		expect(api.invite).toHaveBeenCalledWith(undefined, 'p', 's', 'zed');
		await waitFor(() => expect((within(form()!).getByLabelText(/their user id/) as HTMLInputElement).value).toBe(''));
	});

	it('does not invite when adding to the project is refused, says so, and keeps the id', async () => {
		const denied = new ApiError(403, 'POST', { type: 'about:blank', status: 403, title: 'x', detail: 'you cannot grant Contributor here' });
		const { api } = await open({ bind: vi.fn(async () => { throw denied; }) });
		await submit('zed');
		expect((await screen.findAllByRole('alert'))[0].textContent).toContain('you cannot grant Contributor here');
		expect(api.invite).not.toHaveBeenCalled();
		expect((within(form()!).getByLabelText(/their user id/) as HTMLInputElement).value).toBe('zed');
	});

	it('says the person was added when the invitation then fails', async () => {
		const refused = new ApiError(422, 'POST', { type: 'about:blank', status: 422, title: 'x', detail: 'nope' });
		await open({ invite: vi.fn(async () => { throw refused; }) });
		await submit('zed');
		expect((await screen.findAllByRole('alert'))[0].textContent).toContain('zed is now a Contributor in the project');
	});
});
