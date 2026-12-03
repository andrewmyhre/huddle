import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import AdminDirectory from './AdminDirectory.svelte';
import {
	ApiError,
	listDirectoryOrganizationMembers,
	listDirectoryOrganizations,
	listDirectoryProjectMembers,
	listDirectoryProjects,
	listDirectorySessionParticipants,
	listDirectorySessions,
	type DirectoryOrganization,
	type DirectoryProject,
	type DirectorySession
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listDirectoryOrganizations: vi.fn(),
		listDirectoryOrganizationMembers: vi.fn(),
		listDirectoryProjects: vi.fn(),
		listDirectoryProjectMembers: vi.fn(),
		listDirectorySessions: vi.fn(),
		listDirectorySessionParticipants: vi.fn()
	};
});

const orgsMock = vi.mocked(listDirectoryOrganizations);
const orgMembersMock = vi.mocked(listDirectoryOrganizationMembers);
const projectsMock = vi.mocked(listDirectoryProjects);
const projectMembersMock = vi.mocked(listDirectoryProjectMembers);
const sessionsMock = vi.mocked(listDirectorySessions);
const participantsMock = vi.mocked(listDirectorySessionParticipants);

const ORG1 = '11111111-1111-4111-8111-111111111111';
const ORG2 = '22222222-2222-4222-8222-222222222222';
const PROJ = '33333333-3333-4333-8333-333333333333';
const SESS = '44444444-4444-4444-8444-444444444444';
const at = '2026-03-04T05:06:07Z';

// Two organizations that share a name: the personal-organization case.
const org = (id: string, slug: string, members: number, projects = 1): DirectoryOrganization => ({ id, slug, name: 'Personal', createdAt: at, projectCount: projects, memberCount: members });
const project = (over: Partial<DirectoryProject> = {}): DirectoryProject => ({
	id: PROJ,
	name: 'Notes',
	organizationId: ORG1,
	organizationName: 'Personal',
	organizationSlug: 'alice',
	createdAt: at,
	memberCount: 2,
	sessionCount: 3,
	...over
});
const session = (over: Partial<DirectorySession> = {}): DirectorySession => ({
	id: SESS,
	title: 'Fix the bug',
	state: 'running',
	projectId: PROJ,
	projectName: 'Notes',
	organizationId: ORG1,
	organizationName: 'Personal',
	organizationSlug: 'alice',
	createdBy: 'sub-alice',
	createdByName: 'Alice',
	createdAt: at,
	lastActivityAt: '2026-03-05T05:06:07Z',
	...over
});
const page = <T>(rows: T[], nextCursor: string | null = null) => ({ rows, nextCursor });

beforeEach(() => {
	vi.clearAllMocks();
	orgsMock.mockResolvedValue(page([org(ORG2, 'bob', 5), org(ORG1, 'alice', 2)]));
	projectsMock.mockResolvedValue(page([project()]));
	sessionsMock.mockResolvedValue(page([session()]));
	orgMembersMock.mockResolvedValue(page([{ user: 'sub-alice', name: 'Alice', role: 'Organization Owner' }]));
	projectMembersMock.mockResolvedValue(page([{ user: 'sub-bob', role: 'Contributor' }]));
	participantsMock.mockResolvedValue(page([{ user: 'sub-alice', name: 'Alice', role: 'owner', state: 'joined' }]));
});
afterEach(cleanup);

const bodyRows = () => screen.getAllByRole('row').slice(1);
const memberColumn = () => bodyRows().map((r) => within(r).getAllByRole('cell')[4]?.textContent?.trim());

describe('AdminDirectory (IMM-2931)', () => {
	it('lists every organization as a sortable table, linking each to its page, and starts on Organizations', async () => {
		render(AdminDirectory);
		const links = await screen.findAllByRole('link', { name: 'Personal' });
		expect(links.map((l) => l.getAttribute('href')).sort()).toEqual(['/orgs/alice', '/orgs/bob']);
		expect(orgsMock).toHaveBeenCalledTimes(1);
		expect(projectsMock).not.toHaveBeenCalled();
		expect(screen.getByRole('tab', { name: 'Organizations' }).getAttribute('aria-selected')).toBe('true');
	});

	it('sorts on a column in both directions, and ties (two "Personal") keep a stable id order', async () => {
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		// Default: by name, both "Personal", so the id decides: ORG1 (alice) before ORG2 (bob).
		expect(bodyRows().map((r) => within(r).getAllByRole('cell')[2].textContent)).toEqual(['alice', 'bob']);
		const members = screen.getByRole('button', { name: /^Members/ });
		await fireEvent.click(members);
		expect(members.closest('th')?.getAttribute('aria-sort')).toBe('ascending');
		expect(memberColumn()).toEqual(['2', '5']);
		await fireEvent.click(members);
		expect(members.closest('th')?.getAttribute('aria-sort')).toBe('descending');
		expect(memberColumn()).toEqual(['5', '2']);
		// The name header is not the sorted one now.
		expect(screen.getByRole('button', { name: /^Name/ }).closest('th')?.getAttribute('aria-sort')).toBe('none');
	});

	it('expands a row to show its members, and loads more of them on request', async () => {
		orgMembersMock.mockResolvedValueOnce(page([{ user: 'sub-alice', name: 'Alice', role: 'Organization Owner' }], 'cur-2'));
		orgMembersMock.mockResolvedValueOnce(page([{ user: 'sub-bob', role: 'Organization Admin' }]));
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		const toggles = screen.getAllByRole('button', { name: /^Show members of/ });
		expect(orgMembersMock).not.toHaveBeenCalled();
		await fireEvent.click(toggles[0]);
		expect(await screen.findByText('Alice')).toBeTruthy();
		expect(orgMembersMock).toHaveBeenCalledWith(undefined, ORG1, undefined);
		expect(screen.getByText('Organization Owner')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Load more members' }));
		// A person with no display name is shown by subject.
		expect(await screen.findByText('sub-bob')).toBeTruthy();
		expect(orgMembersMock).toHaveBeenLastCalledWith(undefined, ORG1, 'cur-2');
		expect(screen.getByText('Alice')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Load more members' })).toBeNull();
		// Collapsing hides them.
		await fireEvent.click(screen.getByRole('button', { name: /^Hide members of/ }));
		expect(screen.queryByText('Alice')).toBeNull();
	});

	it('loads the next page of organizations with the cursor and appends it', async () => {
		orgsMock.mockResolvedValueOnce(page([org(ORG1, 'alice', 2)], 'next-1'));
		orgsMock.mockResolvedValueOnce(page([org(ORG2, 'bob', 5)]));
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		expect(bodyRows()).toHaveLength(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Load more organizations' }));
		await waitFor(() => expect(bodyRows()).toHaveLength(2));
		expect(orgsMock).toHaveBeenLastCalledWith(undefined, 'next-1');
		expect(screen.queryByRole('button', { name: 'Load more organizations' })).toBeNull();
	});

	it('shows projects on their own tab, loaded on first open, linked to the project and its organization', async () => {
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		await fireEvent.click(screen.getByRole('tab', { name: 'Projects' }));
		const link = await screen.findByRole('link', { name: 'Notes' });
		expect(link.getAttribute('href')).toBe(`/projects/${PROJ}`);
		expect(screen.getByRole('link', { name: 'Personal' }).getAttribute('href')).toBe('/orgs/alice');
		await fireEvent.click(screen.getByRole('tab', { name: 'Organizations' }));
		await fireEvent.click(screen.getByRole('tab', { name: 'Projects' }));
		expect(projectsMock).toHaveBeenCalledTimes(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Show members of Notes' }));
		expect(await screen.findByText('sub-bob')).toBeTruthy();
		expect(projectMembersMock).toHaveBeenCalledWith(undefined, PROJ, undefined);
	});

	it('shows sessions with state and creator, links them, expands to participants and filters by state', async () => {
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		await fireEvent.click(screen.getByRole('tab', { name: 'Sessions' }));
		const link = await screen.findByRole('link', { name: 'Fix the bug' });
		expect(link.getAttribute('href')).toBe(`/?session=${SESS}`);
		expect(within(screen.getByRole('table')).getByText('running')).toBeTruthy();
		expect(screen.getByText('Alice')).toBeTruthy();
		expect(sessionsMock).toHaveBeenLastCalledWith(undefined, undefined, {});
		await fireEvent.click(screen.getByRole('button', { name: 'Show participants of Fix the bug' }));
		expect(await screen.findByText('owner, joined')).toBeTruthy();
		expect(participantsMock).toHaveBeenCalledWith(undefined, SESS, undefined);
		sessionsMock.mockResolvedValueOnce(page([session({ id: '55555555-5555-4555-8555-555555555555', title: 'Other', state: 'failed' })]));
		await fireEvent.change(screen.getByLabelText('State'), { target: { value: 'failed' } });
		expect(await screen.findByRole('link', { name: 'Other' })).toBeTruthy();
		expect(sessionsMock).toHaveBeenLastCalledWith(undefined, undefined, { state: 'failed' });
		expect(screen.queryByRole('link', { name: 'Fix the bug' })).toBeNull();
	});

	it('says so when there is nothing, and shows the server text on a refusal', async () => {
		orgsMock.mockResolvedValueOnce(page([]));
		render(AdminDirectory);
		expect(await screen.findByText('There are no organizations.')).toBeTruthy();
		projectsMock.mockRejectedValueOnce(new ApiError(403, 'x', { type: 'about:blank', status: 403, title: 'Forbidden', detail: 'nope, not you' }));
		await fireEvent.click(screen.getByRole('tab', { name: 'Projects' }));
		expect((await screen.findByRole('alert')).textContent).toContain('nope, not you');
	});

	it('shows a failed expand in the row, not on the page', async () => {
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		orgMembersMock.mockRejectedValueOnce(new ApiError(404, 'x', { type: 'about:blank', status: 404, title: 'Not Found', detail: '' }));
		await fireEvent.click(screen.getAllByRole('button', { name: /^Show members of/ })[0]);
		expect((await screen.findByRole('alert')).textContent).toBe('That no longer exists.');
	});

	const boom = () => new ApiError(500, 'x', { type: 'about:blank', status: 500, title: 'Server Error', detail: 'it broke' });

	it('retries a failed first page of a tab', async () => {
		orgsMock.mockReset();
		orgsMock.mockRejectedValueOnce(boom());
		orgsMock.mockResolvedValueOnce(page([org(ORG1, 'alice', 2)]));
		render(AdminDirectory);
		expect((await screen.findByRole('alert')).textContent).toContain('it broke');
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		expect(await screen.findByRole('link', { name: 'Personal' })).toBeTruthy();
		expect(screen.queryByRole('alert')).toBeNull();
		expect(orgsMock).toHaveBeenNthCalledWith(2, undefined, undefined);
	});

	it('retries a failed Load more with the same cursor, keeping the rows already shown', async () => {
		orgsMock.mockReset();
		orgsMock.mockResolvedValueOnce(page([org(ORG1, 'alice', 2)], 'next-1'));
		orgsMock.mockRejectedValueOnce(boom());
		orgsMock.mockResolvedValueOnce(page([org(ORG2, 'bob', 5)]));
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		await fireEvent.click(screen.getByRole('button', { name: 'Load more organizations' }));
		await screen.findByRole('alert');
		expect(bodyRows()).toHaveLength(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await waitFor(() => expect(bodyRows()).toHaveLength(2));
		expect(orgsMock).toHaveBeenLastCalledWith(undefined, 'next-1');
		expect(screen.queryByRole('alert')).toBeNull();
	});

	it('retries a failed expand, first page and Load more, in the row', async () => {
		orgMembersMock.mockReset();
		orgMembersMock.mockRejectedValueOnce(boom());
		orgMembersMock.mockResolvedValueOnce(page([{ user: 'sub-alice', name: 'Alice', role: 'Owner' }], 'm-2'));
		orgMembersMock.mockRejectedValueOnce(boom());
		orgMembersMock.mockResolvedValueOnce(page([{ user: 'sub-bob', role: 'Admin' }]));
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		await fireEvent.click(screen.getAllByRole('button', { name: /^Show members of/ })[0]);
		await screen.findByRole('alert');
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		expect(await screen.findByText('Alice')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Load more members' }));
		await screen.findByRole('alert');
		expect(screen.getByText('Alice')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		expect(await screen.findByText('sub-bob')).toBeTruthy();
		expect(orgMembersMock).toHaveBeenLastCalledWith(undefined, ORG1, 'm-2');
	});

	it('shows the newest state filter even when it changes while an earlier load is in flight', async () => {
		render(AdminDirectory);
		await screen.findAllByRole('link', { name: 'Personal' });
		let releaseFirst: (v: { rows: DirectorySession[]; nextCursor: string | null }) => void = () => {};
		sessionsMock.mockReset();
		sessionsMock.mockImplementationOnce(() => new Promise((r) => (releaseFirst = r)));
		sessionsMock.mockResolvedValueOnce(page([session({ id: '55555555-5555-4555-8555-555555555555', title: 'Failed one', state: 'failed' })]));
		await fireEvent.click(screen.getByRole('tab', { name: 'Sessions' }));
		await fireEvent.change(screen.getByLabelText('State'), { target: { value: 'failed' } });
		expect(await screen.findByRole('link', { name: 'Failed one' })).toBeTruthy();
		// The slow first load lands late and must not replace the newer rows.
		releaseFirst(page([session({ title: 'Stale any' })]));
		await new Promise((r) => setTimeout(r, 0));
		expect(screen.queryByRole('link', { name: 'Stale any' })).toBeNull();
		expect(screen.getByRole('link', { name: 'Failed one' })).toBeTruthy();
		expect(sessionsMock).toHaveBeenLastCalledWith(undefined, undefined, { state: 'failed' });
	});
});
