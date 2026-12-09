import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, waitFor, within } from '@testing-library/svelte';
import StorageTable from '$lib/components/StorageTable.svelte';
import SessionStoragePanel from '$lib/components/sessions/SessionStoragePanel.svelte';
import type { StorageClaim } from '$lib/api/storage';

vi.mock('$lib/api/storage', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api/storage')>();
	return { ...original, getSessionStorage: vi.fn() };
});
import { getSessionStorage } from '$lib/api/storage';

// IMM-3153: the storage view's table and the session panel.
const claim = (over: Partial<StorageClaim>): StorageClaim => ({
	name: 'project-p-files',
	role: 'files',
	storage_class: 'nfs',
	access_modes: ['ReadWriteMany'],
	requested_size: '5Gi',
	phase: 'Bound',
	node_pin: [],
	node_pin_known: true,
	mounted_by: [],
	...over
});

afterEach(() => {
	cleanup();
	vi.clearAllMocks();
});

describe('StorageTable', () => {
	it('names each claim by role, with class, size, phase, node and pods', () => {
		render(StorageTable, {
			caption: 'Storage of this project',
			claims: [
				claim({}),
				claim({ name: 'session-s-repos', role: 'repos', storage_class: 'local-path', node_pin: ['node-a'], mounted_by: [{ pod: 'h-1', session_id: 's1234567-xxxx', phase: 'Running', node: 'node-a' }] }),
				claim({ name: 'project-p-vol-data', role: 'volume', phase: 'Pending', node_pin_known: false })
			]
		});
		expect(screen.getByRole('table', { name: 'Storage of this project' })).toBeTruthy();
		const repos = screen.getByRole('row', { name: /Session repositories/ });
		expect(within(repos).getByText('node-a', { selector: 'td' })).toBeTruthy();
		expect(within(repos).getByText(/h-1/)).toBeTruthy();
		expect(within(repos).getByText(/Running on node-a/)).toBeTruthy();
		expect(within(screen.getByRole('row', { name: /Project files/ })).getByText('Not node-local')).toBeTruthy();
		const vol = screen.getByRole('row', { name: /Volume project-p-vol-data/ });
		expect(within(vol).getByText('Unknown')).toBeTruthy();
		expect(within(vol).getByText('Pending')).toBeTruthy();
	});

	it('says nothing about migration while differs_from_settings is absent, and says so when true', () => {
		const { rerender } = render(StorageTable, { caption: 'c', claims: [claim({})] });
		expect(screen.queryByText(/migration pending/)).toBeNull();
		rerender({ caption: 'c', claims: [claim({ differs_from_settings: true })] });
		expect(screen.getByText(/migration pending/)).toBeTruthy();
	});

	it('compact drops the access column', () => {
		render(StorageTable, { caption: 'c', claims: [claim({})], compact: true });
		expect(screen.queryByRole('columnheader', { name: 'Access' })).toBeNull();
	});
});

describe('SessionStoragePanel', () => {
	it('reads nothing until opened, then shows the table', async () => {
		vi.mocked(getSessionStorage).mockResolvedValue([claim({})]);
		render(SessionStoragePanel, { projectID: 'p', sessionID: 's', organization: 'acme' });
		expect(getSessionStorage).not.toHaveBeenCalled();
		const details = screen.getByTestId('session-storage') as HTMLDetailsElement;
		details.open = true;
		await waitFor(() => expect(screen.getByRole('table', { name: 'Storage used by this session' })).toBeTruthy());
		expect(getSessionStorage).toHaveBeenCalledTimes(1);
	});

	it('shows an alert with a retry when the read fails', async () => {
		vi.mocked(getSessionStorage).mockRejectedValue(new Error('x'));
		render(SessionStoragePanel, { projectID: 'p', sessionID: 's', organization: 'acme' });
		const details = screen.getByTestId('session-storage') as HTMLDetailsElement;
		details.open = true;
		await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/could not be read/));
		expect(screen.getByRole('button', { name: /Retry/ })).toBeTruthy();
	});
});
