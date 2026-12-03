import { describe, it, expect, vi } from 'vitest';
import { UserDirectory, RETRY_MS, RETRY_ONCE_MS, isToken } from './userDirectory.svelte';
import type { DirectoryUser } from '$lib/api';

// Made-up people only.
const ada: DirectoryUser = { subject: '700000000000000000001', name: 'Ada Example', email: 'ada@example.com' };
const bob: DirectoryUser = { subject: '700000000000000000002', name: 'Bob Example' };
const blank: DirectoryUser = { subject: '700000000000000000003', name: '  ' };
const grace: DirectoryUser = { subject: '700000000000000000004', name: '', email: 'grace.hopper@example.com' };
const unknownSubject = '700000000000000000009';

const settle = async () => {
	for (let i = 0; i < 5; i++) await Promise.resolve();
};

function dir(answer: (s: string[]) => Promise<DirectoryUser[]>, now = () => 0) {
	const lookup = vi.fn(answer);
	return { d: new UserDirectory(lookup, now), lookup };
}

describe('UserDirectory (IMM-2202)', () => {
	it('shows "you", a token as is, a name once resolved, and the raw subject otherwise', async () => {
		const { d } = dir(async () => [ada, bob, blank]);
		expect(d.label(ada.subject)).toBe(ada.subject);
		d.want([ada.subject, bob.subject, blank.subject, 'never-signed-in']);
		await settle();
		expect(d.label(ada.subject)).toBe('Ada Example');
		expect(d.label(ada.subject, ada.subject)).toBe('you');
		expect(d.label(bob.subject, ada.subject)).toBe('Bob Example');
		expect(d.label(blank.subject)).toBe(blank.subject);
		expect(d.label('never-signed-in')).toBe('never-signed-in');
		expect(d.label('token:ci-agent', ada.subject)).toBe('token:ci-agent');
		// A page that has not loaded /me yet passes an empty id: nothing is "you".
		expect(d.label('', '')).toBe('');
	});

	it('gives the email only where the API gave one, with the id when a name is shown', async () => {
		const { d } = dir(async () => [ada, bob, blank]);
		d.want([ada.subject, bob.subject, blank.subject]);
		await settle();
		expect(d.title(ada.subject)).toBe(`ada@example.com · ${ada.subject}`);
		expect(d.title(bob.subject)).toBe(bob.subject);
		expect(d.title(bob.subject)).not.toContain('@');
		expect(d.title(blank.subject)).toBeUndefined();
		expect(d.title('unknown')).toBeUndefined();
	});

	it('asks once per subject, in one batch per tick, never for a token or an empty id, and not again for one not found', async () => {
		const { d, lookup } = dir(async () => [ada]);
		d.want([ada.subject, bob.subject, ada.subject, 'token:ci', '']);
		d.want([bob.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(1);
		expect(lookup.mock.calls[0][0]).toEqual([ada.subject, bob.subject]);
		// Bob was not found; neither is asked again.
		d.want([ada.subject, bob.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(1);
	});

	it('never asks about a subject longer than the route takes, counted in characters, so it cannot fail the batch', async () => {
		const { d, lookup } = dir(async () => []);
		const wide = '\u00e9'.repeat(255);
		const astral = '\u{1F600}'.repeat(255);
		d.want([ada.subject, wide, wide + '\u00e9', astral, astral + '\u{1F600}']);
		await settle();
		expect(lookup.mock.calls[0][0]).toEqual([ada.subject, wide, astral]);
		expect(d.label(wide + '\u00e9')).toBe(wide + '\u00e9');
	});

	it('does not ask again for a subject while its answer is on the way', async () => {
		let release: (u: DirectoryUser[]) => void = () => {};
		const { d, lookup } = dir(() => new Promise((r) => (release = r)));
		d.want([ada.subject]);
		await settle();
		d.want([ada.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(1);
		release([ada]);
		await settle();
		expect(d.label(ada.subject)).toBe('Ada Example');
	});

	it('splits more than 200 subjects into batches the route takes', async () => {
		const { d, lookup } = dir(async () => []);
		d.want(Array.from({ length: 450 }, (_, i) => `s${i}`));
		await settle();
		await settle();
		expect(lookup.mock.calls.map((c) => c[0].length)).toEqual([200, 200, 50]);
	});

	it('after a failure shows raw subjects and waits RETRY_MS before asking again', async () => {
		let t = 1_000;
		let fail = true;
		const { d, lookup } = dir(
			async () => {
				if (fail) throw new Error('500');
				return [ada];
			},
			() => t
		);
		d.want([ada.subject]);
		await settle();
		expect(d.label(ada.subject)).toBe(ada.subject);
		fail = false;
		t += RETRY_MS - 1;
		d.want([ada.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(1);
		t += 1;
		d.want([ada.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(2);
		expect(d.label(ada.subject)).toBe('Ada Example');
	});

	it('after the wait, a new subject is asked about at once', async () => {
		let t = 1_000;
		let fail = true;
		const { d, lookup } = dir(
			async () => {
				if (fail) throw new Error('500');
				return [ada, bob];
			},
			() => t
		);
		d.want([ada.subject]);
		await settle();
		fail = false;
		t += RETRY_MS;
		d.want([ada.subject]);
		await settle();
		d.want([bob.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(3);
		expect(d.label(bob.subject)).toBe('Bob Example');
	});

	it('clear forgets what it knew', async () => {
		const { d, lookup } = dir(async () => [ada]);
		d.want([ada.subject]);
		await settle();
		d.clear();
		expect(d.label(ada.subject)).toBe(ada.subject);
		d.want([ada.subject]);
		await settle();
		expect(lookup).toHaveBeenCalledTimes(2);
	});

	it('knows a token subject by its prefix', () => {
		expect(isToken('token:x')).toBe(true);
		expect(isToken('700000000000000000001')).toBe(false);
	});

	it('author: the viewer as their name with (you), or You, a token as is, the name, the email local part, else "Someone", never the raw id (IMM-2568)', async () => {
		const { d } = dir(async () => [ada, grace]);
		d.want([ada.subject, grace.subject, unknownSubject]);
		await settle();
		expect(d.author(ada.subject, ada.subject)).toBe('Ada Example (you)');
		expect(d.author(ada.subject)).toBe('Ada Example');
		expect(d.author(grace.subject)).toBe('grace.hopper');
		expect(d.author(unknownSubject)).toBe('Someone');
		expect(d.author('token:acme-app')).toBe('token:acme-app');
		// The viewer's own name is unknown (blank here, unknown there): "You", never the email or the raw id.
		expect(d.author(grace.subject, grace.subject)).toBe('You');
		expect(d.author(unknownSubject, unknownSubject)).toBe('You');
		// label() stays lowercase "you" mid-sentence and still shows the raw subject for an unknown one (the Sessions list).
		expect(d.label(ada.subject, ada.subject)).toBe('you');
		expect(d.label(unknownSubject)).toBe(unknownSubject);
	});

	it('retries a failed lookup once, RETRY_ONCE_MS after the failure, and then not again on its own', async () => {
		vi.useFakeTimers();
		try {
			let fail = true;
			const lookup = vi.fn(async () => {
				if (fail) throw new Error('500');
				return [ada];
			});
			const d = new UserDirectory(lookup, () => 0);
			d.want([ada.subject]);
			await vi.advanceTimersByTimeAsync(0);
			expect(lookup).toHaveBeenCalledTimes(1);
			expect(d.author(ada.subject)).toBe('Someone');
			// Not yet: the retry is RETRY_ONCE_MS after the failure.
			await vi.advanceTimersByTimeAsync(RETRY_ONCE_MS - 1);
			expect(lookup).toHaveBeenCalledTimes(1);
			fail = false;
			await vi.advanceTimersByTimeAsync(1);
			expect(lookup).toHaveBeenCalledTimes(2);
			expect(d.author(ada.subject)).toBe('Ada Example');
		} finally {
			vi.useRealTimers();
		}
	});

	it('does not keep retrying a subject that failed its one retry', async () => {
		vi.useFakeTimers();
		try {
			const lookup = vi.fn(async () => {
				throw new Error('500');
			});
			const d = new UserDirectory(lookup, () => 0);
			d.want([ada.subject]);
			await vi.advanceTimersByTimeAsync(RETRY_ONCE_MS);
			expect(lookup).toHaveBeenCalledTimes(2);
			await vi.advanceTimersByTimeAsync(RETRY_ONCE_MS * 10);
			expect(lookup).toHaveBeenCalledTimes(2);
			expect(d.author(ada.subject)).toBe('Someone');
		} finally {
			vi.useRealTimers();
		}
	});
});
