import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectNetwork from './ProjectNetwork.svelte';
import {
	ApiError,
	addEgressGrant,
	deleteEgressGrant,
	deleteProjectEgress,
	getProjectInternetEgress,
	listDiscoveredEgress,
	listEgressFloor,
	listProjectEgress,
	type FloorNamespace,
	type ProjectEgressEntry
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectEgress: vi.fn(),
		listDiscoveredEgress: vi.fn(),
		addProjectEgress: vi.fn(),
		deleteProjectEgress: vi.fn(),
		getProjectInternetEgress: vi.fn(),
		setProjectInternetEgress: vi.fn(),
		listEgressFloor: vi.fn(),
		addEgressGrant: vi.fn(),
		deleteEgressGrant: vi.fn()
	};
});

const listMock = vi.mocked(listProjectEgress);
const floorMock = vi.mocked(listEgressFloor);
const addMock = vi.mocked(addEgressGrant);
const delMock = vi.mocked(deleteEgressGrant);
const projDelMock = vi.mocked(deleteProjectEgress);
const PROJECT = '33333333-3333-4333-8333-333333333333';

const port = (n: number) => ({ name: '', port: n, protocol: 'TCP' as const, selectable: true, target_port: n });
const badPort = (n: number, why: string) => ({
	name: '',
	port: n,
	protocol: 'TCP' as const,
	selectable: false,
	target_port: n,
	reason: 'no_selector' as const,
	reason_text: why
});

const floor: FloorNamespace[] = [
	{
		name: 'kube-system',
		core: false,
		grantable: true,
		warning: 'x',
		services: [
			{ name: 'kube-dns', type: 'ClusterIP', ports: [port(53)] },
			{ name: 'metrics', type: 'ClusterIP', ports: [badPort(443, 'it has no selector')] }
		]
	},
	{ name: 'longhorn-system', core: false, grantable: true, services: [{ name: 'longhorn-frontend', type: 'ClusterIP', ports: [port(80)] }] },
	{ name: 'argocd', core: false, grantable: true, services: [] },
	{ name: 'woodpecker', core: false, grantable: true, services: [] },
	{ name: 'registry', core: false, grantable: true, services: [] },
	{ name: 'pai', core: false, grantable: true, services: [] },
	{ name: 'huddle-old', core: false, grantable: true, services: [] },
	{ name: 'huddle-go', core: true, grantable: false, services: [] },
	{ name: 'proj-abc', core: true, grantable: false, services: [] },
	{ name: 'ingress-nginx', core: true, grantable: false, services: [] },
	{ name: 'cilium-secrets', core: true, grantable: false, services: [] }
];

const grant = (id: string, e: Partial<ProjectEgressEntry>): ProjectEgressEntry => ({
	id,
	kind: 'namespace',
	namespace: 'kube-system',
	floor: true,
	created_by: 'admin',
	created_at: '2026-11-30T00:00:00Z',
	...e
});

const bare = (status: number) => new ApiError(status, 'x', {} as never);
const problem = (status: number, detail: string) => new ApiError(status, 'x', { title: 'x', status, detail } as never);

function show(opts: { admin?: boolean; canEdit?: boolean } = {}) {
	return render(ProjectNetwork, { projectID: PROJECT, canEdit: opts.canEdit ?? false, isGlobalAdmin: opts.admin ?? true });
}
const nsItem = (name: string) => document.querySelector(`[data-namespace="${name}"]`) as HTMLElement;

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([]);
	vi.mocked(listDiscoveredEgress).mockResolvedValue([]);
	vi.mocked(getProjectInternetEgress).mockResolvedValue({ enabled: false });
	floorMock.mockResolvedValue(floor);
	addMock.mockResolvedValue(grant('new', {}));
	delMock.mockResolvedValue(undefined);
	projDelMock.mockResolvedValue(undefined);
});
afterEach(cleanup);

describe('Protected namespaces section (IMM-2915)', () => {
	it('is not shown, and the floor is not read, for anyone but the global Admin', async () => {
		show({ admin: false, canEdit: true });
		await screen.findByText('Internet');
		expect(screen.queryByText('Protected namespaces')).toBeNull();
		expect(floorMock).not.toHaveBeenCalled();
	});

	it('lists the floor namespaces with their Services for the global Admin', async () => {
		show();
		await screen.findByRole('heading', { name: 'Protected namespaces' });
		const list = await screen.findByRole('list', { name: 'Protected namespaces' });
		expect(within(list).getAllByText('kube-system').length).toBeGreaterThan(0);
		const svcs = within(nsItem('kube-system')).getByRole('list', { name: 'Services in kube-system' });
		expect(within(svcs).getByText('kube-dns')).toBeTruthy();
		expect(within(svcs).getByText('53')).toBeTruthy();
		expect(nsItem('pai')).toBeTruthy();
	});

	it('grants a whole namespace', async () => {
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace kube-system' }));
		await waitFor(() => expect(addMock).toHaveBeenCalledTimes(1));
		expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { namespace: 'kube-system' });
		expect((await screen.findByRole('status')).textContent).toContain('kube-system granted');
		// the allow-list is read again so the grant shows
		await waitFor(() => expect(listMock.mock.calls.length).toBeGreaterThanOrEqual(2));
	});

	it('grants one Service, naming no port', async () => {
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant Service kube-system / kube-dns' }));
		await waitFor(() => expect(addMock).toHaveBeenCalledTimes(1));
		expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { namespace: 'kube-system', service: 'kube-dns' });
		expect(addMock.mock.calls[0][2]).not.toHaveProperty('port');
	});

	it('does not offer a Service with no selectable port, and says why', async () => {
		show();
		await screen.findByRole('list', { name: 'Protected namespaces' });
		expect(screen.queryByRole('button', { name: 'Grant Service kube-system / metrics' })).toBeNull();
		expect(within(nsItem('kube-system')).getByText(/Not selectable: it has no selector/)).toBeTruthy();
	});

	it('revokes a grant through the admin route, not the project one', async () => {
		listMock.mockResolvedValue([grant('g1', {})]);
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Revoke kube-system (every pod and port in it)' }));
		await waitFor(() => expect(delMock).toHaveBeenCalledTimes(1));
		expect(delMock).toHaveBeenCalledWith(undefined, PROJECT, 'g1');
		expect(projDelMock).not.toHaveBeenCalled();
		expect((await screen.findByRole('status')).textContent).toContain('revoked');
	});

	it('hides the namespace grant button once granted, and marks its Services as included', async () => {
		listMock.mockResolvedValue([grant('g1', {})]);
		show();
		await screen.findByRole('button', { name: /^Revoke kube-system/ });
		expect(screen.queryByRole('button', { name: 'Grant namespace kube-system' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Grant Service kube-system / kube-dns' })).toBeNull();
		expect(within(nsItem('kube-system')).getAllByText('Included by the namespace grant').length).toBeGreaterThan(0);
	});

	it('shows a granted Service as granted, with a revoke, and no second grant button', async () => {
		listMock.mockResolvedValue([grant('g2', { kind: 'service', service: 'kube-dns' })]);
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Revoke kube-system / kube-dns' }));
		expect(delMock).toHaveBeenCalledWith(undefined, PROJECT, 'g2');
		expect(screen.queryByRole('button', { name: 'Grant Service kube-system / kube-dns' })).toBeNull();
	});

	it('shows the core greyed, with the reason and no grant control', async () => {
		show();
		await screen.findByRole('list', { name: 'Protected namespaces' });
		for (const [name, reason] of [
			['huddle-go', /Huddle Go itself/],
			['proj-abc', /other projects’ sessions/],
			['ingress-nginx', /every Ingress/],
			['cilium-secrets', /cluster secrets/]
		] as const) {
			const li = nsItem(name);
			expect(li.classList.contains('dim')).toBe(true);
			expect(within(li).getByText(/Not grantable/)).toBeTruthy();
			expect(within(li).getByTestId(`core-${name}`).textContent).toMatch(reason);
			expect(within(li).queryByRole('button')).toBeNull();
		}
		expect(nsItem('kube-system').classList.contains('dim')).toBe(false);
	});

	it('warns with the generic line everywhere and the specific line where there is one', async () => {
		show();
		await screen.findByRole('list', { name: 'Protected namespaces' });
		const specific: Record<string, RegExp> = {
			'kube-system': /cluster’s own components/,
			'longhorn-system': /delete volumes/,
			argocd: /CI and deploy credentials/,
			woodpecker: /CI pipelines and holds the credentials they use/,
			'huddle-old': /earlier Huddle deployment/,
			registry: /image registry/
		};
		for (const name of ['kube-system', 'longhorn-system', 'argocd', 'woodpecker', 'registry', 'pai', 'huddle-old']) {
			const w = within(nsItem(name)).getByRole('list', { name: `Warnings for ${name}` });
			expect(within(w).getByText(/system or infrastructure namespace/)).toBeTruthy();
			expect(within(w).getAllByRole('listitem').length).toBe(specific[name] ? 2 : 1);
			if (specific[name]) expect(w.textContent).toMatch(specific[name]);
		}
		// the core has no grant warning at all
		expect(within(nsItem('huddle-go')).queryByText(/system or infrastructure namespace/)).toBeNull();
	});

	it('lists a grant the floor no longer shows under Other grants, with a revoke through the admin route', async () => {
		listMock.mockResolvedValue([
			grant('s1', { namespace: 'gone-ns' }),
			grant('s2', { kind: 'service', namespace: 'kube-system', service: 'vanished' }),
			grant('ok', { namespace: 'argocd' })
		]);
		show();
		const other = await screen.findByRole('list', { name: 'Other grants' });
		const rows = within(other).getAllByRole('listitem');
		expect(rows).toHaveLength(2);
		expect(rows[0].textContent).toContain('gone-ns (every pod and port in it)');
		expect(rows[0].textContent).toContain('no longer in the cluster or hidden');
		expect(rows[1].textContent).toContain('kube-system / vanished');
		// the live grant stays in its namespace, not here
		expect(within(other).queryByText(/argocd/)).toBeNull();
		expect(within(nsItem('argocd')).getByRole('button', { name: /^Revoke argocd/ })).toBeTruthy();
		expect(within(nsItem('kube-system')).queryByRole('button', { name: /vanished/ })).toBeNull();
		await fireEvent.click(within(other).getByRole('button', { name: /^Revoke gone-ns/ }));
		await waitFor(() => expect(delMock).toHaveBeenCalledWith(undefined, PROJECT, 's1'));
	});

	it('shows no Other grants group when every grant is in the floor, or before the floor has loaded', async () => {
		listMock.mockResolvedValue([grant('g1', {})]);
		show();
		await screen.findByRole('list', { name: 'Protected namespaces' });
		expect(screen.queryByRole('heading', { name: 'Other grants' })).toBeNull();
		cleanup();
		floorMock.mockRejectedValueOnce(bare(500));
		listMock.mockResolvedValue([grant('g1', { namespace: 'gone-ns' })]);
		show();
		await screen.findByRole('alert');
		expect(screen.queryByRole('list', { name: 'Other grants' })).toBeNull();
	});

	it('shows the server’s refusal text for a 422 and for a 403', async () => {
		addMock.mockRejectedValueOnce(problem(422, 'kube-system is not grantable here'));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace kube-system' }));
		expect((await screen.findByRole('alert')).textContent).toBe('kube-system is not grantable here');
		addMock.mockRejectedValueOnce(problem(403, 'admin only, by the server'));
		await fireEvent.click(screen.getByRole('button', { name: 'Grant namespace argocd' }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('admin only, by the server'));
	});

	it('shows a revoke refusal, and reloads the list when the grant is already gone', async () => {
		listMock.mockResolvedValue([grant('g1', {})]);
		delMock.mockRejectedValueOnce(bare(404));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: /^Revoke kube-system/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('That grant is already gone.');
		await waitFor(() => expect(listMock.mock.calls.length).toBeGreaterThanOrEqual(2));
	});

	it('reloads the list on a 409 repeat', async () => {
		addMock.mockRejectedValueOnce(bare(409));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace argocd' }));
		expect((await screen.findByRole('alert')).textContent).toBe('That is already granted.');
		await waitFor(() => expect(listMock.mock.calls.length).toBeGreaterThanOrEqual(2));
	});

	it('says discovery is off on a 503 and can check again', async () => {
		floorMock.mockRejectedValueOnce(bare(503));
		show();
		expect((await screen.findByText('Network discovery is not enabled on this server.')).getAttribute('role')).toBe('status');
		await fireEvent.click(screen.getByRole('button', { name: 'Check again' }));
		await screen.findByRole('list', { name: 'Protected namespaces' });
	});

	it('says the floor could not be loaded on any other failure, and can try again', async () => {
		floorMock.mockRejectedValueOnce(bare(500));
		show();
		expect((await screen.findByRole('alert')).textContent).toBe('Could not load the protected namespaces. Please try again.');
		await fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
		await screen.findByRole('list', { name: 'Protected namespaces' });
	});

	it('says so when the cluster lists no protected namespaces', async () => {
		floorMock.mockResolvedValue([]);
		show();
		await screen.findByText('The cluster lists no protected namespaces.');
	});

	it('drops a second tap while a grant is in flight', async () => {
		let release: (v: ProjectEgressEntry) => void = () => {};
		addMock.mockReturnValueOnce(new Promise((r) => (release = r)));
		show();
		const a = await screen.findByRole('button', { name: 'Grant namespace argocd' });
		await fireEvent.click(a);
		await fireEvent.click(a);
		expect(addMock).toHaveBeenCalledTimes(1);
		release(grant('x', {}));
		await waitFor(() => expect((screen.getByRole('button', { name: 'Grant namespace argocd' }) as HTMLButtonElement).disabled).toBe(false));
	});

	it('uses a plain message for a non-API failure', async () => {
		addMock.mockRejectedValueOnce(new Error('boom'));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace argocd' }));
		expect((await screen.findByRole('alert')).textContent).toBe('Something went wrong. Please try again.');
	});

	it('falls back to a fixed text for a 403 with no reason and for other statuses', async () => {
		addMock.mockRejectedValueOnce(bare(403));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace argocd' }));
		expect((await screen.findByRole('alert')).textContent).toBe('Only the global Admin can grant a protected namespace.');
		addMock.mockRejectedValueOnce(bare(500));
		await fireEvent.click(screen.getByRole('button', { name: 'Grant namespace argocd' }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('The server refused that (500). Please try again.'));
	});

	it('says discovery is unavailable on a 503 from a grant', async () => {
		addMock.mockRejectedValueOnce(bare(503));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: 'Grant namespace argocd' }));
		expect((await screen.findByRole('alert')).textContent).toMatch(/discovery is not enabled/);
	});
});

describe('grants in the normal entry list (IMM-2915)', () => {
	it('labels a grant Protected (granted by Admin), and gives the project Admin no Remove for it', async () => {
		listMock.mockResolvedValue([grant('g1', {}), { ...grant('o1', {}), floor: undefined, namespace: 'media' }]);
		show({ admin: false, canEdit: true });
		const rows = await screen.findByRole('list', { name: 'Allow-list' });
		const items = within(rows).getAllByRole('listitem');
		expect(items).toHaveLength(2);
		expect(within(items[0]).getByText('Protected (granted by Admin)')).toBeTruthy();
		expect(within(items[0]).queryByRole('button')).toBeNull();
		expect(within(items[1]).queryByText('Protected (granted by Admin)')).toBeNull();
		expect(within(items[1]).getByRole('button', { name: /^Remove media/ })).toBeTruthy();
	});

	it('shows a read-only viewer the grant, labelled, with no button', async () => {
		listMock.mockResolvedValue([grant('g1', { kind: 'service', service: 'kube-dns' })]);
		show({ admin: false, canEdit: false });
		const rows = await screen.findByRole('list', { name: 'Allow-list' });
		expect(within(rows).getByText('kube-system / kube-dns')).toBeTruthy();
		expect(within(rows).getByText('Protected (granted by Admin)')).toBeTruthy();
		expect(within(rows).queryByRole('button')).toBeNull();
	});

	it('never calls a grant "not found" because discovery leaves the floor out', async () => {
		listMock.mockResolvedValue([grant('g1', {})]);
		show({ admin: false, canEdit: true });
		await screen.findByText('Protected (granted by Admin)');
		await screen.findByText('Add access');
		expect(screen.queryByText(/not found/)).toBeNull();
	});
});
