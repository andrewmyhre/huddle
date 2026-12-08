import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectNetwork from './ProjectNetwork.svelte';
import {
	ApiError,
	addProjectEgress,
	deleteProjectEgress,
	getProjectInternetEgress,
	setProjectInternetEgress,
	listDiscoveredEgress,
	listProjectEgress,
	type DiscoveredNamespace,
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
		setProjectInternetEgress: vi.fn()
	};
});

const listMock = vi.mocked(listProjectEgress);
const discoveredMock = vi.mocked(listDiscoveredEgress);
const addMock = vi.mocked(addProjectEgress);
const deleteMock = vi.mocked(deleteProjectEgress);
const internetMock = vi.mocked(getProjectInternetEgress);
const setInternetMock = vi.mocked(setProjectInternetEgress);
const PROJECT = '33333333-3333-4333-8333-333333333333';

const port = (n: number, reason?: string) => ({
	name: '',
	port: n,
	protocol: 'TCP' as const,
	selectable: reason === undefined,
	target_port: n,
	...(reason ? { reason: 'no_selector' as const, reason_text: reason } : {})
});

const cluster: DiscoveredNamespace[] = [
	{
		name: 'media',
		services: [
			{ name: 'tv', type: 'ClusterIP', ports: [port(8989)] },
			{ name: 'movies', type: 'ClusterIP', ports: [port(7878)] },
			{ name: 'jellyfin', type: 'ClusterIP', ports: [port(8096, 'its pods use the host network')] }
		]
	},
	{ name: 'tools', services: [{ name: 'grafana', type: 'ClusterIP', ports: [port(3000)] }] },
	{ name: 'empty', services: [] }
];

const entry = (id: string, e: Partial<ProjectEgressEntry>): ProjectEgressEntry => ({
	id,
	kind: 'namespace',
	namespace: 'media',
	created_by: 'u1',
	created_at: '2026-11-19T00:00:00Z',
	...e
});

const problem = (status: number, detail: string) => new ApiError(status, 'x', { title: 'x', status, detail } as never);

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([]);
	discoveredMock.mockResolvedValue(cluster);
	addMock.mockResolvedValue(entry('new', {}));
	deleteMock.mockResolvedValue(undefined);
	internetMock.mockResolvedValue({ enabled: false });
	setInternetMock.mockImplementation(async (_c, _p, enabled) => ({ enabled }));
});
afterEach(cleanup);

const box = (name: string) => screen.findByRole('checkbox', { name }) as Promise<HTMLInputElement>;

describe('ProjectNetwork (IMM-2465)', () => {
	it('is read-only without edit rights: lists the allow-list, no picker, no remove, no discovery call', async () => {
		listMock.mockResolvedValue([entry('a', { kind: 'service', service: 'tv' })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: false });
		const list = await screen.findByRole('list', { name: 'Allow-list' });
		expect(within(list).getByText('media / tv')).toBeTruthy();
		expect(screen.queryByRole('button', { name: /^Remove/ })).toBeNull();
		expect(screen.queryByRole('checkbox')).toBeNull();
		expect(screen.queryByLabelText(/Filter by/)).toBeNull();
		expect(discoveredMock).not.toHaveBeenCalled();
		expect(screen.getByText(/Only an organization admin/)).toBeTruthy();
	});

	it('shows the empty allow-list', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect(await screen.findByText('No in-cluster or custom network access is allowed.')).toBeTruthy();
	});

	it('reads the discovery list when the write permission resolves after mount (IMM-2489)', async () => {
		// /me answers after the tab mounted: the page starts without edit rights.
		const { rerender } = render(ProjectNetwork, { projectID: PROJECT, canEdit: false });
		await screen.findByText('Only an organization admin can change this list.');
		expect(discoveredMock).not.toHaveBeenCalled();
		await rerender({ projectID: PROJECT, canEdit: true });
		expect(await box('Namespace media')).toBeTruthy();
		expect(discoveredMock).toHaveBeenCalledTimes(1);
	});

	it('adds a single Service and a whole namespace', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.click(await box('Service media / tv'));
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'service', namespace: 'media', service: 'tv' }));
		expect(await screen.findByRole('status')).toBeTruthy();
		fireEvent.click(await box('Namespace tools'));
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'namespace', namespace: 'tools' }));
	});

	it('shows a selected namespace as implying its Services, which cannot be toggled on their own', async () => {
		listMock.mockResolvedValue([entry('ns', {})]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect((await box('Namespace media')).checked).toBe(true);
		const tv = await box('Service media / tv');
		expect(tv.checked).toBe(true);
		expect(tv.disabled).toBe(true);
		expect(screen.getAllByText('Included by the namespace').length).toBe(2);
		// The unselectable Service is not marked as included.
		expect((await box('Service media / jellyfin')).checked).toBe(true);
		expect(within(screen.getByRole('list', { name: 'Services in tools' })).queryByText('Included by the namespace')).toBeNull();
	});

	it('does not show a Service as fully allowed when only one of its ports is', async () => {
		listMock.mockResolvedValue([entry('p', { kind: 'service', service: 'tv', port: 8989 })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect((await box('Service media / tv')).checked).toBe(false);
		expect(screen.getByText('media / tv : 8989')).toBeTruthy();
	});

	it('removes an entry by unchecking it', async () => {
		listMock.mockResolvedValue([entry('ns', {})]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.click(await box('Namespace media'));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, 'ns'));
		cleanup();
		listMock.mockResolvedValue([entry('s1', { kind: 'service', service: 'movies' })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.click(await screen.findByRole('button', { name: 'Remove media / movies' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, 's1'));
		expect(await screen.findByText(/Running sessions lose that access at once, including connections already open\./)).toBeTruthy();
	});

	it('greys an unselectable Service with the reason in words and will not select it, but allows an empty namespace', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const jelly = await box('Service media / jellyfin');
		expect(jelly.disabled).toBe(true);
		expect(screen.getByText('Not selectable: its pods use the host network')).toBeTruthy();
		// A namespace is one rule for every pod, so a namespace with no Service is allowed (IMM-2761).
		const empty = await box('Namespace empty');
		expect(empty.disabled).toBe(false);
		expect(screen.queryByText(/It has no Service/)).toBeNull();
		fireEvent.click(jelly);
		expect(addMock).not.toHaveBeenCalled();
	});

	it('says a namespace allow reaches every pod and port in it (IMM-2761)', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		await box('Namespace media');
		expect(screen.getByText(/A namespace allow reaches every pod and every port in it/)).toBeTruthy();
		expect(screen.getByText('Allow every pod and port in media')).toBeTruthy();
	});

	it('offers the whole network with its warning, adds it with no namespace, and removes it by unticking (IMM-2761, IMM-3114)', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const whole = await box('Whole network');
		expect(whole.checked).toBe(false);
		expect(screen.getByText('Whole network (no restrictions)')).toBeTruthy();
		expect(screen.getByText(/Agents can then reach everything, including Huddle’s own services, other projects’ sessions and the control plane/)).toBeTruthy();
		expect(screen.queryByText(/Whole cluster/)).toBeNull();
		fireEvent.click(whole);
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'cluster' }));
		cleanup();
		listMock.mockResolvedValue([entry('c1', { kind: 'cluster', namespace: '' })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const ticked = await box('Whole network');
		expect(ticked.checked).toBe(true);
		// A cluster row is listed by its words and is never "not found".
		const list = screen.getByRole('list', { name: 'Allow-list' });
		expect(within(list).getByText('Whole network (no restrictions)')).toBeTruthy();
		expect(screen.queryByText(/not found/)).toBeNull();
		fireEvent.click(ticked);
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, 'c1'));
	});

	it('puts the whole-network box back when the server refuses it', async () => {
		addMock.mockRejectedValue(problem(403, 'no'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const whole = await box('Whole network');
		fireEvent.click(whole);
		await waitFor(() => expect(whole.checked).toBe(false));
	});

	it('filters by namespace or Service name, case-insensitively', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const filter = await screen.findByLabelText('Filter by namespace or service');
		await fireEvent.input(filter, { target: { value: 'GRAF' } });
		expect(screen.queryByRole('checkbox', { name: 'Namespace media' })).toBeNull();
		expect(screen.getByRole('checkbox', { name: 'Service tools / grafana' })).toBeTruthy();
		// A Service match shows only the matching Services of its namespace.
		await fireEvent.input(filter, { target: { value: 'movi' } });
		expect(screen.getByRole('checkbox', { name: 'Service media / movies' })).toBeTruthy();
		expect(screen.queryByRole('checkbox', { name: 'Service media / tv' })).toBeNull();
		// A namespace match shows all its Services.
		await fireEvent.input(filter, { target: { value: 'medi' } });
		expect(screen.getByRole('checkbox', { name: 'Service media / tv' })).toBeTruthy();
		expect(screen.queryByRole('checkbox', { name: 'Namespace tools' })).toBeNull();
		await fireEvent.input(filter, { target: { value: 'zzz' } });
		expect(screen.getByText('Nothing matches that filter.')).toBeTruthy();
	});

	it('says discovery is off on a 503, still shows the allow-list, and can check again', async () => {
		listMock.mockResolvedValue([entry('a', { kind: 'service', service: 'tv' })]);
		discoveredMock.mockRejectedValue(problem(503, 'discovery is off'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect(await screen.findByText('Network discovery is not enabled on this server.')).toBeTruthy();
		expect(screen.getByText('media / tv')).toBeTruthy();
		// No picker; the internet toggle (IMM-2486) needs no discovery.
		expect(screen.queryByRole('checkbox', { name: /^(Namespace|Service) / })).toBeNull();
		expect(screen.getByRole('checkbox', { name: 'Allow internet access' })).toBeTruthy();
		// Removing still works without discovery.
		expect(screen.getByRole('button', { name: 'Remove media / tv' })).toBeTruthy();
		discoveredMock.mockResolvedValue(cluster);
		fireEvent.click(screen.getByRole('button', { name: 'Check again' }));
		expect(await box('Namespace tools')).toBeTruthy();
	});

	it('marks an entry the cluster no longer lists as not found', async () => {
		listMock.mockResolvedValue([
			entry('gone-ns', { namespace: 'old' }),
			entry('gone-svc', { kind: 'service', service: 'lidarr' }),
			entry('gone-port', { kind: 'service', service: 'tv', port: 1234 }),
			entry('ok', { kind: 'service', service: 'tv' })
		]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const list = await screen.findByRole('list', { name: 'Allow-list' });
		await waitFor(() => expect(within(list).getAllByText(/^not found/).length).toBe(3));
		const okRow = within(list).getByText('media / tv').closest('li') as HTMLElement;
		expect(within(okRow).queryByText(/^not found/)).toBeNull();
	});

	it('does not mark anything not found while discovery is unavailable', async () => {
		listMock.mockResolvedValue([entry('x', { namespace: 'old' })]);
		discoveredMock.mockRejectedValue(problem(503, 'off'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		await screen.findByText('Network discovery is not enabled on this server.');
		expect(screen.queryByText(/^not found/)).toBeNull();
	});

	it('shows the server’s reason for a 422 and leaves the list alone', async () => {
		addMock.mockRejectedValue(problem(422, 'media/tv: its pods use the host network'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const tv = await box('Service media / tv');
		fireEvent.click(tv);
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('its pods use the host network');
		expect(listMock).toHaveBeenCalledTimes(1);
		await waitFor(() => expect(tv.checked).toBe(false));
		const tools = await box('Namespace tools');
		fireEvent.click(tools);
		await waitFor(() => expect(addMock).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(tools.checked).toBe(false));
	});

	it('explains a 403 and a 409', async () => {
		addMock.mockRejectedValueOnce(problem(403, 'no'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.click(await box('Namespace tools'));
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission');
		addMock.mockRejectedValueOnce(problem(409, 'dup'));
		fireEvent.click(await box('Namespace tools'));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('already on the allow-list'));
		expect(listMock).toHaveBeenCalledTimes(2);
	});

	it('shows a failed delete, and reloads when the entry is already gone', async () => {
		listMock.mockResolvedValue([entry('s1', { kind: 'service', service: 'movies' })]);
		deleteMock.mockRejectedValue(problem(404, 'gone'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.click(await screen.findByRole('button', { name: 'Remove media / movies' }));
		expect((await screen.findByRole('alert')).textContent).toContain('already gone');
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('shows a failure to load the allow-list', async () => {
		listMock.mockRejectedValue(problem(500, 'boom'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: false });
		expect((await screen.findByRole('alert')).textContent).toContain('Could not load the allow-list');
	});

	it('puts a ticked box back when a failed remove leaves the entry in place', async () => {
		listMock.mockResolvedValue([entry('ns', {})]);
		deleteMock.mockRejectedValue(problem(500, 'boom'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const media = await box('Namespace media');
		fireEvent.click(media);
		await screen.findByRole('alert');
		await waitFor(() => expect(media.checked).toBe(true));
		cleanup();
		listMock.mockResolvedValue([entry('s', { kind: 'service', service: 'movies' })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const movies = await box('Service media / movies');
		fireEvent.click(movies);
		await screen.findByRole('alert');
		await waitFor(() => expect(movies.checked).toBe(true));
	});

	it('starts namespaces collapsed, and opens one holding an entry or matching the filter', async () => {
		listMock.mockResolvedValue([entry('s', { kind: 'service', namespace: 'tools', service: 'grafana' })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		await box('Namespace media');
		const open = () =>
			Object.fromEntries(
				Array.from(document.querySelectorAll('details')).map((d) => [d.querySelector('summary .name')?.textContent, d.open])
			);
		expect(open()).toEqual({ media: false, tools: true, empty: false });
		const filter = screen.getByLabelText('Filter by namespace or service');
		await fireEvent.input(filter, { target: { value: 'tv' } });
		await waitFor(() => expect(open()).toEqual({ media: true }));
		await fireEvent.input(filter, { target: { value: '' } });
		await waitFor(() => expect(open()).toEqual({ media: false, tools: true, empty: false }));
		// The user opens one by hand and it stays open after a re-render.
		const media = Array.from(document.querySelectorAll('details'))[0];
		media.open = true;
		media.dispatchEvent(new Event('toggle'));
		await fireEvent.input(filter, { target: { value: 'g' } });
		await fireEvent.input(filter, { target: { value: '' } });
		await waitFor(() => expect(open().media).toBe(true));
	});

	it('sends one request for a double tap while one is in flight', async () => {
		let release!: () => void;
		addMock.mockReturnValue(new Promise((r) => (release = () => r(entry('n', {})))));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const grafana = await box('Service tools / grafana');
		const tv = await box('Service media / tv');
		grafana.click();
		tv.click();
		expect(addMock).toHaveBeenCalledTimes(1);
		release();
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
		cleanup();
		listMock.mockResolvedValue([entry('a', { kind: 'service', service: 'movies' })]);
		let free!: () => void;
		deleteMock.mockReturnValue(new Promise<void>((r) => (free = () => r())));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const rm = await screen.findByRole('button', { name: 'Remove media / movies' });
		rm.click();
		rm.click();
		expect(deleteMock).toHaveBeenCalledTimes(1);
		free();
	});

	it('ticking a Service that has only a port entry adds a whole-Service entry beside it', async () => {
		listMock.mockResolvedValue([entry('p', { kind: 'service', service: 'tv', port: 8989 })]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.click(await box('Service media / tv'));
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'service', namespace: 'media', service: 'tv' }));
		expect(deleteMock).not.toHaveBeenCalled();
	});
});

describe('ProjectNetwork internet toggle (IMM-2486)', () => {
	const toggle = () => screen.findByRole('checkbox', { name: 'Allow internet access' }) as Promise<HTMLInputElement>;

	it('shows the toggle, off by default, with its one-line explanation', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const t = await toggle();
		expect(t.checked).toBe(false);
		expect(screen.getByText(/Public addresses on ports 80 and 443 \(HTTP and HTTPS\) only; never the LAN or the cluster’s internal addresses\./)).toBeTruthy();
		expect(internetMock).toHaveBeenCalledWith(undefined, PROJECT);
	});

	it('turns it on and off', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const t = await toggle();
		await fireEvent.click(t);
		await waitFor(() => expect(setInternetMock).toHaveBeenCalledWith(undefined, PROJECT, true));
		await waitFor(() => expect(t.checked).toBe(true));
		expect(await screen.findByText(/Internet access turned on\. Running sessions can use it at once\./)).toBeTruthy();
		await fireEvent.click(t);
		await waitFor(() => expect(setInternetMock).toHaveBeenLastCalledWith(undefined, PROJECT, false));
		await waitFor(() => expect(t.checked).toBe(false));
		expect(await screen.findByText(/Internet access turned off\. Running sessions lose it at once, including connections already open\./)).toBeTruthy();
	});

	it('shows the stored state and puts the box back when the server refuses', async () => {
		internetMock.mockResolvedValue({ enabled: true, enabled_by: 'u1', enabled_at: '2026-11-19T00:00:00Z' });
		setInternetMock.mockRejectedValue(problem(403, 'no'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const t = await toggle();
		expect(t.checked).toBe(true);
		await fireEvent.click(t);
		expect(await screen.findByText(/You do not have permission to change/)).toBeTruthy();
		expect(t.checked).toBe(true);
	});

	it('is read-only without edit rights', async () => {
		internetMock.mockResolvedValue({ enabled: true });
		render(ProjectNetwork, { projectID: PROJECT, canEdit: false });
		expect(await screen.findByText('Internet access is on.')).toBeTruthy();
		expect(screen.queryByRole('checkbox', { name: 'Allow internet access' })).toBeNull();
		expect(setInternetMock).not.toHaveBeenCalled();
	});

	it('says when the setting cannot be read', async () => {
		internetMock.mockRejectedValue(problem(500, 'x'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect(await screen.findByText('Could not load the internet access setting. Please try again.')).toBeTruthy();
		expect(screen.queryByRole('checkbox', { name: 'Allow internet access' })).toBeNull();
	});
});

describe('ProjectNetwork custom CIDR rules (IMM-2762)', () => {
	const cidrEntry = (id: string, e: Partial<ProjectEgressEntry>) =>
		entry(id, { kind: 'cidr', namespace: '', cidr: '192.168.77.29/32', protocol: 'tcp', ports: [8123], ...e });
	const form = () => screen.findByRole('form', { name: 'Add custom rule' });
	const field = async (label: string) => (await within(await form()).findByLabelText(label)) as HTMLInputElement;
	const submit = async () => fireEvent.click(within(await form()).getByRole('button', { name: 'Add custom rule' }));

	it('offers the form to an editor even while discovery is off, and not to a reader', async () => {
		discoveredMock.mockRejectedValue(new ApiError(503, 'x', { title: 'x', status: 503 } as never));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect(await form()).toBeTruthy();
		expect(await screen.findByText('Network discovery is not enabled on this server.')).toBeTruthy();
		cleanup();
		render(ProjectNetwork, { projectID: PROJECT, canEdit: false });
		await screen.findByText(/Only an organization admin/);
		expect(screen.queryByRole('form', { name: 'Add custom rule' })).toBeNull();
	});

	it('adds an address with a protocol and ports, trimmed and numeric, then clears the form', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: ' 192.168.77.29 ' } });
		fireEvent.input(await field('Ports'), { target: { value: '8123, 80 443' } });
		await submit();
		await waitFor(() =>
			expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'cidr', cidr: '192.168.77.29', protocol: 'tcp', ports: [8123, 80, 443] })
		);
		await waitFor(async () => expect((await field('Address or range (CIDR)')).value).toBe(''));
		expect((await field('Ports')).value).toBe('');
	});

	it('sends no ports for every port, and no protocol for any protocol', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: '192.168.78.0/24' } });
		await submit();
		await waitFor(() => expect(addMock).toHaveBeenLastCalledWith(undefined, PROJECT, { kind: 'cidr', cidr: '192.168.78.0/24', protocol: 'tcp' }));
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: '192.168.78.0/24' } });
		fireEvent.change(await field('Protocol'), { target: { value: '' } });
		await waitFor(async () => expect((await field('Ports')).disabled).toBe(true));
		await submit();
		await waitFor(() => expect(addMock).toHaveBeenLastCalledWith(undefined, PROJECT, { kind: 'cidr', cidr: '192.168.78.0/24' }));
	});

	it('drops typed ports when the protocol is switched to any', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: '192.168.78.0/24' } });
		fireEvent.input(await field('Ports'), { target: { value: '80, 443' } });
		fireEvent.change(await field('Protocol'), { target: { value: '' } });
		await waitFor(async () => expect((await field('Ports')).disabled).toBe(true));
		await submit();
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'cidr', cidr: '192.168.78.0/24' }));
	});

	it('takes IPv6', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: '2607:6bc0::/48' } });
		await submit();
		await waitFor(() => expect(addMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'cidr', cidr: '2607:6bc0::/48', protocol: 'tcp' }));
	});

	it('refuses a typo and a bad port at once, without calling the server', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: 'home assistant' } });
		await submit();
		expect(await screen.findByText(/Enter an address or a range/)).toBeTruthy();
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: '192.168.77.29' } });
		for (const bad of ['0', '65536', 'http', '80;81', '1.5']) {
			fireEvent.input(await field('Ports'), { target: { value: bad } });
			await submit();
			expect(await screen.findByText(/is not a port/)).toBeTruthy();
		}
		fireEvent.input(await field('Ports'), { target: { value: Array.from({ length: 17 }, (_, i) => i + 1).join(',') } });
		await submit();
		expect(await screen.findByText('Name at most 16 ports.')).toBeTruthy();
		expect(addMock).not.toHaveBeenCalled();
	});

	it('shows the server’s refusal of a floor address and keeps what was typed', async () => {
		addMock.mockRejectedValue(problem(422, '192.168.77.10/32 is inside 192.168.77.10/32, which is cluster or special-use space no rule may open'));
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		fireEvent.input(await field('Address or range (CIDR)'), { target: { value: '192.168.77.10' } });
		await submit();
		expect(await screen.findByText(/cluster or special-use space/)).toBeTruthy();
		expect((await field('Address or range (CIDR)')).value).toBe('192.168.77.10');
	});

	it('lists a custom rule in words, never as not found, and removes it', async () => {
		listMock.mockResolvedValue([
			cidrEntry('c1', {}),
			cidrEntry('c2', { cidr: '192.168.78.0/24', protocol: 'udp', ports: [] }),
			cidrEntry('c3', { cidr: '192.168.2.0/24', protocol: undefined, ports: undefined })
		]);
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		const list = await screen.findByRole('list', { name: 'Allow-list' });
		expect(within(list).getByText('192.168.77.29/32 (TCP 8123)')).toBeTruthy();
		expect(within(list).getByText('192.168.78.0/24 (UDP, every port)')).toBeTruthy();
		expect(within(list).getByText('192.168.2.0/24 (every protocol and port)')).toBeTruthy();
		await box('Whole network');
		expect(screen.queryByText(/not found/)).toBeNull();
		fireEvent.click(screen.getByRole('button', { name: 'Remove 192.168.77.29/32 (TCP 8123)' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, 'c1'));
	});

	it('says what a custom rule can never reach, and keeps every field at a 44px tap target', async () => {
		render(ProjectNetwork, { projectID: PROJECT, canEdit: true });
		expect(await screen.findByText(/can never reach the cluster’s own addresses/)).toBeTruthy();
		// jsdom has no layout, so the 44px floor is pinned on the stylesheet text.
		const css = (await import('./ProjectNetwork.svelte?raw')).default as string;
		expect(css).toMatch(/\.field input,\s*\.field select \{[^}]*min-height: 44px/);
		expect(css).toMatch(/\.rule \.button \{\s*min-height: 44px/);
	});
});
