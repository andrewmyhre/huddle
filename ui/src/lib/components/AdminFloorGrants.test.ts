import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import AdminFloorGrants from './AdminFloorGrants.svelte';
import {
	ApiError,
	addEgressGrant,
	deleteEgressGrant,
	listAdminProjects,
	listEgressFloor,
	listEgressGrants,
	type AdminProject,
	type FloorNamespace,
	type ProjectEgressEntry
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listAdminProjects: vi.fn(), listEgressGrants: vi.fn(), listEgressFloor: vi.fn(), addEgressGrant: vi.fn(), deleteEgressGrant: vi.fn() };
});

const projectsMock = vi.mocked(listAdminProjects);
const listMock = vi.mocked(listEgressGrants);
const floorMock = vi.mocked(listEgressFloor);
const addMock = vi.mocked(addEgressGrant);
const delMock = vi.mocked(deleteEgressGrant);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const B = '55555555-5555-4555-8555-555555555555';
const ORG_A = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa';
const ORG_Z = 'zzzzzzzz-zzzz-4zzz-8zzz-zzzzzzzzzzzz';
const proj = (id: string, name: string, org: string, organizationName: string): AdminProject => ({ id, name, organizationId: org, organizationName });
// As the route answers: by organization name, then project name.
const projects: AdminProject[] = [
	proj(PROJECT, 'Billing', ORG_A, 'Acme'),
	proj('44444444-4444-4444-8444-444444444444', 'Website', ORG_A, 'Acme'),
	proj(B, 'Docs', ORG_Z, 'Zed Ltd')
];
const floor: FloorNamespace[] = [
	{
		name: 'kube-system',
		core: false,
		grantable: true,
		warning: 'x',
		services: [{ name: 'kube-dns', type: 'ClusterIP', ports: [{ name: '', port: 53, protocol: 'TCP', selectable: true, target_port: 53 }] }]
	}
];
const grant = (over: Partial<ProjectEgressEntry> = {}): ProjectEgressEntry =>
	({ id: 'g1', kind: 'namespace', namespace: 'kube-system', floor: true, ...over }) as ProjectEgressEntry;
const problem = (status: number, detail: string) => new ApiError(status, 'x', { type: 'about:blank', status, title: 't', detail });

beforeEach(() => {
	vi.clearAllMocks();
	floorMock.mockResolvedValue(floor);
	listMock.mockResolvedValue([]);
	projectsMock.mockResolvedValue(projects);
});
afterEach(cleanup);

async function pick(id = PROJECT) {
	await fireEvent.change(await screen.findByLabelText('Project'), { target: { value: id } });
}

async function open(id = PROJECT) {
	render(AdminFloorGrants);
	await screen.findByRole('option', { name: 'Billing' });
	await pick(id);
}

describe('AdminFloorGrants (IMM-2916, IMM-2930)', () => {
	it('lists project names grouped by organization, and shows no section until one is picked', async () => {
		render(AdminFloorGrants);
		await screen.findByRole('option', { name: 'Billing' });
		const groups = screen.getAllByRole('group').map((g) => ({
			label: g.getAttribute('label'),
			names: Array.from(g.querySelectorAll('option')).map((o) => o.textContent)
		}));
		expect(groups).toEqual([
			{ label: 'Acme', names: ['Billing', 'Website'] },
			{ label: 'Zed Ltd', names: ['Docs'] }
		]);
		// The raw id is not the option's text.
		expect(screen.queryByRole('option', { name: PROJECT })).toBeNull();
		expect(screen.queryByRole('heading', { name: 'Protected namespaces', level: 3 })).toBeNull();
		expect(listMock).not.toHaveBeenCalled();
		expect(projectsMock).toHaveBeenCalledTimes(1);
	});

	it('loads the chosen project\'s grants from the admin route and shows its name, with the id in small text', async () => {
		listMock.mockResolvedValue([grant()]);
		await open(B);
		expect(await screen.findByRole('list', { name: 'Grants in kube-system' })).toBeTruthy();
		expect(listMock).toHaveBeenCalledWith(undefined, B);
		const heading = screen.getByRole('heading', { level: 3, name: /Docs/ });
		expect(heading.querySelector('small')?.textContent).toBe(B);
		expect(screen.getByRole('button', { name: /Revoke kube-system/ })).toBeTruthy();
	});

	it('groups interleaved projects of same-named organizations without crashing, and tells the groups apart', async () => {
		const O1 = '11111111-aaaa-4aaa-8aaa-aaaaaaaaaaaa';
		const O2 = '22222222-bbbb-4bbb-8bbb-bbbbbbbbbbbb';
		projectsMock.mockResolvedValue([proj('p1', 'a', O1, 'Personal'), proj('p2', 'b', O2, 'Personal'), proj('p3', 'c', O1, 'Personal')]);
		render(AdminFloorGrants);
		await screen.findByRole('option', { name: 'a' });
		const groups = screen.getAllByRole('group').map((g) => ({ label: g.getAttribute('label'), names: Array.from(g.querySelectorAll('option')).map((o) => o.textContent) }));
		expect(groups).toEqual([
			{ label: 'Personal (11111111)', names: ['a', 'c'] },
			{ label: 'Personal (22222222)', names: ['b'] }
		]);
	});

	it('offers Retry when the project list fails, and fills the picker on success', async () => {
		projectsMock.mockRejectedValueOnce(problem(500, 'down'));
		render(AdminFloorGrants);
		await screen.findByRole('alert');
		expect((screen.getByLabelText('Project') as HTMLSelectElement).disabled).toBe(true);
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await screen.findByRole('option', { name: 'Billing' });
		expect(projectsMock).toHaveBeenCalledTimes(2);
		expect(screen.queryByRole('alert')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
	});

	it('says so when the project list cannot be read, and when there are no projects', async () => {
		projectsMock.mockRejectedValueOnce(problem(403, 'Admins only'));
		render(AdminFloorGrants);
		expect((await screen.findByRole('alert')).textContent).toBe('Admins only');
		cleanup();
		projectsMock.mockResolvedValueOnce([]);
		render(AdminFloorGrants);
		expect(await screen.findByRole('option', { name: 'No projects' })).toBeTruthy();
		expect((screen.getByLabelText('Project') as HTMLSelectElement).disabled).toBe(true);
	});

	it('grants, then reloads the grants from the admin route', async () => {
		addMock.mockResolvedValue(grant());
		await open();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace kube-system' }));
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { namespace: 'kube-system' }));
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('revokes, then reloads, and the row goes when the reload is empty', async () => {
		listMock.mockResolvedValueOnce([grant()]).mockResolvedValue([]);
		delMock.mockResolvedValue(undefined);
		await open();
		await fireEvent.click(await screen.findByRole('button', { name: /Revoke kube-system/ }));
		await waitFor(() => expect(delMock).toHaveBeenCalledWith(undefined, PROJECT, 'g1'));
		await waitFor(() => expect(screen.queryByRole('list', { name: 'Grants in kube-system' })).toBeNull());
		expect(listMock).toHaveBeenCalledTimes(2);
	});

	it('shows only the new project\'s grants after switching A to B', async () => {
		listMock.mockResolvedValueOnce([grant({ id: 'gA' })]).mockResolvedValueOnce([grant({ id: 'gB', kind: 'service', service: 'kube-dns' })]);
		await open();
		await screen.findByRole('button', { name: /Revoke kube-system \(every/ });
		await pick(B);
		await screen.findByRole('button', { name: /Revoke kube-system \/ kube-dns/ });
		expect(screen.queryByRole('button', { name: /Revoke kube-system \(every/ })).toBeNull();
		expect(listMock).toHaveBeenLastCalledWith(undefined, B);
	});

	it('drops a reload for A that resolves after switching to B', async () => {
		let lateA!: (v: ProjectEgressEntry[]) => void;
		listMock
			.mockResolvedValueOnce([])
			.mockImplementationOnce(() => new Promise((r) => (lateA = r)))
			.mockResolvedValueOnce([grant({ id: 'gB', kind: 'service', service: 'kube-dns' })]);
		addMock.mockResolvedValue(grant({ id: 'gA' }));
		await open();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace kube-system' }));
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
		await pick(B);
		await screen.findByRole('button', { name: /Revoke kube-system \/ kube-dns/ });
		lateA([grant({ id: 'gA' })]);
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByRole('button', { name: /Revoke kube-system \(every/ })).toBeNull();
		expect(screen.getByRole('button', { name: /Revoke kube-system \/ kube-dns/ })).toBeTruthy();
	});

	it('drops a slow load for A that resolves after B was picked', async () => {
		let slowA!: (v: ProjectEgressEntry[]) => void;
		listMock
			.mockImplementationOnce(() => new Promise((r) => (slowA = r)))
			.mockResolvedValueOnce([grant({ id: 'gB', kind: 'service', service: 'kube-dns' })]);
		await open();
		await pick(B);
		await screen.findByRole('button', { name: /Revoke kube-system \/ kube-dns/ });
		slowA([grant({ id: 'gA' })]);
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.getByRole('heading', { level: 3, name: /Docs/ })).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Revoke kube-system \(every/ })).toBeNull();
	});

	it('shows "That project no longer exists." on a 404 and renders no section', async () => {
		listMock.mockRejectedValue(problem(404, 'nope'));
		await open();
		expect((await screen.findByRole('alert')).textContent).toBe('That project no longer exists.');
		expect(screen.queryByRole('list', { name: 'Protected namespaces' })).toBeNull();
		expect(floorMock).not.toHaveBeenCalled();
	});

	it('shows the server text for a refusal', async () => {
		listMock.mockRejectedValue(problem(422, 'targetProjectID must be a uuid'));
		await open();
		expect((await screen.findByRole('alert')).textContent).toBe('targetProjectID must be a uuid');
	});

	it('clears the previous project when a later pick fails, and when the choice is cleared', async () => {
		listMock.mockResolvedValueOnce([grant()]).mockRejectedValueOnce(problem(404, 'x'));
		await open();
		await screen.findByRole('list', { name: 'Grants in kube-system' });
		await pick(B);
		await screen.findByRole('alert');
		expect(screen.queryByRole('list', { name: 'Grants in kube-system' })).toBeNull();
		listMock.mockResolvedValueOnce([grant()]);
		await pick(PROJECT);
		await screen.findByRole('list', { name: 'Grants in kube-system' });
		await pick('');
		expect(screen.queryByRole('list', { name: 'Grants in kube-system' })).toBeNull();
		expect(screen.queryByRole('alert')).toBeNull();
	});

	it('falls back to generic text for a non-API failure', async () => {
		listMock.mockRejectedValue(new Error('boom'));
		await open();
		expect((await screen.findByRole('alert')).textContent).toBe('Something went wrong. Please try again.');
	});
});
