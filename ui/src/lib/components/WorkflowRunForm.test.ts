import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { ApiError, getProjectPermissionMode, type PermissionDefault } from '$lib/api';
import { workflowRunsRegistry, type ProjectWorkflow, type WorkflowRunDetail, type WorkflowRunsRegistry } from '$lib/api/workflowRuns';
import WorkflowRunForm from './WorkflowRunForm.svelte';

// IMM-3236: the run form's Permission mode choice.
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getProjectPermissionMode: vi.fn() };
});
vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowRunsRegistry: vi.fn() };
});

const runs = { start: vi.fn() };
const readDefault = vi.mocked(getProjectPermissionMode);
const workflow: ProjectWorkflow = { id: 'w-1', name: 'Issue flow', description: '', inputs: [] };
const started = { id: 'r-1', status: 'pending' } as WorkflowRunDetail;
const projectDefault = (mode: PermissionDefault['mode']): PermissionDefault =>
	({ mode, source: 'project', ownMode: mode, inheritedMode: 'ask', inheritedSource: 'default' }) as PermissionDefault;

function show(o: { canReadMode?: boolean; canChooseMode?: boolean } = {}) {
	const onstarted = vi.fn();
	render(WorkflowRunForm, { props: { projectID: 'p-1', workflow, onstarted, oncancel: vi.fn(), ...o } });
	return { onstarted };
}

const select = () => screen.getByLabelText('Permission mode') as HTMLSelectElement;
const options = () => [...select().options].map((o) => ({ value: o.value, text: o.textContent, disabled: o.disabled }));

describe('the run form’s Permission mode (IMM-3236)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		vi.mocked(workflowRunsRegistry).mockReturnValue(runs as unknown as WorkflowRunsRegistry);
		runs.start.mockResolvedValue(started);
		readDefault.mockResolvedValue(projectDefault('accept_edits'));
	});

	it('offers the project default, named when it can be read, then Ask, Auto-accept edits and Auto', async () => {
		show({ canReadMode: true, canChooseMode: true });
		await waitFor(() => expect(options()[0].text).toBe('Project default (Auto-accept edits)'));
		expect(readDefault).toHaveBeenCalledWith(undefined, 'p-1');
		expect(select().value).toBe('');
		expect(options()).toEqual([
			{ value: '', text: 'Project default (Auto-accept edits)', disabled: false },
			{ value: 'ask', text: 'Ask: every tool call waits for a person', disabled: false },
			{ value: 'accept_edits', text: 'Auto-accept edits: file edits in the working directory run without a prompt', disabled: false },
			{ value: 'auto', text: 'Auto: every tool call is allowed at once', disabled: false }
		]);
	});

	it('says just "Project default" when the default may not be read, without asking for it', async () => {
		show({ canChooseMode: true });
		expect(options()[0].text).toBe('Project default');
		expect(readDefault).not.toHaveBeenCalled();
	});

	it('says just "Project default" when reading it fails', async () => {
		readDefault.mockRejectedValue(new ApiError(403, 'GET'));
		show({ canReadMode: true, canChooseMode: true });
		await waitFor(() => expect(readDefault).toHaveBeenCalled());
		expect(options()[0].text).toBe('Project default');
	});

	it('disables Auto-accept edits and Auto, with the reason, without the right to add always-allow rules', () => {
		show();
		const [, ask, edits, auto] = options();
		expect(ask.disabled).toBe(false);
		expect(edits).toEqual({ value: 'accept_edits', text: 'Auto-accept edits (Needs the right to add always-allow rules)', disabled: true });
		expect(auto).toEqual({ value: 'auto', text: 'Auto (Needs the right to add always-allow rules)', disabled: true });
		expect(screen.getByTestId('run-mode-says').textContent).toContain('needs the right to add always-allow rules in this project');
	});

	it('sends no permission_mode on the project default', async () => {
		show({ canReadMode: true, canChooseMode: true });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', {}));
		expect(runs.start.mock.calls[0]).toHaveLength(2);
	});

	it('sends the mode picked, Ask included', async () => {
		const { onstarted } = show({ canChooseMode: true });
		await fireEvent.change(select(), { target: { value: 'auto' } });
		await waitFor(() => expect(screen.getByTestId('run-mode-says').textContent).toContain('with no prompt'));
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', {}, { permissionMode: 'auto' }));
		expect(onstarted).toHaveBeenCalledWith(started);
		runs.start.mockClear();
		await fireEvent.change(select(), { target: { value: 'ask' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', {}, { permissionMode: 'ask' }));
	});

	it('shows a 403 in the server’s words', async () => {
		const why = 'starting a workflow run in Auto or Auto-accept edits needs PermissionRules: Create in the project, as turning that mode on for a session does';
		runs.start.mockRejectedValue(new ApiError(403, 'POST', { detail: why } as ConstructorParameters<typeof ApiError>[2]));
		const { onstarted } = show({ canChooseMode: true });
		await fireEvent.change(select(), { target: { value: 'accept_edits' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		expect((await screen.findByRole('alert')).textContent).toBe(`That run was not started: ${why}`);
		expect(onstarted).not.toHaveBeenCalled();
	});

	it('keeps the plain words for a 403 with no reason', async () => {
		runs.start.mockRejectedValue(new ApiError(403, 'POST'));
		show();
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to start workflow runs in this project.');
	});
});
