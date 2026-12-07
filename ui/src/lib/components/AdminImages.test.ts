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
		setResourceCeiling: vi.fn()
	};
});

const listMock = vi.mocked(listHarnessCatalog);
const createMock = vi.mocked(createHarnessImage);
const patchMock = vi.mocked(patchHarnessImage);
const auditMock = vi.mocked(listHarnessImageAudit);
const deleteMock = vi.mocked(deleteHarnessImage);
const getCeilingMock = vi.mocked(getResourceCeiling);
const setCeilingMock = vi.mocked(setResourceCeiling);

const custom: HarnessImage = {
	builtin: false,
	cpu_limit: '',
	created_at: '2026-01-01T00:00:00Z',
	created_by: 'u',
	description: '',
	id: '33333333-3333-4333-8333-333333333333',
	memory_limit: '',
	memory_request: '',
	name: 'Custom Toolbox',
	reference: 'registry.example/tools@sha256:abc',
	stored_reference: 'registry.example/tools@sha256:abc',
	toolbox: false,
	type: '',
	updated_at: '2026-01-01T00:00:00Z',
	updated_by: 'u'
};

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue({ images: [custom], types: ['coding', 'ops'] });
	createMock.mockResolvedValue(custom);
	patchMock.mockResolvedValue(custom);
	auditMock.mockResolvedValue([]);
	getCeilingMock.mockResolvedValue({ memory_limit: '4Gi', memory_request: '', cpu_limit: '' });
	deleteMock.mockResolvedValue(undefined);
});

async function open() {
	render(AdminImages);
	const button = await screen.findByRole('button', { name: 'Delete Custom Toolbox' });
	button.focus();
	fireEvent.click(button);
	return { button, dialog: await screen.findByRole('alertdialog') };
}

describe('deleting an image (IMM-2803: ConfirmDialog)', () => {
	it('opens the shared dialog with Cancel focused, and Confirm deletes', async () => {
		const { dialog } = await open();
		expect(dialog.textContent).toContain('Delete “Custom Toolbox”?');
		expect(document.activeElement?.textContent).toBe('Cancel');
		expect(deleteMock).not.toHaveBeenCalled();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Delete image' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, custom.id));
		await screen.findByText(/Deleted Custom Toolbox/);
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

const stock: HarnessImage = { ...custom, id: '00000000-0000-4000-8000-000000000001', name: 'Stock', builtin: true, stored_reference: '' };
const typed: HarnessImage = {
	...custom,
	id: '44444444-4444-4444-8444-444444444444',
	name: 'Ops',
	type: 'ops',
	reference: 'registry.example/huddle-go-harness-ops@sha256:new',
	stored_reference: 'registry.example/huddle-go-harness-ops@sha256:old'
};

describe('an image follows a build type (IMM-3053)', () => {
	it('adds an image with the chosen type, and sends none for None', async () => {
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Add an image' }));
		const form = await screen.findByRole('form', { name: 'Add an image' });
		const select = within(form).getByLabelText(/^Type/) as HTMLSelectElement;
		expect([...select.options].map((o) => o.value)).toEqual(['', 'coding', 'ops']);
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'Ops' } });
		await fireEvent.input(within(form).getByLabelText('Reference'), { target: { value: 'registry.example/huddle-go-harness-ops@sha256:abc' } });
		await fireEvent.change(select, { target: { value: 'ops' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).toMatchObject({ name: 'Ops', type: 'ops' });
		await fireEvent.click(await screen.findByRole('button', { name: 'Add an image' }));
		const form2 = await screen.findByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form2).getByLabelText('Name'), { target: { value: 'Plain' } });
		await fireEvent.input(within(form2).getByLabelText('Reference'), { target: { value: 'registry.example/huddle-go-harness-plain@sha256:abc' } });
		await fireEvent.click(within(form2).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(2));
		expect(createMock.mock.calls[1][1]).not.toHaveProperty('type');
	});

	it('shows the type, that it follows each deploy, and both references', async () => {
		listMock.mockResolvedValue({ images: [stock, typed, custom], types: ['ops'] });
		render(AdminImages);
		await screen.findByText(/Type ops: follows each deploy/);
		expect(screen.getByText(typed.reference)).toBeTruthy();
		expect(screen.getByText(typed.stored_reference)).toBeTruthy();
		expect(screen.getAllByText(/follows each deploy/)).toHaveLength(1);
	});

	it('edits the type, and clearing it sends an empty string', async () => {
		listMock.mockResolvedValue({ images: [typed], types: ['ops'] });
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit Ops' }));
		const select = (await screen.findByLabelText('Type')) as HTMLSelectElement;
		expect(select.value).toBe('ops');
		// Untouched, the form sends nothing: the resolved digest is not saved over the stored one.
		expect((screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement).disabled).toBe(true);
		await fireEvent.change(select, { target: { value: '' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, typed.id, { type: '' }));
	});

	it('keeps a type the deploy stopped building selectable, and offers none for the stock image', async () => {
		listMock.mockResolvedValue({ images: [stock, { ...typed, reference: typed.stored_reference }], types: ['coding'] });
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit Stock' }));
		expect(screen.queryByLabelText('Type')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit Ops' }));
		const select = (await screen.findByLabelText('Type')) as HTMLSelectElement;
		expect([...select.options].map((o) => o.value)).toEqual(['', 'coding', 'ops']);
		expect(select.value).toBe('ops');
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

describe('a toolbox image (IMM-3087)', () => {
	it('adds an image as a toolbox only when ticked', async () => {
		render(AdminImages);
		await fireEvent.click(await screen.findByRole('button', { name: 'Add an image' }));
		const form = await screen.findByRole('form', { name: 'Add an image' });
		await fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'Box' } });
		await fireEvent.input(within(form).getByLabelText('Reference'), { target: { value: 'registry.example/huddle-go-harness-box@sha256:abc' } });
		await fireEvent.click(within(form).getByLabelText(/Toolbox image/));
		await fireEvent.click(within(form).getByRole('button', { name: 'Add image' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).toMatchObject({ name: 'Box', toolbox: true });
	});

	it('edits the flag, sends only that, and offers none for the stock image', async () => {
		listMock.mockResolvedValue({ images: [stock, { ...custom, toolbox: true }], types: [] });
		render(AdminImages);
		await screen.findByText(/Toolbox: the harness is injected/);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit Stock' }));
		expect(screen.queryByLabelText(/Toolbox image/)).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit Custom Toolbox' }));
		const box = (await screen.findByLabelText(/Toolbox image/)) as HTMLInputElement;
		expect(box.checked).toBe(true);
		await fireEvent.click(box);
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, custom.id, { toolbox: false }));
	});
});
