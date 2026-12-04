import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import AdminImages from './AdminImages.svelte';
import { deleteHarnessImage, listHarnessImageAudit, listHarnessImages, type HarnessImage } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listHarnessImages: vi.fn(),
		listHarnessImageAudit: vi.fn(),
		deleteHarnessImage: vi.fn()
	};
});

const listMock = vi.mocked(listHarnessImages);
const auditMock = vi.mocked(listHarnessImageAudit);
const deleteMock = vi.mocked(deleteHarnessImage);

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
	type: '',
	updated_at: '2026-01-01T00:00:00Z',
	updated_by: 'u'
};

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([custom]);
	auditMock.mockResolvedValue([]);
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
