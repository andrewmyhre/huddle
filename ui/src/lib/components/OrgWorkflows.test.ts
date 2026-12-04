import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import OrgWorkflows from './OrgWorkflows.svelte';
import { ApiError } from '$lib/api';
import { workflowsRegistry, type Workflow, type WorkflowsRegistry } from '$lib/api/workflows';

// The organization's Workflows list (IMM-2028, epic IMM-1997): one component
// over a registry. The registry is replaced here; its own calls are tested in
// api/workflows.test.ts.

vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn() };
});
Element.prototype.scrollIntoView = vi.fn();

const registryMock = vi.mocked(workflowsRegistry);
const ORG = '33333333-3333-4333-8333-333333333333';

const wf = (over: Partial<Workflow> = {}): Workflow => ({
	id: 'w1',
	organization_id: ORG,
	name: 'Issue flow',
	description: 'code, review, ship',
	inputs: [],
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-12-01T00:00:00Z',
	updated_at: '2026-12-01T00:00:00Z',
	...over
});

function stub(over: Partial<WorkflowsRegistry> = {}): WorkflowsRegistry {
	const reg: WorkflowsRegistry = {
		list: vi.fn(async () => [wf(), wf({ id: 'w2', name: 'Media', description: '' })]),
		get: vi.fn(async () => wf()),
		create: vi.fn(async (b) => wf({ id: 'w3', name: b.name })),
		patch: vi.fn(async (id, b) => wf({ id, name: b.name ?? 'x' })),
		remove: vi.fn(async () => undefined),
		...over
	};
	registryMock.mockReturnValue(reg);
	return reg;
}

const mount = (canManage: boolean) => render(OrgWorkflows, { orgID: ORG, hrefFor: (id: string) => `/orgs/acme/workflows/${id}`, canManage });
async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'Workflows' });
	return within(list).getByRole('link', { name }).closest('li') as HTMLElement;
}
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);
const save = () => fireEvent.click(screen.getByRole('button', { name: /^(Add|Save) workflow$/ }));

beforeEach(() => vi.clearAllMocks());
afterEach(cleanup);

describe('the workflows list', () => {
	it('lists the organization’s workflows as links to each one’s page, over that organization’s registry', async () => {
		const reg = stub();
		mount(false);
		const r = await row('Issue flow');
		expect(registryMock).toHaveBeenCalledWith(ORG);
		expect(reg.list).toHaveBeenCalledTimes(1);
		expect(within(r).getByRole('link', { name: 'Issue flow' }).getAttribute('href')).toBe('/orgs/acme/workflows/w1');
		expect(within(r).getByText('code, review, ship')).toBeTruthy();
		// A workflow with no description shows none.
		expect((await row('Media')).textContent?.trim()).toBe('Media');
	});

	it('shows no controls to a reader', async () => {
		stub();
		mount(false);
		await row('Issue flow');
		expect(screen.queryByRole('button')).toBeNull();
	});

	it('says there are none, with the add button for a manager', async () => {
		stub({ list: vi.fn(async () => []) });
		mount(true);
		expect(await screen.findByText('No workflows yet.')).toBeTruthy();
		expect(screen.queryByRole('list', { name: 'Workflows' })).toBeNull();
		expect(screen.getByRole('button', { name: 'Add a workflow' })).toBeTruthy();
	});

	it('says why a list is refused, and loads nothing else, for 403 and for other failures', async () => {
		stub({ list: vi.fn(async () => Promise.reject(problem(403))) });
		mount(false);
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to see');
		cleanup();
		stub({ list: vi.fn(async () => Promise.reject(problem(500))) });
		mount(false);
		expect((await screen.findByRole('alert')).textContent).toContain('Could not load the workflows');
	});
});

describe('adding', () => {
	it('adds a workflow with a trimmed name and the description, then reloads and says so', async () => {
		const reg = stub();
		mount(true);
		await row('Issue flow');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a workflow' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: '  Nightly  ' } });
		await fireEvent.input(screen.getByLabelText('Description'), { target: { value: 'every night' } });
		await save();
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'Nightly', description: 'every night' }));
		expect((await screen.findByRole('status')).textContent).toBe('Nightly added.');
		expect(reg.list).toHaveBeenCalledTimes(2);
		expect(screen.queryByRole('form')).toBeNull();
	});

	it('refuses a blank name without calling the server', async () => {
		const reg = stub();
		mount(true);
		await row('Issue flow');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a workflow' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: '   ' } });
		await save();
		expect((await screen.findByRole('alert')).textContent).toBe('Give the workflow a name.');
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('shows the server’s refusal in the form and keeps what was typed (409, 422)', async () => {
		const reg = stub({ create: vi.fn(async () => Promise.reject(problem(409, 'a workflow with that name already exists in this organization'))) });
		mount(true);
		await row('Issue flow');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a workflow' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Media' } });
		await save();
		expect((await screen.findByRole('alert')).textContent).toBe('a workflow with that name already exists in this organization');
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Media');
		vi.mocked(reg.create).mockRejectedValueOnce(problem(422, 'name must be at most 100 characters'));
		await save();
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('That workflow was not saved: name must be at most 100 characters'));
	});

	it('cancels the form', async () => {
		stub();
		mount(true);
		await row('Issue flow');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a workflow' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('form')).toBeNull();
		expect(screen.getByRole('button', { name: 'Add a workflow' })).toBeTruthy();
	});
});

describe('editing', () => {
	it('opens a form with the workflow’s own name and description, and patches both', async () => {
		const reg = stub();
		mount(true);
		const r = await row('Issue flow');
		await fireEvent.click(within(r).getByRole('button', { name: /Edit/ }));
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Issue flow');
		expect((screen.getByLabelText('Description') as HTMLTextAreaElement).value).toBe('code, review, ship');
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Issue pipeline' } });
		await fireEvent.input(screen.getByLabelText('Description'), { target: { value: '' } });
		await save();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('w1', { name: 'Issue pipeline', description: '' }));
		expect((await screen.findByRole('status')).textContent).toBe('Issue pipeline saved.');
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('closes the form and reloads when the workflow is already gone (404)', async () => {
		const reg = stub({ patch: vi.fn(async () => Promise.reject(problem(404))) });
		mount(true);
		const r = await row('Issue flow');
		await fireEvent.click(within(r).getByRole('button', { name: /Edit/ }));
		await save();
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
		expect(screen.queryByRole('form')).toBeNull();
	});

	it('says a 403 in the form, in words', async () => {
		stub({ patch: vi.fn(async () => Promise.reject(problem(403))) });
		mount(true);
		const r = await row('Issue flow');
		await fireEvent.click(within(r).getByRole('button', { name: /Edit/ }));
		await save();
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to change this organization’s workflows.');
	});
});

describe('deleting', () => {
	it('asks first, naming the workflow, and deletes only on confirm', async () => {
		const reg = stub();
		mount(true);
		const r = await row('Issue flow');
		await fireEvent.click(within(r).getByRole('button', { name: /Delete/ }));
		// The click alone deletes nothing: the question is on screen at once.
		expect(reg.remove).not.toHaveBeenCalled();
		expect(screen.getByRole('alertdialog')).toBeTruthy();
		const dialog = await screen.findByRole('alertdialog');
		expect(within(dialog).getByText('Delete Issue flow?')).toBeTruthy();
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(await row('Issue flow')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('w1'));
		expect((await screen.findByRole('status')).textContent).toBe('Issue flow deleted.');
		expect(reg.list).toHaveBeenCalledTimes(2);
	});

	it('says a refusal and reloads on a 404', async () => {
		const reg = stub({ remove: vi.fn(async () => Promise.reject(problem(404))) });
		mount(true);
		await fireEvent.click(within(await row('Issue flow')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toBe('That workflow is already gone.');
		expect(screen.queryByRole('alertdialog')).toBeNull();
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('says a 403 without reloading', async () => {
		const reg = stub({ remove: vi.fn(async () => Promise.reject(problem(403))) });
		mount(true);
		await fireEvent.click(within(await row('Issue flow')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to delete this organization’s workflows.');
		expect(reg.list).toHaveBeenCalledTimes(1);
	});

	it('closes the edit form of a workflow it deletes', async () => {
		stub();
		mount(true);
		const r = await row('Issue flow');
		await fireEvent.click(within(r).getByRole('button', { name: /Edit/ }));
		expect(screen.getByRole('form', { name: 'Edit a workflow' })).toBeTruthy();
		await fireEvent.click(within(r).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(screen.queryByRole('form')).toBeNull());
	});
});
