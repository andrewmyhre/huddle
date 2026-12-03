import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import { listUsers, type SessionMessage } from '$lib/api';
import { userDirectory } from '$lib/userDirectory.svelte';

vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), listUsers: vi.fn() }));

afterEach(cleanup);

const msg = (text: string, mentions?: string[]): SessionMessage =>
	({ n: 1, message: text, prompt_id: 'p', turn_id: 't', sent_at: '2026-11-18T00:00:00Z', completed_at: '2026-11-18T00:00:30Z', success: true, created_by: 'u-me', queued: false, consumed_at: null, fresh: false, mentions }) as unknown as SessionMessage;

beforeEach(() => {
	userDirectory.clear();
	vi.mocked(listUsers).mockReset();
	vi.mocked(listUsers).mockImplementation(async (_c, subjects) =>
		[{ subject: 'u-ada', name: 'Ada Lovelace' }].filter((u) => subjects.includes(u.subject))
	);
});

const chips = (c: HTMLElement) => [...c.querySelectorAll('li[data-type="user"] .mention')].map((x) => x.textContent);

describe('mentions in the stream (IMM-2608)', () => {
	it('shows the @name of a mentioned person as a chip, once the directory knows the name', async () => {
		const { container } = render(SessionStream, { entries: sessionStream([msg('hi @Ada Lovelace, ready?', ['u-ada'])], [], false) });
		await waitFor(() => expect(chips(container)).toEqual(['@Ada Lovelace']));
		expect(container.querySelector('li[data-type="user"] .prose')?.textContent).toContain('hi @Ada Lovelace, ready?');
	});

	it('chips a name with a quote in it, through the real markdown and sanitiser', async () => {
		vi.mocked(listUsers).mockImplementation(async (_c, subjects) => [{ subject: 'u-q', name: 'Ann "Bo" Lee' }].filter((u) => subjects.includes(u.subject)));
		const { container } = render(SessionStream, { entries: sessionStream([msg('hi @Ann "Bo" Lee, ok', ['u-q'])], [], false) });
		await waitFor(() => expect(chips(container)).toEqual(['@Ann "Bo" Lee']));
	});

	it('marks nothing in a message that carries no mentions, even when it types an @name', async () => {
		const { container } = render(SessionStream, { entries: sessionStream([msg('hi @Ada Lovelace')], [], false) });
		await waitFor(() => expect(listUsers).toHaveBeenCalled());
		expect(chips(container)).toEqual([]);
	});

	it('marks only the people the message mentioned', async () => {
		const { container } = render(SessionStream, { entries: sessionStream([msg('@Ada Lovelace @Bob', ['u-ada'])], [], false) });
		await waitFor(() => expect(chips(container)).toEqual(['@Ada Lovelace']));
	});

	it('does not chip an assistant message', async () => {
		const { container } = render(SessionStream, { entries: sessionStream([], [{ seq: 1, kind: 'message', received_at: '2026-11-18T00:00:01Z', event: { agent_event: { agent_id: 'a', message: { text: '@Ada Lovelace' } } } } as never], false) });
		await waitFor(() => expect(container.querySelector('.prose')).toBeTruthy());
		expect(container.querySelector('.mention')).toBeNull();
	});
});
