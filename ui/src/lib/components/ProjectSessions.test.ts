import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, cleanup, within } from '@testing-library/svelte';
import ProjectSessions from './ProjectSessions.svelte';
import { getMe, listSessionPage, resumeSession, dismissSession, ApiError, type Session, type Me, type Project } from '$lib/api';
import { goto } from '$app/navigation';
import { projectPageHref } from '$lib/routing';

const PID = '11111111-1111-4111-8111-111111111111';
vi.mock('$app/navigation', () => ({ goto: vi.fn(), beforeNavigate: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({
	...((await importOriginal()) as Record<string, unknown>),
	getMe: vi.fn(),
	listSessionPage: vi.fn(),
	resumeSession: vi.fn(),
	dismissSession: vi.fn()
}));

const ORG = '22222222-2222-4222-8222-222222222222';
const project = { id: PID, name: 'Research', slug: 'research', organization_slug: 'default', organization_id: ORG } as Project;
const as = (role: string, domain = PID): Me => ({ id: 'u', roles: [{ role, domain }] }) as unknown as Me;
const conv = (id: string, status: string, title: string): Session =>
	({ id, status, title, project_id: PID, updated_at: '2026-11-21T10:00:00Z' }) as Session;
const A = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa';
const B = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb';
const C = 'cccccccc-cccc-4ccc-8ccc-cccccccccccc';
const D = 'dddddddd-dddd-4ddd-8ddd-dddddddddddd';

beforeEach(() => {
	cleanup();
	// A fixed clock, a little after the fixtures' updated_at, so the failed window (IMM-2647) is not a function of today.
	vi.useFakeTimers({ toFake: ['Date'], now: Date.parse('2026-11-21T12:00:00Z') });
	vi.mocked(goto).mockReset();
	vi.mocked(getMe).mockReset();
	vi.mocked(getMe).mockResolvedValue(as('Contributor'));
	vi.mocked(listSessionPage).mockReset();
	vi.mocked(resumeSession).mockReset();
	vi.mocked(dismissSession).mockReset();
});

describe('project sessions list (IMM-2553)', () => {
	it('builds the project page path from the slug', () => {
		expect(projectPageHref(project)).toBe('/projects/research?org=default');
	});

	it('lists active and closed sessions in their own groups', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha'), conv(B, 'stopped', 'Beta')] });
		render(ProjectSessions, { project });
		await screen.findByRole('region', { name: 'Active sessions' });
		const active = screen.getByRole('region', { name: 'Active sessions' });
		const closed = screen.getByRole('region', { name: 'Closed sessions' });
		expect(active.textContent).toContain('Alpha');
		expect(active.textContent).not.toContain('Beta');
		expect(closed.textContent).toContain('Beta');
		expect(listSessionPage).toHaveBeenCalledWith(undefined, PID);
	});

	it('opening an active session goes to the Sessions page with it selected', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'running', 'Alpha')] });
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: /Alpha/ }));
		await waitFor(() => expect(goto).toHaveBeenCalledWith(`/?session=${A}`));
	});

	it('resumes a stopped session, then opens it on the Sessions page', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'stopped', 'Beta')] });
		let resumed = false;
		vi.mocked(resumeSession).mockImplementation(async () => {
			resumed = true;
			return {} as never;
		});
		vi.mocked(goto).mockImplementation(async () => {
			expect(resumed).toBe(true);
		});
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: /Beta/ }));
		await waitFor(() => expect(goto).toHaveBeenCalledWith(`/?session=${B}`));
		expect(resumeSession).toHaveBeenCalledWith(expect.anything(), PID, B);
	});

	it('an active session is opened without a resume', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha')] });
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: /Alpha/ }));
		await waitFor(() => expect(goto).toHaveBeenCalled());
		expect(resumeSession).not.toHaveBeenCalled();
	});

	it('a refused resume (409) says why on its row and stays on the page', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'stopped', 'Beta')] });
		vi.mocked(resumeSession).mockRejectedValue(new ApiError(409, 'POST', { detail: 'single-reply session cannot be resumed' } as never));
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: /Beta/ }));
		expect((await screen.findByRole('alert')).textContent).toContain('cannot be resumed');
		expect(goto).not.toHaveBeenCalled();
	});

	// IMM-2618: a failed session stays in Active with its state and opens read-only; it does not try to resume.
	it('a failed session is listed as Active and opens without a resume', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'failed', 'Broken')] });
		render(ProjectSessions, { project });
		const row = (await screen.findByRole('button', { name: /^Broken/ })) as HTMLButtonElement;
		expect(row.disabled).toBe(false);
		expect(row.textContent).toContain('Failed');
		expect(row.textContent).toContain('read only');
		expect(within(screen.getByRole('region', { name: 'Active sessions' })).getByText('Broken')).toBeTruthy();
		await fireEvent.click(row);
		expect(resumeSession).not.toHaveBeenCalled();
		await waitFor(() => expect(goto).toHaveBeenCalledWith(`/?session=${B}`));
	});

	it('says Starting, not running, for a session whose harness has not connected (IMM-2722)', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({
			sessions: [{ ...conv(A, 'running', 'Booting'), starting: true } as Session, conv(B, 'running', 'Busy')]
		});
		render(ProjectSessions, { project });
		const booting = (await screen.findByRole('button', { name: /^Booting/ })) as HTMLButtonElement;
		expect(booting.textContent).toContain('Starting');
		expect(booting.textContent).not.toContain('running');
		expect((screen.getByRole('button', { name: /^Busy/ }) as HTMLButtonElement).textContent).toContain('running');
	});

	it('says why a failed session failed when it is known, and moves a dismissed one to Closed', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({
			sessions: [
				{ ...conv(A, 'failed', 'Out of memory'), summary: { errors: ['kube: harness pod failed: OOMKilled exit 137'] } } as never,
				{ ...conv(B, 'failed', 'Put away'), dismissed: true } as never,
				{ ...conv(C, 'interrupted', 'Restarted') } as never
			]
		});
		render(ProjectSessions, { project });
		await screen.findByRole('button', { name: /^Out of memory/ });
		const active = within(screen.getByRole('region', { name: 'Active sessions' }));
		const closed = within(screen.getByRole('region', { name: 'Closed sessions' }));
		expect(active.getByRole('button', { name: /^Out of memory/ }).textContent).toContain('Failed: out of memory');
		expect(active.getByRole('button', { name: /^Restarted/ }).textContent).toContain('interrupted');
		expect(active.queryByText('Put away')).toBeNull();
		expect(closed.getByText('Put away')).toBeTruthy();
	});

	// IMM-2618: the same Dismiss as the dashboard's, so a failed row is never listed without a way to retire it.
	it('Dismiss on a failed or interrupted Active row moves it to Closed, in its project', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha'), conv(B, 'failed', 'Broken'), conv(C, 'interrupted', 'Restarted')] });
		vi.mocked(dismissSession).mockResolvedValue({} as never);
		render(ProjectSessions, { project });
		await screen.findByText('Broken');
		expect(screen.queryByRole('button', { name: 'Dismiss Alpha' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Dismiss Broken' }));
		await waitFor(() => expect(dismissSession).toHaveBeenCalledWith(expect.anything(), PID, B));
		const closed = within(screen.getByRole('region', { name: 'Closed sessions' }));
		await waitFor(() => expect(closed.getByText('Broken')).toBeTruthy());
		expect(within(screen.getByRole('region', { name: 'Active sessions' })).queryByText('Broken')).toBeNull();
		expect(screen.getByRole('button', { name: 'Dismiss Restarted' })).toBeTruthy();
		// A closed row offers no Dismiss.
		expect(screen.queryByRole('button', { name: 'Dismiss Broken' })).toBeNull();
	});

	it('Dismiss says why it failed on the row and keeps the row Active; a caller who cannot stop gets no button', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'failed', 'Broken')] });
		vi.mocked(dismissSession).mockRejectedValue(new ApiError(409, 'POST', undefined));
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: 'Dismiss Broken' }));
		expect((await screen.findByRole('alert')).textContent).toContain('cannot be dismissed');
		expect(within(screen.getByRole('region', { name: 'Active sessions' })).getByText('Broken')).toBeTruthy();
		cleanup();
		vi.mocked(getMe).mockResolvedValue(as('Secrets Manager'));
		render(ProjectSessions, { project });
		await screen.findByText('Broken');
		expect(screen.queryByRole('button', { name: 'Dismiss Broken' })).toBeNull();
	});

	describe('failed and interrupted sessions older than 24 hours (IMM-2647)', () => {
		const aged = (id: string, status: string, title: string, updated_at: string) => ({ ...conv(id, status, title), updated_at }) as Session;

		it('lists a failure from 1 hour ago as Active and one from 25 hours ago only in Closed', async () => {
			vi.mocked(listSessionPage).mockResolvedValue({
				sessions: [aged(A, 'failed', 'Recent', '2026-11-21T11:00:00Z'), aged(B, 'failed', 'Old', '2026-11-20T11:00:00Z'), aged(C, 'interrupted', 'Old interrupted', '2026-11-20T11:00:00Z')]
			});
			render(ProjectSessions, { project });
			await screen.findByText('Recent');
			const active = within(screen.getByRole('region', { name: 'Active sessions' }));
			const closed = within(screen.getByRole('region', { name: 'Closed sessions' }));
			expect(active.getByText('Recent')).toBeTruthy();
			expect(active.queryByText('Old')).toBeNull();
			expect(closed.getByText('Old')).toBeTruthy();
			expect(closed.getByText('Old interrupted')).toBeTruthy();
			// The old ones are not Dismiss candidates: they are already out of the way.
			expect(screen.queryByRole('button', { name: 'Dismiss Old' })).toBeNull();
		});

		it('keeps an open session Active however long ago it was updated', async () => {
			vi.mocked(listSessionPage).mockResolvedValue({ sessions: [aged(A, 'idle', 'Ancient idle', '2026-01-01T00:00:00Z')] });
			render(ProjectSessions, { project });
			await screen.findByText('Ancient idle');
			expect(within(screen.getByRole('region', { name: 'Active sessions' })).getByText('Ancient idle')).toBeTruthy();
		});
	});

	describe('Dismiss all (IMM-2647)', () => {
		const rows = () => [conv(A, 'idle', 'Alpha'), conv(B, 'failed', 'Broken'), conv(C, 'interrupted', 'Restarted')];

		it('asks twice, then dismisses exactly the failed and interrupted Active rows, and leaves the idle one', async () => {
			vi.mocked(listSessionPage).mockResolvedValue({ sessions: rows() });
			vi.mocked(dismissSession).mockResolvedValue({} as never);
			render(ProjectSessions, { project });
			await screen.findByText('Broken');
			await fireEvent.click(screen.getByRole('button', { name: 'Dismiss all (2)' }));
			expect(dismissSession).not.toHaveBeenCalled();
			await fireEvent.click(screen.getByRole('button', { name: 'Keep them' }));
			expect(dismissSession).not.toHaveBeenCalled();
			await fireEvent.click(screen.getByRole('button', { name: 'Dismiss all (2)' }));
			await fireEvent.click(screen.getByRole('button', { name: 'Yes, dismiss all 2' }));
			await waitFor(() => expect(dismissSession).toHaveBeenCalledTimes(2));
			expect(vi.mocked(dismissSession).mock.calls.map((c) => c[2]).sort()).toEqual([B, C].sort());
			const active = within(screen.getByRole('region', { name: 'Active sessions' }));
			await waitFor(() => expect(active.queryByText('Broken')).toBeNull());
			expect(active.getByText('Alpha')).toBeTruthy();
			expect(screen.queryByRole('button', { name: /^Dismiss all/ })).toBeNull();
		});

		it('dismisses the rows the question named, not a failed row that was listed after the first tap', async () => {
			vi.mocked(listSessionPage).mockResolvedValue({ sessions: rows(), next_cursor: 'c1' });
			vi.mocked(listSessionPage).mockResolvedValueOnce({ sessions: rows(), next_cursor: 'c1' }).mockResolvedValueOnce({ sessions: [conv(D, 'failed', 'Late')] });
			vi.mocked(dismissSession).mockResolvedValue({} as never);
			render(ProjectSessions, { project });
			await screen.findByText('Broken');
			await fireEvent.click(screen.getByRole('button', { name: 'Dismiss all (2)' }));
			await fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
			await screen.findByText('Late');
			await fireEvent.click(screen.getByRole('button', { name: 'Yes, dismiss all 2' }));
			await waitFor(() => expect(dismissSession).toHaveBeenCalledTimes(2));
			expect(vi.mocked(dismissSession).mock.calls.map((c) => c[2]).sort()).toEqual([B, C].sort());
		});

		it('says how many could not be dismissed, once, and keeps those rows Active', async () => {
			vi.mocked(listSessionPage).mockResolvedValue({ sessions: rows() });
			vi.mocked(dismissSession).mockImplementation(async (_c, _p, id) => {
				if (id === C) throw new ApiError(409, 'POST', undefined);
				return {} as never;
			});
			render(ProjectSessions, { project });
			await screen.findByText('Broken');
			await fireEvent.click(screen.getByRole('button', { name: 'Dismiss all (2)' }));
			await fireEvent.click(screen.getByRole('button', { name: 'Yes, dismiss all 2' }));
			expect((await screen.findByText('1 could not be dismissed')).getAttribute('role')).toBe('alert');
			expect(within(screen.getByRole('region', { name: 'Active sessions' })).getByText('Restarted')).toBeTruthy();
		});

		it('is not offered to a caller who may not dismiss', async () => {
			vi.mocked(getMe).mockResolvedValue(as('Secrets Manager'));
			vi.mocked(listSessionPage).mockResolvedValue({ sessions: rows() });
			render(ProjectSessions, { project });
			await screen.findByText('Broken');
			expect(screen.queryByRole('button', { name: /^Dismiss all/ })).toBeNull();
		});
	});

	it('pages with Load more', async () => {
		vi.mocked(listSessionPage)
			.mockResolvedValueOnce({ sessions: [conv(A, 'idle', 'Alpha')], next_cursor: 'c1' })
			.mockResolvedValueOnce({ sessions: [conv(B, 'idle', 'Beta')] });
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
		expect(await screen.findByText('Beta')).toBeTruthy();
		expect(listSessionPage).toHaveBeenLastCalledWith(undefined, PID, { cursor: 'c1' });
		expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull();
	});

	it('says so when there are none, and when the sessions cannot be read', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] });
		render(ProjectSessions, { project });
		expect(await screen.findByText('This project has no sessions yet.')).toBeTruthy();
		cleanup();
		vi.mocked(listSessionPage).mockRejectedValue(new ApiError(404, 'GET', undefined));
		render(ProjectSessions, { project });
		expect((await screen.findByRole('alert')).textContent).toContain('No such project');
	});
});

describe('who may resume (IMM-2554, the #300 review)', () => {
	it('disables a closed row for a reader without AgentMessages: Create, and says why, while an active one still opens', async () => {
		vi.mocked(getMe).mockResolvedValue(as('Reader'));
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha'), conv(B, 'stopped', 'Beta')] });
		render(ProjectSessions, { project });
		const closed = (await screen.findByRole('button', { name: /Beta/ })) as HTMLButtonElement;
		expect(closed.disabled).toBe(true);
		expect(closed.textContent).toContain('you cannot resume sessions here');
		await fireEvent.click(closed);
		expect(resumeSession).not.toHaveBeenCalled();
		const active = (screen.getByRole('button', { name: /Alpha/ })) as HTMLButtonElement;
		expect(active.disabled).toBe(false);
		await fireEvent.click(active);
		await waitFor(() => expect(goto).toHaveBeenCalledWith(`/?session=${A}`));
	});

	it('leaves a closed row enabled for a Contributor, and when /me cannot be read', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'stopped', 'Beta')] });
		render(ProjectSessions, { project });
		expect(((await screen.findByRole('button', { name: /Beta/ })) as HTMLButtonElement).disabled).toBe(false);
		cleanup();
		vi.mocked(getMe).mockRejectedValue(new ApiError(500, 'GET', undefined));
		render(ProjectSessions, { project });
		expect(((await screen.findByRole('button', { name: /Beta/ })) as HTMLButtonElement).disabled).toBe(false);
	});

	it('counts a role held on the whole organization, and not one held on another organization', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'stopped', 'Beta')] });
		vi.mocked(getMe).mockResolvedValue(as('Organization Manager', `org:${ORG}`));
		render(ProjectSessions, { project });
		expect(((await screen.findByRole('button', { name: /Beta/ })) as HTMLButtonElement).disabled).toBe(false);
		cleanup();
		vi.mocked(getMe).mockResolvedValue(as('Organization Manager', 'org:99999999-9999-4999-8999-999999999999'));
		render(ProjectSessions, { project });
		expect(((await screen.findByRole('button', { name: /Beta/ })) as HTMLButtonElement).disabled).toBe(true);
	});

	it('says "You cannot resume this session." for a 403 the server still answers (a stale /me)', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(B, 'stopped', 'Beta')] });
		vi.mocked(resumeSession).mockRejectedValue(new ApiError(403, 'POST', undefined));
		render(ProjectSessions, { project });
		await fireEvent.click(await screen.findByRole('button', { name: /Beta/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('You cannot resume this session.');
		expect(goto).not.toHaveBeenCalled();
	});
});

describe('New session on the project page (IMM-2795)', () => {
	it('links to the New session form with this project preselected', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha')] });
		render(ProjectSessions, { project });
		const link = await screen.findByRole('link', { name: 'New session' });
		expect(link.getAttribute('href')).toBe(`/?new=1&project=${PID}`);
	});

	it('is there with no sessions too', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] });
		render(ProjectSessions, { project });
		expect((await screen.findByRole('link', { name: 'New session' })).getAttribute('href')).toContain(PID);
	});

	it('is not offered to a reader who may not start sessions', async () => {
		vi.mocked(getMe).mockResolvedValue(as('Reader'));
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha')] });
		render(ProjectSessions, { project });
		await screen.findByRole('region', { name: 'Active sessions' });
		expect(screen.queryByRole('link', { name: 'New session' })).toBeNull();
	});
});

describe('an idle session whose last turn failed (IMM-2867)', () => {
	it('says so on its row, and leaves a plain idle row and a failed one as they were', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({
			sessions: [
				{ ...conv(A, 'idle', 'Alpha'), last_turn_failed: true },
				conv(B, 'idle', 'Beta'),
				{ ...conv(C, 'failed', 'Gamma'), last_turn_failed: true },
				{ ...conv(D, 'running', 'Delta'), last_turn_failed: true }
			]
		});
		render(ProjectSessions, { project });
		await screen.findByRole('region', { name: 'Active sessions' });
		const rowText = (title: string) => screen.getByText(title).closest('button')?.textContent ?? '';
		expect(rowText('Alpha')).toContain('idle, last turn failed');
		expect(rowText('Beta')).not.toContain('last turn failed');
		expect(rowText('Gamma')).toContain('Failed');
		expect(rowText('Gamma')).not.toContain('last turn failed');
		expect(rowText('Delta')).not.toContain('last turn failed');
	});
});

describe('workflow step sessions (IMM-3173)', () => {
	const stepOf = (id: string, seq: number, title: string): Session =>
		({ ...conv(id, 'idle', title), workflow_run: { run_id: 'run-1', workflow_name: 'Issue flow', status: 'running', step_name: `s${seq}`, seq } }) as Session;

	it('groups a run under a line with its name and status, linking to the run, steps in run order', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [stepOf(B, 1, 'Second'), conv(C, 'idle', 'Ordinary'), stepOf(A, 0, 'First')] });
		render(ProjectSessions, { project });
		const head = await screen.findByTestId('run-heading');
		expect(head.textContent).toBe('Issue flow - Running');
		expect(head.getAttribute('href')).toBe('/projects/research?tab=workflows&run=run-1&org=default');
		const group = head.closest('li')!;
		expect(group.textContent!.indexOf('First')).toBeLessThan(group.textContent!.indexOf('Second'));
		expect(group.textContent).not.toContain('Ordinary');
	});

	it('lists a session without workflow_run as an ordinary row', async () => {
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [conv(A, 'idle', 'Alpha')] });
		render(ProjectSessions, { project });
		await screen.findByText('Alpha');
		expect(screen.queryByTestId('run-heading')).toBeNull();
	});
});
