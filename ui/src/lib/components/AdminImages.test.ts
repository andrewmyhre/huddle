import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import AdminImages from './AdminImages.svelte';
import {
	createHarnessImage,
	deleteHarnessImage,
	getResourceCeiling,
	listHarnessImageAudit,
	listHarnessCatalog,
	patchHarnessImage,
	setResourceCeiling,
	updateHarnessImageToLatest,
	ApiError,
	type HarnessImage
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listHarnessCatalog: vi.fn(),
		createHarnessImage: vi.fn(),
		patchHarnessImage: vi.fn(),
		listHarnessImageAudit: vi.fn(),
		deleteHarnessImage: vi.fn(),
		getResourceCeiling: vi.fn(),
		setResourceCeiling: vi.fn(),
		updateHarnessImageToLatest: vi.fn()
	};
});

const listMock = vi.mocked(listHarnessCatalog);
const createMock = vi.mocked(createHarnessImage);
const patchMock = vi.mocked(patchHarnessImage);
const auditMock = vi.mocked(listHarnessImageAudit);
const deleteMock = vi.mocked(deleteHarnessImage);
const getCeilingMock = vi.mocked(getResourceCeiling);
const setCeilingMock = vi.mocked(setResourceCeiling);
const updateMock = vi.mocked(updateHarnessImageToLatest);

const custom: HarnessImage = {
	builtin: false,
	cpu_limit: '',
	created_at: '2026-01-01T00:00:00Z',
	created_by: 'u',
	description: '',
	id: '33333333-3333-4333-8333-333333333333',
	memory_limit: '',
	memory_request: '',
	name: 'Custom Image',
	reference: 'registry.example/tools@sha256:abc',
	latest_reference: 'registry.example/tools@sha256:abc',
	update_available: false,
	updated_at: '2026-01-01T00:00:00Z',
	updated_by: 'u'
};

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue({ images: [custom] });
	createMock.mockResolvedValue(custom);
	patchMock.mockResolvedValue(custom);
	auditMock.mockResolvedValue([]);
	getCeilingMock.mockResolvedValue({ memory_limit: '4Gi', memory_request: '', cpu_limit: '' });
	deleteMock.mockResolvedValue(undefined);
});

async function open() {
	render(AdminImages);
	const button = await screen.findByRole('button', { name: 'Delete Custom Image' });
	button.focus();
	fireEvent.click(button);
	return { button, dialog: await screen.findByRole('alertdialog') };
}

describe('deleting an image (IMM-2803: ConfirmDialog)', () => {
	it('opens the shared dialog with Cancel focused, and Confirm deletes', async () => {
		const { dialog } = await open();
		expect(dialog.textContent).toContain('Delete “Custom Image”?');
		expect(document.activeElement?.textContent).toBe('Cancel');
		expect(deleteMock).not.toHaveBeenCalled();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Delete image' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, custom.id));
		await screen.findByText(/Deleted Custom Image/);
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('Cancel deletes nothing and returns focus to the row button', async () => {
		const { button, dialog } = await open();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(deleteMock).not.toHaveBeenCalled();
		expect(document.activeElement).toBe(button);
	});

	it('Escape deletes nothing', async () => {
		const { dialog } = await open();
		fireEvent.keyDown(dialog, { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(deleteMock).not.toHaveBeenCalled();
	});
});

const stock: HarnessImage = { ...custom, id: '00000000-0000-4000-8000-000000000001', name: 'Stock', builtin: true, latest_reference: '' };
const ops: HarnessImage = {
	...custom,
	id: '44444444-4444-4444-8444-444444444444',
	name: 'registry.example/huddle-go-harness-ops:main',
	reference: 'registry.example/huddle-go-harness-ops@sha256:old',
	latest_reference: 'registry.example/huddle-go-harness-ops@sha256:new',
	update_available: true
};

describe('the name is a floating tag and the reference a digest (IMM-3109)', () => {
	it('has no Type field anywhere, and explains the name and the optional reference', async () => {
		listMock.mockResolvedValue({ images: [ops] });
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: `Edit ${ops.name}` }));
		expect(screen.queryByLabelText(/^Type/)).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Add an image' }));
		const form = await screen.findByRole('form', { name: 'Add an image' });
		expect(within(form).queryByLabelText(/^Type/)).toBeNull();
		expect(within(form).getByText(/A tag reference/)).toBeTruthy();
		expect(within(form).getByLabelText('Reference (optional)')).toBeTruthy();
		expect(within(form).getByText(/Leave it empty to start at the tag/)).toBeTruthy();
	});

	it('adds an image with a name alone, sending no reference', async () => {
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Add an image' }));
		const form = await screen.findByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: ops.name } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).toEqual({ name: ops.name });
	});

	it('shows Newer build available and Update to latest only for an image whose tag moved', async () => {
		listMock.mockResolvedValue({ images: [stock, ops, custom] });
		render(AdminImages);
		await screen.findByText(/Newer build available/);
		expect(screen.getAllByText(/Newer build available/)).toHaveLength(1);
		expect(screen.getByText(ops.latest_reference)).toBeTruthy();
		expect(screen.getAllByRole('button', { name: /Update .* to latest/ })).toHaveLength(1);
	});

	it('Update to latest calls the API for that image and reloads', async () => {
		listMock.mockResolvedValueOnce({ images: [ops] });
		listMock.mockResolvedValue({ images: [{ ...ops, reference: ops.latest_reference, update_available: false }] });
		updateMock.mockResolvedValue({ ...ops, reference: ops.latest_reference, update_available: false });
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: `Update ${ops.name} to latest` }));
		await waitFor(() => expect(updateMock).toHaveBeenCalledWith(undefined, ops.id));
		await screen.findByText(/Updated .* to its latest build/);
		await waitFor(() => expect(screen.queryByText(/Newer build available/)).toBeNull());
		expect(screen.queryByRole('button', { name: /to latest/ })).toBeNull();
	});

	it('shows the server’s reason when the update is refused', async () => {
		listMock.mockResolvedValue({ images: [ops] });
		updateMock.mockRejectedValue(new ApiError(503, 'POST x', { type: 'about:blank', detail: 'could not resolve the tag' }));
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: `Update ${ops.name} to latest` }));
		await screen.findByText(/could not resolve the tag/);
	});

	it('an edit sends only the changed reference, from the reference the row holds', async () => {
		listMock.mockResolvedValue({ images: [ops] });
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: `Edit ${ops.name}` }));
		expect((screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(true);
		await fireEvent.input(screen.getByLabelText('Reference'), { target: { value: 'registry.example/huddle-go-harness-ops@sha256:other' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, ops.id, { reference: 'registry.example/huddle-go-harness-ops@sha256:other' }));
	});
});

describe('the profile and step resource ceiling (IMM-3094)', () => {
	it('shows the ceiling and saves a change to it', async () => {
		setCeilingMock.mockResolvedValue({ memory_limit: '6Gi', memory_request: '', cpu_limit: '3' });
		render(AdminImages);
		const form = await screen.findByRole('form', { name: 'Profile and step resource ceiling' });
		const limit = within(form).getByLabelText('Memory limit') as HTMLInputElement;
		expect(limit.value).toBe('4Gi');
		await fireEvent.input(limit, { target: { value: '6Gi' } });
		await fireEvent.input(within(form).getByLabelText('CPU limit'), { target: { value: '3' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Save ceiling' }));
		await waitFor(() => expect(setCeilingMock).toHaveBeenCalledWith(undefined, { memory_limit: '6Gi', memory_request: '', cpu_limit: '3' }));
		expect(await screen.findByText(/Saved the profile and step resource ceiling/)).toBeTruthy();
	});

	it('shows the server’s reason when the ceiling is refused', async () => {
		setCeilingMock.mockRejectedValue(new ApiError(422, 'PUT /api/v1/admin/resource-ceiling', { type: 'about:blank', detail: 'the ceiling’s resources are invalid' }));
		render(AdminImages);
		const form = await screen.findByRole('form', { name: 'Profile and step resource ceiling' });
		await fireEvent.click(within(form).getByRole('button', { name: 'Save ceiling' }));
		expect(await screen.findByText(/the ceiling’s resources are invalid/)).toBeTruthy();
	});
});

describe('no toolbox flag (IMM-3112)', () => {
	it('adds an image with no toolbox field and offers no checkbox', async () => {
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Add an image' }));
		const form = await screen.findByRole('form', { name: 'Add an image' });
		expect(within(form).queryByRole('checkbox')).toBeNull();
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'Box' } });
		await fireEvent.input(within(form).getByLabelText(/^Reference/), { target: { value: 'registry.example/huddle-go-harness-box@sha256:abc' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).not.toHaveProperty('toolbox');
	});

	it('edits a catalog image with no checkbox', async () => {
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit Custom Image' }));
		expect(screen.queryByRole('checkbox')).toBeNull();
	});
});
