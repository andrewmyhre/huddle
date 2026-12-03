import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectImages from './ProjectImages.svelte';
import {
	ApiError,
	allowProjectImage,
	listProjectImageCatalog,
	listProjectImages,
	removeProjectImage,
	setProjectDefaultImage,
	type ProjectCatalogImage,
	type ProjectImage
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectImages: vi.fn(),
		listProjectImageCatalog: vi.fn(),
		allowProjectImage: vi.fn(),
		removeProjectImage: vi.fn(),
		setProjectDefaultImage: vi.fn()
	};
});

const listMock = vi.mocked(listProjectImages);
const catalogMock = vi.mocked(listProjectImageCatalog);
const allowMock = vi.mocked(allowProjectImage);
const removeMock = vi.mocked(removeProjectImage);
const defaultMock = vi.mocked(setProjectDefaultImage);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const STOCK = '00000000-0000-4000-8000-000000000001';

const img = (id: string, name: string, o: Partial<ProjectImage> = {}): ProjectImage => ({
	id,
	name,
	description: '',
	reference: `192.168.77.10:30500/huddle-go-harness-${name}@sha256:${'a'.repeat(64)}`,
	builtin: false,
	default: false,
	allowed_by: 'u1',
	allowed_at: '2026-11-19T00:00:00Z',
	...o
});
const stock = img(STOCK, 'Stock harness', { builtin: true, default: true, reference: '192.168.77.10:30500/huddle-go-harness-claude:abc' });
const coding = img('img-coding', 'coding', { description: 'Go and Node toolchains' });
const cat = (i: ProjectImage | { id: string; name: string }, allowed: boolean): ProjectCatalogImage => ({
	id: i.id,
	name: i.name,
	description: 'description' in i ? i.description : '',
	reference: 'reference' in i ? i.reference : `ref-${i.name}`,
	builtin: 'builtin' in i ? i.builtin : false,
	allowed
});

const problem = (status: number, detail: string) => new ApiError(status, 'x', { title: 'x', status, detail } as never);

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue({ images: [stock, coding], default_image_id: STOCK });
	catalogMock.mockResolvedValue([cat(stock, true), cat(coding, true), cat({ id: 'img-media', name: 'media' }, false), cat({ id: 'img-ops', name: 'ops' }, false)]);
	allowMock.mockResolvedValue(coding);
	removeMock.mockResolvedValue(undefined);
	defaultMock.mockResolvedValue(coding);
});
afterEach(cleanup);

const list = () => screen.findByRole('list', { name: 'Allowed images' });
const rowOf = async (name: string) => (await screen.findByText(name)).closest('li') as HTMLElement;

describe('ProjectImages (IMM-2484)', () => {
	it('is read-only without write: lists the images with Stock and Default labels, no controls, no catalog read', async () => {
		render(ProjectImages, { projectID: PROJECT, canEdit: false });
		const l = await list();
		const s = within(l).getByText('Stock harness').closest('li') as HTMLElement;
		expect(within(s).getByText('Stock')).toBeTruthy();
		expect(within(s).getByText('Default')).toBeTruthy();
		expect(within(await rowOf('coding')).queryByText('Default')).toBeNull();
		expect(screen.queryByRole('button')).toBeNull();
		expect(screen.queryByRole('combobox')).toBeNull();
		expect(catalogMock).not.toHaveBeenCalled();
		expect(screen.getByText(/Only a Project Manager/)).toBeTruthy();
	});

	it('shows the full reference and the description of each image', async () => {
		render(ProjectImages, { projectID: PROJECT, canEdit: false });
		const row = await rowOf('coding');
		expect(within(row).getByText(coding.reference)).toBeTruthy();
		expect(within(row).getByText('Go and Node toolchains')).toBeTruthy();
	});

	it('offers Make default and Remove on every image but the default', async () => {
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		const s = await rowOf('Stock harness');
		expect(within(s).queryByRole('button')).toBeNull();
		expect(within(s).getByText(/make another image the default first/)).toBeTruthy();
		const c = await rowOf('coding');
		expect(within(c).getByRole('button', { name: 'Make coding the default' })).toBeTruthy();
		expect(within(c).getByRole('button', { name: 'Remove coding' })).toBeTruthy();
	});

	it('offers only the catalog images the project does not allow, and allows the chosen one', async () => {
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		const pick = (await screen.findByLabelText('Allow an image from the catalog')) as HTMLSelectElement;
		expect(Array.from(pick.options).map((o) => o.textContent)).toEqual(['media', 'ops']);
		await fireEvent.change(pick, { target: { value: 'img-ops' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Allow' }));
		await waitFor(() => expect(allowMock).toHaveBeenCalledWith(undefined, PROJECT, 'img-ops'));
		expect((await screen.findByRole('status')).textContent).toContain('ops is allowed');
		// The lists are read again after the change.
		expect(listMock).toHaveBeenCalledTimes(2);
		expect(catalogMock).toHaveBeenCalledTimes(2);
	});

	it('says the catalog is loading until it answers, never that every image is allowed', async () => {
		let answer: (v: ProjectCatalogImage[]) => void = () => {};
		catalogMock.mockImplementation(() => new Promise((r) => (answer = r)));
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		await list();
		expect(screen.getByText('Loading the catalog…')).toBeTruthy();
		expect(screen.queryByText(/allows every image in the catalog/)).toBeNull();
		answer([cat(stock, true), cat({ id: 'img-ops', name: 'ops' }, false)]);
		expect(await screen.findByLabelText('Allow an image from the catalog')).toBeTruthy();
	});

	it('says so when every catalog image is allowed', async () => {
		catalogMock.mockResolvedValue([cat(stock, true), cat(coding, true)]);
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		expect(await screen.findByText(/allows every image in the catalog/)).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
	});

	it('sets the default and removes an image', async () => {
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		await fireEvent.click(await screen.findByRole('button', { name: 'Make coding the default' }));
		await waitFor(() => expect(defaultMock).toHaveBeenCalledWith(undefined, PROJECT, 'img-coding'));
		expect((await screen.findByRole('status')).textContent).toContain('coding is the default');
		await fireEvent.click(await screen.findByRole('button', { name: 'Remove coding' }));
		await waitFor(() => expect(removeMock).toHaveBeenCalledWith(undefined, PROJECT, 'img-coding'));
		expect((await screen.findByRole('status')).textContent).toContain('Running sessions finish on it');
	});

	it('shows the server reason for a refused change and reads the list again on a 409', async () => {
		removeMock.mockRejectedValue(problem(409, "coding is the project's default image; make another image the default first"));
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		await fireEvent.click(await screen.findByRole('button', { name: 'Remove coding' }));
		expect((await screen.findByRole('alert')).textContent).toContain("coding is the project's default image");
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('reads the list again on a 404 (the image is already gone)', async () => {
		defaultMock.mockRejectedValue(problem(404, 'the project does not allow that image'));
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		await fireEvent.click(await screen.findByRole('button', { name: 'Make coding the default' }));
		expect((await screen.findByRole('alert')).textContent).toBe('the project does not allow that image');
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
		expect(catalogMock).toHaveBeenCalledTimes(2);
	});

	it('does not read the list again on another refusal', async () => {
		defaultMock.mockRejectedValue(problem(422, 'bad'));
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		await fireEvent.click(await screen.findByRole('button', { name: 'Make coding the default' }));
		await screen.findByRole('alert');
		expect(listMock).toHaveBeenCalledTimes(1);
	});

	it('says a 403 is a permission refusal', async () => {
		defaultMock.mockRejectedValue(new ApiError(403, 'x'));
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		await fireEvent.click(await screen.findByRole('button', { name: 'Make coding the default' }));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to change this project’s images.');
	});

	it('drops a second tap while a change is in flight', async () => {
		let release: () => void = () => {};
		removeMock.mockImplementation(() => new Promise<void>((r) => (release = r)));
		render(ProjectImages, { projectID: PROJECT, canEdit: true });
		const b = await screen.findByRole('button', { name: 'Remove coding' });
		await fireEvent.click(b);
		await fireEvent.click(b);
		expect(removeMock).toHaveBeenCalledTimes(1);
		release();
	});

	it('shows a list it cannot read as an error', async () => {
		listMock.mockRejectedValue(new ApiError(403, 'x'));
		render(ProjectImages, { projectID: PROJECT, canEdit: false });
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission to see');
	});
});
