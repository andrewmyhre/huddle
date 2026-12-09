import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { ApiError } from '$lib/api';
import { goto } from '$app/navigation';
import { parseListFilters } from '$lib/sessionFilters';
import { SessionSelection } from '$lib/sessionSelection.svelte';
import { newSessionAsk } from '$lib/sessionsStore.svelte';
import { workflowRunsRegistry } from '$lib/api/workflowRuns';
import SessionsPaneHeader from './SessionsPaneHeader.svelte';

// The + button of the sessions pane (IMM-3172): a menu with New session and Run workflow for a person who may run
// workflows in some project, the plain New session link for everyone else.
vi.mock('$app/state', () => ({ page: { url: new URL('https://huddle.test/') } }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowRunsRegistry: vi.fn() };
});

const runnable = [{ id: 'p-1', name: 'Web', slug: 'web', organization_slug: 'acme' }];
const wf = { id: 'w-1', name: 'Issue flow', inputs: [{ name: 'issue', label: 'Issue id', required: true, description: '' }] };
const runs = { workflows: vi.fn(), start: vi.fn() };

beforeEach(() => {
	vi.clearAllMocks();
	newSessionAsk.pending = false;
	runs.workflows.mockResolvedValue([wf]);
	vi.mocked(workflowRunsRegistry).mockReturnValue(runs as never);
});
afterEach(cleanup);

const show = (o: Record<string, unknown> = {}) =>
	render(SessionsPaneHeader, {
		props: {
			filters: parseListFilters(new URLSearchParams()),
			sort: 'recent',
			rows: [],
			shown: [],
			orgs: [],
			projects: [],
			multiOrg: false,
			selection: new SessionSelection(),
			perms: {},
			...o
		} as never
	});

describe('the + button', () => {
	it('is the plain New session link for someone who cannot run workflows', () => {
		show();
		const link = screen.getByRole('link', { name: 'New session' });
		expect(link.getAttribute('href')).toBe('/?new=1');
		expect(screen.queryByRole('button', { name: 'New' })).toBeNull();
	});

	it('is a menu with New session and Run workflow for someone who can', async () => {
		show({ runnable });
		const plus = screen.getByRole('button', { name: 'New' });
		expect(plus.getAttribute('aria-haspopup')).toBe('menu');
		await fireEvent.click(plus);
		const menu = screen.getByRole('menu', { name: 'New' });
		const items = within(menu).getAllByRole('menuitem');
		expect(items.map((i) => i.textContent)).toEqual(['New session', 'Run workflow']);
		expect(within(menu).getByRole('menuitem', { name: 'New session' }).getAttribute('href')).toBe('/?new=1');
		await fireEvent.click(items[0]);
		expect(newSessionAsk.pending).toBe(true);
		expect(screen.queryByRole('menu', { name: 'New' })).toBeNull();
	});

	it('Run workflow lists the project’s workflows, and starting a run opens its page', async () => {
		runs.start.mockResolvedValue({ id: 'r-9', status: 'pending' });
		show({ runnable });
		await fireEvent.click(screen.getByRole('button', { name: 'New' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Run workflow' }));
		await waitFor(() => expect(runs.workflows).toHaveBeenCalled());
		expect(workflowRunsRegistry).toHaveBeenCalledWith('p-1');
		await fireEvent.click(await screen.findByRole('button', { name: 'Issue flow' }));
		const form = await screen.findByRole('alertdialog');
		await fireEvent.input(within(form).getByLabelText(/Issue id/), { target: { value: 'IMM-7' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', { issue: 'IMM-7' }));
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/projects/web?tab=workflows&run=r-9&org=acme'));
	});

	it('asks for the project only when there are several', async () => {
		show({ runnable: [...runnable, { id: 'p-2', name: 'Docs', slug: 'docs', organization_slug: 'acme' }] });
		await fireEvent.click(screen.getByRole('button', { name: 'New' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Run workflow' }));
		await fireEvent.change(await screen.findByLabelText('Project'), { target: { value: 'p-2' } });
		await waitFor(() => expect(workflowRunsRegistry).toHaveBeenCalledWith('p-2'));
	});

	it('starts on the page’s project filter when it is a runnable project', async () => {
		show({
			filters: { ...parseListFilters(new URLSearchParams()), project: 'p-2' },
			projects: [{ id: 'p-2', name: 'Docs', slug: 'docs', organization_id: 'o-1', organization_slug: 'acme' }],
			runnable: [...runnable, { id: 'p-2', name: 'Docs', slug: 'docs', organization_slug: 'acme' }]
		});
		await fireEvent.click(screen.getByRole('button', { name: 'New' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Run workflow' }));
		await waitFor(() => expect(workflowRunsRegistry).toHaveBeenCalledWith('p-2'));
		expect(workflowRunsRegistry).not.toHaveBeenCalledWith('p-1');
	});

	it('keeps a refused start (422) in the form as an alert and goes nowhere', async () => {
		runs.start.mockRejectedValue(new ApiError(422, 'POST x', { type: 'about:blank', detail: 'workflow cannot start' }));
		show({ runnable });
		await fireEvent.click(screen.getByRole('button', { name: 'New' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Run workflow' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Issue flow' }));
		const form = await screen.findByRole('alertdialog');
		await fireEvent.input(within(form).getByLabelText(/Issue id/), { target: { value: 'IMM-7' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Start run' }));
		expect(await within(form).findByRole('alert')).toBeTruthy();
		expect(goto).not.toHaveBeenCalled();
	});

	it('Escape closes the menu and returns focus to +', async () => {
		show({ runnable });
		const plus = screen.getByRole('button', { name: 'New' });
		await fireEvent.click(plus);
		await fireEvent.keyDown(screen.getByRole('menu', { name: 'New' }), { key: 'Escape' });
		expect(screen.queryByRole('menu', { name: 'New' })).toBeNull();
		await waitFor(() => expect(document.activeElement).toBe(plus));
	});

	it('cancelling the run form returns focus to +', async () => {
		show({ runnable });
		const plus = screen.getByRole('button', { name: 'New' });
		await fireEvent.click(plus);
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Run workflow' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Issue flow' }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(document.activeElement).toBe(plus));
	});
});
