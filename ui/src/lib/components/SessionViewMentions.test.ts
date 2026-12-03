import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, waitFor } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionPage, listParticipants, listProjectProviders, markSessionRead, type Session } from '$lib/api';
import type { SessionController } from '$lib/components/sessions/sessionController.svelte';
import SessionView from './SessionView.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import type { ParticipantsController } from '$lib/components/sessions/participants.svelte';
import type { Me, Organization } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	getSession: vi.fn(),
	listSessionEvents: vi.fn(),
	listParticipants: vi.fn(),
	markSessionRead: vi.fn(),
	listUsers: vi.fn(async () => [])
}));

afterEach(cleanup);

beforeEach(() => {
	const conv = { id: 'c1', title: 'c1', status: 'idle', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [], next_cursor: null } as never);
	vi.mocked(listProjectProviders).mockResolvedValue({ providers: [], default: null } as never);
	vi.mocked(getSession).mockResolvedValue({ session: conv, messages: [], view: null } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
	vi.mocked(listParticipants).mockReset().mockResolvedValue({ participants: [], you: { state: 'joined', can_invite: true, can_manage: false } } as never);
	vi.mocked(markSessionRead).mockResolvedValue(undefined as never);
});

describe('SessionView and @mentions (IMM-2608)', () => {
	it('reads the session people again when a message that mentioned someone is accepted', async () => {
		let ctrl: SessionController | null = null;
		render(SessionView, {
			props: {
				id: 'c1',
				projectID: 'p',
				projectSlug: 'research',
				organization: 'o',
				meID: 'u-me',
				get ctrl() {
					return ctrl;
				},
				set ctrl(v: SessionController | null) {
					ctrl = v;
				}
			}
		});
		await waitFor(() => expect(listParticipants).toHaveBeenCalledTimes(1));
		expect(ctrl).not.toBeNull();
		ctrl!.onMentioned?.();
		await waitFor(() => expect(listParticipants).toHaveBeenCalledTimes(2));
	});
});

describe('SessionView and a personal organization (IMM-2739)', () => {
	const org = (slug: string, personal: boolean) => ({ id: `id-${slug}`, slug, name: slug, personal, created_at: '', updated_at: '' }) as Organization;
	const meWith = (roles: Me['roles']) => ({ id: 'u-me', name: 'Me', email: '', avatar: '', roles, multiple_organizations: true }) as Me;
	const owner = meWith([{ role: 'Organization Owner', domain: 'org:id-o' }]);
	const contributor = meWith([{ role: 'Contributor', domain: 'p' }]);
	async function people(orgs: Organization[], me: Me | null) {
		orgSelection.organizations = orgs;
		let part: ParticipantsController | null = null;
		render(SessionView, {
			props: {
				id: 'c1',
				projectID: 'p',
				projectSlug: 'research',
				organization: 'o',
				meID: 'u-me',
				me,
				get participants() {
					return part;
				},
				set participants(v: ParticipantsController | null) {
					part = v;
				}
			}
		});
		await waitFor(() => expect(part).not.toBeNull());
		return part! as ParticipantsController;
	}

	it('lets the personal organization owner add newcomers to the project', async () => {
		const part = await people([org('o', true)], owner);
		await waitFor(() => expect(part.addToProjectIn).toBe('o'));
	});

	it('does not offer it to a member who cannot bind there', async () => {
		const part = await people([org('o', true)], contributor);
		await Promise.resolve();
		expect(part.addToProjectIn).toBe('');
	});

	it('does not offer it before the user is known', async () => {
		const part = await people([org('o', true)], null);
		await Promise.resolve();
		expect(part.addToProjectIn).toBe('');
	});

	it('does not for a team organization, whoever asks', async () => {
		const part = await people([org('o', false)], owner);
		await Promise.resolve();
		expect(part.addToProjectIn).toBe('');
	});
});
