import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import ProjectInstructions from './ProjectInstructions.svelte';
import { getProjectInstructions, setProjectInstructions, ApiError, PROJECT_INSTRUCTIONS_MAX_BYTES } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getProjectInstructions: vi.fn(), setProjectInstructions: vi.fn() };
});

const getMock = vi.mocked(getProjectInstructions);
const setMock = vi.mocked(setProjectInstructions);
const PROJECT = '33333333-3333-4333-8333-333333333333';

beforeEach(() => {
	vi.clearAllMocks();
	getMock.mockResolvedValue({ body: 'Reply in French.' });
	setMock.mockImplementation(async (_c, _id, body) => ({ body }));
});

const box = () => screen.getByLabelText('Instructions') as HTMLTextAreaElement;
const saveButton = () => screen.getByRole('button', { name: 'Save instructions' }) as HTMLButtonElement;

describe('ProjectInstructions (IMM-2566)', () => {
	it('loads the stored text and keeps Save off until it changes', async () => {
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		expect(getMock).toHaveBeenCalledWith(undefined, PROJECT);
		expect(box().value).toBe('Reply in French.');
		expect(saveButton().disabled).toBe(true);
		expect((screen.getByRole('button', { name: 'Discard changes' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('saves the edited text and says when it applies', async () => {
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		await fireEvent.input(box(), { target: { value: 'Be brief.' } });
		expect(saveButton().disabled).toBe(false);
		await fireEvent.click(saveButton());
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, 'Be brief.'));
		expect((await screen.findByRole('status')).textContent).toContain("next start or resume");
		expect(saveButton().disabled).toBe(true);
	});

	it('discards an edit back to the stored text', async () => {
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		await fireEvent.input(box(), { target: { value: 'changed' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Discard changes' }));
		expect(box().value).toBe('Reply in French.');
		expect(setMock).not.toHaveBeenCalled();
	});

	it('counts bytes, not characters, and refuses a save over the cap', async () => {
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		// 10923 euro signs are 10923 characters and 32769 bytes.
		await fireEvent.input(box(), { target: { value: '€'.repeat(10923) } });
		expect(screen.getByTestId('instructions-count').textContent).toContain('32,769 of 32,768 bytes');
		expect(screen.getByTestId('instructions-count').textContent).toContain('too long');
		expect(saveButton().disabled).toBe(true);
		await fireEvent.input(box(), { target: { value: 'a'.repeat(PROJECT_INSTRUCTIONS_MAX_BYTES) } });
		expect(screen.getByTestId('instructions-count').textContent).not.toContain('too long');
		expect(saveButton().disabled).toBe(false);
	});

	it('shows the server\'s refusal and keeps the typed text', async () => {
		setMock.mockRejectedValue(new ApiError(403, 'PUT', { status: 403, title: 'Forbidden', type: 'about:blank', detail: 'need Projects: Patch' }));
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		await fireEvent.input(box(), { target: { value: 'x' } });
		await fireEvent.click(saveButton());
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission');
		expect(box().value).toBe('x');
		expect(saveButton().disabled).toBe(false);
	});

	it('says so when the text cannot be loaded, and offers no form', async () => {
		getMock.mockRejectedValue(new ApiError(500, 'GET'));
		render(ProjectInstructions, { projectID: PROJECT });
		expect((await screen.findByRole('alert')).textContent).toContain('500');
		expect(screen.queryByLabelText('Instructions')).toBeNull();
	});

	it("shows the organization's text read-only above the editor, and never saves it", async () => {
		getMock.mockResolvedValue({ body: 'mine', organization_instructions: 'ORG RULES' });
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		expect(screen.getByTestId('inherited-text').textContent).toBe('ORG RULES');
		expect(screen.getByRole('heading', { name: /From the organization/ })).toBeTruthy();
		expect(box().value).toBe('mine');
		await fireEvent.input(box(), { target: { value: 'changed' } });
		await fireEvent.click(saveButton());
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, 'changed'));
	});

	it('shows no organization block when the organization has none', async () => {
		render(ProjectInstructions, { projectID: PROJECT });
		await screen.findByLabelText('Instructions');
		expect(screen.queryByTestId('inherited-text')).toBeNull();
	});
});
