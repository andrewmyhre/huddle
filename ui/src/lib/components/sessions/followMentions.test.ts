import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { ApiError, getSession, listSessionEvents, listSessionPage, listProjectProviders, sendSessionMessage, type Session, type Participant } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import { ParticipantsController, type ParticipantsApi } from './participants.svelte';
import FollowUpBox from './FollowUpBox.svelte';
import { userDirectory } from '$lib/userDirectory.svelte';
import { tick } from 'svelte';
import { editorOf, markdownOf, messageField, typeMarkdown } from './editorTestKit';

vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	sendSessionMessage: vi.fn(),
	getSession: vi.fn(),
	listSessionEvents: vi.fn(),
	listUsers: vi.fn(async (_c: unknown, subjects: string[]) =>
		[
			{ subject: 'u-me', name: 'Me Myself' },
			{ subject: 'u-ada', name: 'Ada Lovelace' },
			{ subject: 'u-cy', name: 'Cy Young' }
		].filter((u) => subjects.includes(u.subject))
	)
}));

const sendMock = sendSessionMessage as ReturnType<typeof vi.fn>;

const P = (user_id: string, state: 'joined' | 'invited', role: 'owner' | 'participant' = 'participant'): Participant => ({
	user_id, role, state, invited_by: 'u-me', invited_at: '2026-11-22T00:00:00Z', joined_at: state === 'joined' ? '2026-11-22T00:00:00Z' : null
});

beforeEach(() => {
	userDirectory.clear();
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [], next_cursor: null } as never);
	vi.mocked(listProjectProviders).mockResolvedValue({ providers: [], default: null } as never);
	vi.mocked(getSession).mockResolvedValue({ session: conv(), messages: [], view: null } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	sendMock.mockReset().mockResolvedValue({ n: 2 });
});
afterEach(cleanup);

function conv(): Session {
	return { id: 'c1', title: 'c1', status: 'idle', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}

function rig() {
	const api = {
		list: vi.fn(async () => ({ participants: [P('u-me', 'joined', 'owner')], you: { state: 'joined', can_invite: true, can_manage: true } })),
		members: vi.fn(async () => ['u-me', 'u-ada', 'u-cy']),
		invite: vi.fn(),
		remove: vi.fn(),
		leave: vi.fn()
	} as unknown as ParticipantsApi;
	const people = new ParticipantsController('proj', 'c1', undefined, api);
	const ctrl = new SessionController('proj');
	ctrl.session = newConv(conv());
	render(FollowUpBox, { ctrl, s: ctrl.session, people, meID: 'u-me' });
	return { ctrl, people, api };
}

const field = () => messageField('Follow-up');

async function typeAt(value: string) {
	const ta = field();
	await typeMarkdown(ta, value);
	editorOf(ta).commands.focus('end');
	await tick();
}

async function pick(query: string, name: RegExp) {
	await typeAt(`@${query}`);
	await fireEvent.click(await screen.findByRole('option', { name }));
}

describe('@mentions in the follow-up box (IMM-2608)', () => {
	it('loads the project members the first time an @ is typed, and then offers them', async () => {
		const { people, api } = rig();
		await people.load();
		expect(api.members).not.toHaveBeenCalled();
		await typeAt('@');
		await vi.waitFor(() => expect(api.members).toHaveBeenCalledTimes(1));
		await typeAt('@a');
		await typeAt('@');
		expect(api.members).toHaveBeenCalledTimes(1);
		const names = (await screen.findAllByRole('option')).map((o) => o.textContent?.replace(/\s+/g, ' ').trim());
		// Not the caller; the people who would be invited are marked.
		expect(names).toEqual(['Ada Lovelace Will be invited', 'Cy Young Will be invited']);
	});

	it('says the members could not be loaded when the read fails, and asks again on the next @', async () => {
		const { people, api } = rig();
		(api.members as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new ApiError(500, 'GET x', undefined as never));
		await people.load();
		await typeAt('@zz');
		await vi.waitFor(() => expect(screen.queryByTestId('mention-problem')?.textContent ?? null).toBe("Couldn't load project members"));
		await typeAt('hi');
		await typeAt('@');
		await vi.waitFor(() => expect(api.members).toHaveBeenCalledTimes(2));
		await vi.waitFor(() => expect(screen.queryByTestId('mention-problem')).toBeNull());
		expect((await screen.findAllByRole('option')).length).toBeGreaterThan(0);
	});

	it('sends the mentioned ids with the message, and the text the person sees', async () => {
		const { ctrl, people } = rig();
		await people.load();
		await pick('ad', /Ada Lovelace/);
		await vi.waitFor(() => expect(markdownOf(field())).toBe('@Ada Lovelace '));
		await typeAt('@Ada Lovelace can you look?');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalled());
		expect(sendMock.mock.calls[0][3]).toBe('@Ada Lovelace can you look?');
		expect(sendMock.mock.calls[0][4]).toEqual({ mentions: ['u-ada'] });
		expect(ctrl.followMentions).toEqual([]);
	});

	it('does not send a mention whose @name was deleted after it was picked', async () => {
		rig();
		await pick('ad', /Ada Lovelace/);
		await typeAt('never mind');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalled());
		expect(sendMock.mock.calls[0]).toHaveLength(4);
	});

	it('sends no options argument for a message that mentions nobody', async () => {
		rig();
		await typeAt('hello');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalled());
		expect(sendMock.mock.calls[0]).toHaveLength(4);
	});

	it('reads the session people again after a message that mentioned someone, and not after one that did not', async () => {
		const { ctrl } = rig();
		const again = vi.fn();
		ctrl.onMentioned = again;
		await typeAt('plain');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalledTimes(1));
		expect(again).not.toHaveBeenCalled();
		await pick('cy', /Cy Young/);
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(again).toHaveBeenCalledTimes(1));
	});

	it('keeps the picks when the send fails, so Send can be pressed again', async () => {
		const { ctrl } = rig();
		sendMock.mockRejectedValueOnce(new ApiError(500, 'POST x', undefined as never));
		await pick('ad', /Ada Lovelace/);
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(ctrl.followError).toBeTruthy());
		expect(ctrl.followMentions).toEqual([{ id: 'u-ada', name: 'Ada Lovelace' }]);
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalledTimes(2));
		expect(sendMock.mock.calls[1][4]).toEqual({ mentions: ['u-ada'] });
	});

	it.each([
		['422 naming the mention', new ApiError(422, 'POST x', { title: 't', status: 422, errors: [{ location: 'body.mentions', message: 'm', value: 0 }] } as never), "Ada Lovelace can't be mentioned here."],
		['422 without an index', new ApiError(422, 'POST x', { title: 't', status: 422, errors: [{ location: 'body.mentions', message: 'm' }] } as never), "A mention couldn't be sent; remove it and try again."],
		['403', new ApiError(403, 'POST x', { title: 'Forbidden', status: 403 } as never), "You can't mention people in this session."]
	])('a refused mention (%s) is a failed send: it says so, and keeps the text and the pick', async (_n, err, text) => {
		const { ctrl } = rig();
		sendMock.mockRejectedValueOnce(err);
		await pick('ad', /Ada Lovelace/);
		await typeAt('@Ada Lovelace look');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(ctrl.followError).toBe(text));
		expect(ctrl.followUp).toBe('@Ada Lovelace look');
		expect(ctrl.followMentions).toEqual([{ id: 'u-ada', name: 'Ada Lovelace' }]);
		expect(screen.getByRole('alert').textContent).toBe(text);
	});

	it('does not send a short pick when the text goes on into a longer name the box offers', async () => {
		const { ctrl, people } = rig();
		await people.load();
		await people.loadMembers();
		await vi.waitFor(() => expect(ctrl.mentionNames).toContain('Cy Young'));
		ctrl.followMentions = [{ id: 'u-short', name: 'Cy' }];
		await typeAt('@Cy Young hi');
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		await vi.waitFor(() => expect(sendMock).toHaveBeenCalled());
		expect(sendMock.mock.calls[0]).toHaveLength(4);
	});

	it('forgets the picks when the session closes', async () => {
		const { ctrl } = rig();
		await pick('ad', /Ada Lovelace/);
		expect(ctrl.followMentions).toHaveLength(1);
		ctrl.closeSession();
		expect(ctrl.followMentions).toEqual([]);
	});

	it('offers nobody when the box is given no people (the new-session form has none)', async () => {
		const ctrl = new SessionController('proj');
		ctrl.session = newConv(conv());
		render(FollowUpBox, { ctrl, s: ctrl.session });
		await typeAt('@a');
		expect(screen.queryByRole('listbox')).toBeNull();
		expect(field().getAttribute('aria-haspopup')).toBeNull();
	});
});

describe('ParticipantsController.mentionCandidates (IMM-2608)', () => {
	function ctl(list: Participant[], members: string[]) {
		const c = new ParticipantsController('p', 's', undefined, {
			list: vi.fn(async () => ({ participants: list, you: { state: 'joined', can_invite: true, can_manage: false } })),
			members: vi.fn(async () => members)
		} as unknown as ParticipantsApi);
		return c;
	}
	const names: Record<string, string> = { me: 'Me', a: 'Ann', b: 'Bo', c: 'Cat', d: 'Dee' };
	const nameOf = (id: string) => names[id];

	it('lists the joined, the invited, then the other members, once each, without the caller', async () => {
		const c = ctl([P('me', 'joined', 'owner'), P('a', 'joined'), P('b', 'invited')], ['me', 'a', 'b', 'c', 'd']);
		await c.load();
		await c.loadMembers();
		expect(c.mentionCandidates('me', nameOf)).toEqual([
			{ id: 'a', name: 'Ann', state: 'joined' },
			{ id: 'b', name: 'Bo', state: 'invited' },
			{ id: 'c', name: 'Cat', state: 'none' },
			{ id: 'd', name: 'Dee', state: 'none' }
		]);
	});

	it('leaves out a person with no name to write, and keeps the caller out even when unknown', async () => {
		const c = ctl([P('a', 'joined')], ['a', 'x', 'me']);
		await c.load();
		await c.loadMembers();
		expect(c.mentionCandidates('me', nameOf).map((x) => x.id)).toEqual(['a']);
	});

	it('retries a failed members read on the next ask, and not while one is in flight or after one worked', async () => {
		let fail = true;
		const members = vi.fn(async () => {
			if (fail) throw new ApiError(500, 'GET x', undefined as never);
			return ['a'];
		});
		const c = new ParticipantsController('p', 's', undefined, { list: vi.fn(), members } as unknown as ParticipantsApi);
		c.ensureMembers();
		c.ensureMembers();
		await vi.waitFor(() => expect(c.membersError).not.toBe(''));
		expect(members).toHaveBeenCalledTimes(1);
		fail = false;
		c.ensureMembers();
		await vi.waitFor(() => expect(c.membersLoaded).toBe(true));
		expect(c.membersError).toBe('');
		c.ensureMembers();
		expect(members).toHaveBeenCalledTimes(2);
	});

	it('asks for the members once', async () => {
		const c = ctl([], []);
		const spy = vi.spyOn(c, 'loadMembers');
		c.ensureMembers();
		c.ensureMembers();
		expect(spy).toHaveBeenCalledTimes(1);
	});
});
