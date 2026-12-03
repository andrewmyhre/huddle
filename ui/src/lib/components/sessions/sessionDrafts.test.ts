import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getSession, listSessionEvents, listSessionPage, sendSessionMessage, createSession, type Session } from '$lib/api';
import { loadDraft, loadDraftMentions, saveDraft, followUpKey, newSessionKey, DRAFTS_KEY } from '$lib/drafts';
import { SessionController } from './sessionController.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		createSession: vi.fn(),
		listSessionEvents: vi.fn(),
		sendSessionMessage: vi.fn()
	};
});

const getMock = getSession as ReturnType<typeof vi.fn>;
const sendMock = sendSessionMessage as ReturnType<typeof vi.fn>;
const createMock = createSession as ReturnType<typeof vi.fn>;

function conv(id: string, status = 'idle'): Session {
	return { id, title: id, status, provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
}

beforeEach(() => {
	vi.useFakeTimers();
	localStorage.clear();
	getMock.mockReset().mockResolvedValue({ session: conv('a'), messages: [], view: null });
	sendMock.mockReset();
	createMock.mockReset();
	(listSessionPage as ReturnType<typeof vi.fn>).mockReset().mockResolvedValue({ sessions: [] });
	(listSessionEvents as ReturnType<typeof vi.fn>).mockReset().mockResolvedValue({ events: [], next_after_seq: 0 });
});
afterEach(() => {
	vi.useRealTimers();
	vi.restoreAllMocks();
});

const ctrlFor = (user: string | undefined = 'u1') => new SessionController('p', undefined, user);

describe('follow-up drafts (IMM-2596)', () => {
	it('a draft survives leaving the session and coming back, even a new controller (a reload)', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'half a thought';
		c.closeSession();
		expect(c.followUp).toBe('');
		c.openSession(conv('a'));
		expect(c.followUp).toBe('half a thought');
		c.destroy();
		const reloaded = ctrlFor();
		reloaded.openSession(conv('a'));
		expect(reloaded.followUp).toBe('half a thought');
		reloaded.destroy();
	});

	it('is saved shortly after typing, not on every key', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'h';
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		await vi.advanceTimersByTimeAsync(399);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		await vi.advanceTimersByTimeAsync(2);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('h');
		c.destroy();
	});

	it('is one draft per session and per user', () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'for a';
		c.openSession(conv('b'));
		expect(c.followUp).toBe('');
		c.followUp = 'for b';
		c.openSession(conv('a'));
		expect(c.followUp).toBe('for a');
		c.openSession(conv('b'));
		expect(c.followUp).toBe('for b');
		c.destroy();
		const other = ctrlFor('u2');
		other.openSession(conv('a'));
		expect(other.followUp).toBe('');
		other.destroy();
	});

	it('a typing pause then a switch saves the text to the session it was typed in', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'for a';
		c.openSession(conv('b'));
		await vi.advanceTimersByTimeAsync(1000);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('for a');
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('');
		c.destroy();
	});

	it('clearing the text drops the draft', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'x';
		c.closeSession();
		c.openSession(conv('a'));
		c.followUp = '';
		c.closeSession();
		expect(localStorage.getItem(DRAFTS_KEY)).toBeNull();
	});

	it('a send clears the draft; a failed send keeps it', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		c.followUp = 'hello';
		c.closeSession();
		c.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		expect(c.followUp).toBe('hello');
		sendMock.mockRejectedValueOnce(new Error('network'));
		await c.sendFollowUp();
		expect(c.followUp).toBe('hello');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello');
		sendMock.mockResolvedValueOnce({ id: 'm1', role: 'user', content: 'hello' });
		await c.sendFollowUp();
		expect(c.followUp).toBe('');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		await vi.advanceTimersByTimeAsync(2000);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		c.destroy();
	});

	it('a send does not save its own text as a draft when the save timer was still waiting (IMM-2898)', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello';
		// The save for 'hello' is queued now and fires 400 ms after the last keystroke.
		sendMock.mockResolvedValueOnce({ id: 'm1', role: 'user', content: 'hello' });
		const sending = c.sendFollowUp();
		// The answer comes back before the timer: the old code let the timer run, then saved the text the
		// send cleared.
		await vi.advanceTimersByTimeAsync(500);
		await sending;
		expect(c.followUp).toBe('');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		// ...and nothing comes back later either: no timer holds the sent text any more.
		await vi.advanceTimersByTimeAsync(5000);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		// A message typed after the send is kept, and the sent text is not joined to it.
		c.followUp = 'next';
		await vi.advanceTimersByTimeAsync(500);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('next');
		c.destroy();
	});

	it('a failed send puts the text back in the box and in the draft, when the save timer was still waiting', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello';
		sendMock.mockRejectedValueOnce(new Error('network'));
		const sending = c.sendFollowUp();
		await vi.advanceTimersByTimeAsync(500);
		await sending;
		expect(c.followUp).toBe('hello');
		await vi.advanceTimersByTimeAsync(500);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello');
		c.destroy();
	});

	it('a send that finishes after the user left still clears the draft the leaving saved', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		await vi.advanceTimersByTimeAsync(0);
		c.followUp = 'hello';
		let finish!: (v: unknown) => void;
		sendMock.mockReturnValueOnce(new Promise((r) => (finish = r)));
		const sending = c.sendFollowUp();
		c.closeSession();
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello');
		finish({ id: 'm1' });
		await sending;
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		c.destroy();
	});

	it('a send pending in A does not leak into B\'s draft when the user switches (IMM-2898)', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello A';
		let finish!: (v: unknown) => void;
		sendMock.mockReturnValueOnce(new Promise((r) => (finish = r)));
		const sending = c.sendFollowUp();
		c.closeSession();
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello A');
		c.openSession(conv('b'));
		c.followUp = 'B text';
		c.closeSession();
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('B text');
		await vi.advanceTimersByTimeAsync(1000);
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('B text');
		finish({ id: 'm1' });
		await sending;
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('B text');
		c.destroy();
	});

	it('a send refused after the user left puts its text back in that session\'s draft, and a later close does not reuse it', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello A';
		let fail!: (e: unknown) => void;
		sendMock.mockReturnValueOnce(new Promise((_, rej) => (fail = rej)));
		const sending = c.sendFollowUp();
		c.closeSession();
		c.openSession(conv('b'));
		fail(new Error('network'));
		await sending;
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello A');
		expect(c.followUp).toBe('');
		// The in-flight text is no longer held: B's close saves B's box, not A's text.
		c.followUp = 'B text';
		c.closeSession();
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('B text');
		c.destroy();
	});

	it('a send refused after the user left keeps what the session\'s draft gained since', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello A';
		let fail!: (e: unknown) => void;
		sendMock.mockReturnValueOnce(new Promise((_, rej) => (fail = rej)));
		const sending = c.sendFollowUp();
		c.closeSession();
		c.openSession(conv('a'));
		c.followUp = 'more';
		c.closeSession();
		fail(new Error('network'));
		await sending;
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('more\nhello A');
		c.destroy();
	});

	it('a refused send joins the text typed during the send, after it (IMM-2898)', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'first';
		let fail!: (e: unknown) => void;
		sendMock.mockReturnValueOnce(new Promise((_, rej) => (fail = rej)));
		const sending = c.sendFollowUp();
		c.followUp = 'second';
		fail(new Error('network'));
		await sending;
		expect(c.followUp).toBe('second\nfirst');
		await vi.advanceTimersByTimeAsync(500);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('second\nfirst');
		c.destroy();
	});

	it('an empty box in B saves nothing for B while A\'s send is pending, and after a refusal an emptied box in A stays empty (IMM-2898)', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello A';
		let fail!: (e: unknown) => void;
		sendMock.mockReturnValueOnce(new Promise((_, rej) => (fail = rej)));
		const sending = c.sendFollowUp();
		c.closeSession();
		c.openSession(conv('b'));
		c.closeSession();
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('');
		c.openSession(conv('a'));
		expect(c.followUp).toBe('hello A');
		fail(new Error('network'));
		await sending;
		c.followUp = '';
		c.closeSession();
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		c.destroy();
	});

	it('a save timer firing during a pending send does not drop the stored draft (IMM-2898)', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'hello';
		await vi.advanceTimersByTimeAsync(500);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello');
		c.followUp = 'hello!';
		sendMock.mockReturnValueOnce(new Promise(() => {}));
		void c.sendFollowUp();
		await vi.advanceTimersByTimeAsync(500);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('hello');
		c.destroy();
	});

	it('keeps nothing when the user is unknown', () => {
		const c = new SessionController('p');
		c.openSession(conv('a'));
		c.followUp = 'x';
		c.closeSession();
		expect(localStorage.getItem(DRAFTS_KEY)).toBeNull();
		c.destroy();
	});

	it('a storage that throws leaves typing, switching and sending working', async () => {
		vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followUp = 'typed';
		expect(c.followUp).toBe('typed');
		c.openSession(conv('b'));
		expect(c.followUp).toBe('');
		c.openSession(conv('a'));
		sendMock.mockResolvedValueOnce({ id: 'm1' });
		c.followUp = 'again';
		await c.sendFollowUp();
		expect(c.followUp).toBe('');
		c.destroy();
	});
});

describe('new-session drafts (IMM-2596)', () => {
	it('the first message is kept per user and project and restored by a new controller', async () => {
		const c = ctrlFor();
		c.firstMessage = 'start with this';
		c.destroy();
		expect(loadDraft(newSessionKey('u1', 'p'))).toBe('start with this');
		const again = ctrlFor();
		expect(again.firstMessage).toBe('start with this');
		again.destroy();
		expect(new SessionController('other', undefined, 'u1').firstMessage).toBe('');
		expect(ctrlFor('u2').firstMessage).toBe('');
	});

	it('starting clears it; a failed start keeps it', async () => {
		const c = ctrlFor();
		c.providerID = 'prov';
		c.model = 'm';
		c.firstMessage = 'go';
		await vi.advanceTimersByTimeAsync(500);
		createMock.mockRejectedValueOnce(new Error('no'));
		await c.start();
		expect(c.firstMessage).toBe('go');
		expect(loadDraft(newSessionKey('u1', 'p'))).toBe('go');
		createMock.mockResolvedValueOnce(conv('new'));
		await c.start();
		expect(c.firstMessage).toBe('');
		expect(loadDraft(newSessionKey('u1', 'p'))).toBe('');
		c.destroy();
	});
});

describe('follow-up drafts keep who was mentioned (IMM-2951)', () => {
	const ADA = { id: 'u-ada', name: 'Ada Lovelace' };
	const BEA = { id: 'u-bea', name: 'Bea Shaw' };

	it('a restored draft carries the picks whose @name is still in the text, across a new controller', async () => {
		const c = ctrlFor();
		c.openSession(conv('a'));
		c.followMentions = [ADA, BEA];
		c.followUp = 'hi @Ada Lovelace and @Bea';
		c.closeSession();
		const again = ctrlFor();
		again.openSession(conv('a'));
		expect(again.followUp).toBe('hi @Ada Lovelace and @Bea');
		// Bea's name was cut short after the pick, so she is not mentioned; Ada is.
		expect(again.followMentions).toEqual([ADA]);
	});

	it('a draft saved before mentions were kept loads, with none', () => {
		localStorage.setItem(DRAFTS_KEY, JSON.stringify({ 'u1/s/a': { t: 'old @Ada Lovelace', at: Date.now() } }));
		const c = ctrlFor();
		c.openSession(conv('a'));
		expect(c.followUp).toBe('old @Ada Lovelace');
		expect(c.followMentions).toEqual([]);
	});

	it('ignores malformed mention data in the store', () => {
		localStorage.setItem(DRAFTS_KEY, JSON.stringify({ 'u1/s/a': { t: 'x @Ada Lovelace', at: Date.now(), m: [{ id: 1 }, null, 'z', ADA] } }));
		expect(loadDraftMentions(followUpKey('u1', 'a'))).toEqual([ADA]);
		localStorage.setItem(DRAFTS_KEY, JSON.stringify({ 'u1/s/a': { t: 'x', at: Date.now(), m: 'nope' } }));
		expect(loadDraftMentions(followUpKey('u1', 'a'))).toEqual([]);
	});

	it('saves no mention list for a draft without picks, and reads the legacy key', () => {
		saveDraft('u1/s/a', 'plain');
		expect(JSON.parse(localStorage.getItem(DRAFTS_KEY)!)['u1/s/a']).not.toHaveProperty('m');
		localStorage.setItem(DRAFTS_KEY, JSON.stringify({ 'u1/c/b': { t: 'x @Ada Lovelace', at: Date.now(), m: [ADA] } }));
		expect(loadDraftMentions(followUpKey('u1', 'b'))).toEqual([ADA]);
		expect(loadDraftMentions(null)).toEqual([]);
	});
});
