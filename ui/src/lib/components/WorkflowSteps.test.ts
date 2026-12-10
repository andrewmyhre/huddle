import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import WorkflowSteps from './WorkflowSteps.svelte';
import { ApiError } from '$lib/api';
import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { workflowGroupsRegistry, type WorkflowGroup, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
import { workflowLinksRegistry, type WorkflowGraphLinks, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';

// A workflow's step editor (IMM-2029, epic IMM-1997): one component over a
// registry. The registry is replaced here; its own calls are tested in
// api/workflowSteps.test.ts.

// The ceiling read (IMM-3094) is the Admin's: anyone else gets no hint, and a test must not reach the network.
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMe: vi.fn().mockResolvedValue(null),
		getResourceCeiling: vi.fn().mockRejectedValue(new Error('not the Admin')) };
});
vi.mock('$lib/api/workflowSteps', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowStepsRegistry: vi.fn() };
});
let workflowList: unknown[] = [];
vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn(() => ({ list: vi.fn(async () => workflowList) })) };
});
vi.mock('$lib/api/workflowLinks', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowLinksRegistry: vi.fn() };
});
vi.mock('$lib/api/workflowGroups', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowGroupsRegistry: vi.fn() };
});
Element.prototype.scrollIntoView = vi.fn();

const registryMock = vi.mocked(workflowStepsRegistry);
const linksMock = vi.mocked(workflowLinksRegistry);
const ORG = '33333333-3333-4333-8333-333333333333';
const WF = '11111111-1111-4111-8111-111111111111';

const step = (over: Partial<WorkflowStep> = {}): WorkflowStep =>
	({
		id: 's1',
		workflow_id: WF,
		name: 'Code',
		prompt: 'write the change',
		answers: [
			{ id: 'a-done', label: 'done', condition: 'when the change is finished' },
			{ id: 'a-stuck', label: 'stuck', condition: '' }
		],
		skill: 'issue-flow',
		profile: 'coder',
		memory_limit: '',
		memory_request: '',
		cpu_limit: '',
		position: 0,
		created_by: 'u1',
		updated_by: 'u1',
		created_at: '2026-12-01T00:00:00Z',
		updated_at: '2026-12-01T00:00:00Z',
		...over
	}) as WorkflowStep;


const groupsMock = vi.mocked(workflowGroupsRegistry);
const grp = (over: Partial<WorkflowGroup> = {}): WorkflowGroup => ({ id: 'g1', workflow_id: WF, label: 'Plan', color: 'blue', created_by: 'u1', updated_by: 'u1', created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z', ...over }) as WorkflowGroup;
/** The groups of the workflow (IMM-3170): none unless a test lists some. */
function stubGroups(list: WorkflowGroup[] = [], over: Partial<WorkflowGroupsRegistry> = {}) {
	const reg: WorkflowGroupsRegistry = {
		list: vi.fn(async () => list),
		create: vi.fn(async (b) => grp({ id: 'g-new', label: b.label, color: b.color ?? 'gray' })),
		patch: vi.fn(async (id, b) => grp({ id, ...b })),
		remove: vi.fn(async () => undefined),
		...over
	};
	groupsMock.mockReturnValue(reg);
	return reg;
}

const VALID = { ok: true, warnings: [] };
function stubLinks(graph: Partial<WorkflowGraphLinks> = {}, over: Partial<WorkflowLinksRegistry> = {}): WorkflowLinksRegistry {
	const reg: WorkflowLinksRegistry = {
		list: vi.fn(async () => ({ links: [], validation: VALID, ...graph })),
		set: vi.fn(async (from, answer, to) => ({ id: 'new', workflow_id: WF, from_step_id: from, answer_id: answer, to_step_id: to }) as WorkflowStepLink),
		remove: vi.fn(async () => undefined),
		...over
	};
	linksMock.mockReturnValue(reg);
	return reg;
}

function stub(over: Partial<WorkflowStepsRegistry> = {}): WorkflowStepsRegistry {
	stubLinks();
	stubGroups();
	const reg: WorkflowStepsRegistry = {
		list: vi.fn(async () => [step(), step({ id: 's2', name: 'Check', prompt: '', answers: [], skill: '', profile: '', position: 1 })]),
		create: vi.fn(async (b) => step({ id: 's3', name: b.name })),
		patch: vi.fn(async (id, b) => step({ id, name: b.name ?? 'x' })),
		remove: vi.fn(async () => undefined),
		setLayout: vi.fn(async () => []),
		...over
	};
	registryMock.mockReturnValue(reg);
	return reg;
}

const mount = (canManage: boolean, loadSkills?: () => Promise<{ names: string[]; complete: boolean } | null>, loadProfiles?: () => Promise<{ names: string[]; complete: boolean } | null>) =>
	render(WorkflowSteps, { orgID: ORG, workflowID: WF, canManage, ...(loadSkills ? { loadSkills } : {}), ...(loadProfiles ? { loadProfiles } : {}) });
async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'Workflow steps' });
	return within(list).getByText(name, { selector: '.name' }).closest('li') as HTMLElement;
}
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);
const submit = () => fireEvent.click(screen.getByRole('button', { name: /^(Add|Save) step$/ }));
const field = (label: string) => screen.getByLabelText(label) as HTMLInputElement;

beforeEach(() => {
	vi.clearAllMocks();
	workflowList = [];
});
afterEach(cleanup);

describe('prompt suggestions', () => {
	it('offers the declared inputs for {{ in the step form', async () => {
		stub();
		render(WorkflowSteps, { orgID: ORG, workflowID: WF, canManage: true, inputs: [{ name: 'issue', label: 'Issue id', required: true, description: 'The Linear id' }] });
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		const box = field('Prompt') as unknown as HTMLTextAreaElement;
		box.value = 'Do {{';
		box.setSelectionRange(5, 5);
		await fireEvent.input(box);
		expect(within(screen.getByRole('listbox', { name: 'Variables' })).getByRole('option').textContent).toContain('Issue id');
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('Do {{issue}}');
	});
});

describe('the step list', () => {
	it('lists the steps in order over this workflow’s registry, each with its prompt, skill, declared answers and the implicit Any', async () => {
		const reg = stub();
		mount(false);
		const code = await row('Code');
		expect(registryMock).toHaveBeenCalledWith(ORG, WF);
		expect(reg.list).toHaveBeenCalledTimes(1);
		expect(within(code).getByText('write the change')).toBeTruthy();
		expect(within(code).getByText('Skill: issue-flow')).toBeTruthy();
		expect(within(code).getByText('Profile: coder')).toBeTruthy();
		const answers = [...within(code).getByRole('list', { name: 'Answers of Code' }).querySelectorAll('.answer')].map((li) => li.textContent);
		expect(answers).toEqual(['done', 'stuck', 'Any']);
		// A step with no declared answers still shows its Any, and no empty prompt or skill line.
		const check = await row('Check');
		expect([...within(check).getByRole('list', { name: 'Answers of Check' }).querySelectorAll('.answer')].map((li) => li.textContent)).toEqual(['Any']);
		expect(within(check).queryByText(/^Skill:/)).toBeNull();
		expect(within(check).queryByText(/^Profile:/)).toBeNull();
		expect(check.querySelector('.prompt')).toBeNull();
		const names = [...document.querySelectorAll('ol li .name')].map((e) => e.textContent);
		expect(names).toEqual(['Code', 'Check']);
	});

	it('shows a reader no controls at all', async () => {
		stub();
		mount(false);
		await row('Code');
		expect(screen.queryByRole('button')).toBeNull();
		expect(screen.queryByRole('form')).toBeNull();
	});

	it('says there are no steps yet', async () => {
		stub({ list: vi.fn(async () => []) });
		mount(false);
		expect((await screen.findByText('This workflow has no steps yet.')).textContent).toBeTruthy();
	});

	it('treats a null answers list as none', async () => {
		stub({ list: vi.fn(async () => [step({ answers: null as never })]) });
		mount(false);
		const r = await row('Code');
		expect([...r.querySelectorAll('.answer')].map((li) => li.textContent)).toEqual(['Any']);
	});

	it.each([
		[403, 'You do not have permission to see this workflow’s steps.'],
		[500, 'Could not load the steps. Please try again.']
	])('says why a %i load failed', async (status, text) => {
		stub({ list: vi.fn(async () => Promise.reject(problem(status))) });
		mount(false);
		expect((await screen.findByRole('alert')).textContent).toBe(text);
	});
});

describe('adding a step', () => {
	it('sends the trimmed name, the prompt, the non-blank answers and the skill, then reloads and says so', async () => {
		const reg = stub();
		mount(true, async () => ({ names: ['code-review'], complete: true }), async () => ({ names: ['reviewer'], complete: true }));
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.input(field('Name'), { target: { value: '  Review ' } });
		await fireEvent.input(field('Prompt'), { target: { value: 'review it' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.input(field('Answer 1'), { target: { value: ' blocking ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.input(field('Answer 3'), { target: { value: 'clean' } });
		await waitFor(() => expect(within(field('Skill (optional)')).getByRole('option', { name: 'code-review' })).toBeTruthy());
		await fireEvent.change(field('Skill (optional)'), { target: { value: 'code-review' } });
		await fireEvent.change(field('Profile (optional)'), { target: { value: 'reviewer' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalledTimes(1));
		// The blank second row is left out, and everything is trimmed.
		expect(reg.create).toHaveBeenCalledWith({ name: 'Review', prompt: 'review it', answers: [{ label: 'blocking', condition: '' }, { label: 'clean', condition: '' }], skill: 'code-review', profile: 'reviewer' });
		expect((await screen.findByRole('status')).textContent).toBe('Review added.');
		expect(reg.list).toHaveBeenCalledTimes(2);
		expect(screen.queryByRole('form')).toBeNull();
	});

	it('refuses a blank name without calling the server', async () => {
		const reg = stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe('Give the step a name.');
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('shows the server’s refusal of an answer named Any, and keeps the form open with what was typed', async () => {
		stub({ create: vi.fn(async () => Promise.reject(problem(422, '"Any" is reserved'))) });
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.input(field('Name'), { target: { value: 'X' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.input(field('Answer 1'), { target: { value: 'any' } });
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe('That step was not saved: "Any" is reserved');
		expect(field('Name').value).toBe('X');
		expect(field('Answer 1').value).toBe('any');
	});

	it('removes an answer row, and stops offering more at 20', async () => {
		stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.input(field('Answer 1'), { target: { value: 'first' } });
		await fireEvent.input(field('Answer 2'), { target: { value: 'second' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Remove answer 1' }));
		expect(field('Answer 1').value).toBe('second');
		expect(screen.queryByLabelText('Answer 2')).toBeNull();
		for (let i = 0; i < 19; i++) await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		expect((screen.getByRole('button', { name: 'Add an answer' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('cancels the form', async () => {
		stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('form')).toBeNull();
		expect(screen.getByRole('button', { name: 'Add a step' })).toBeTruthy();
	});
});

const options = (label: string) => [...field(label).querySelectorAll('option')].map((o) => o.textContent);

describe('the skill and profile pickers', () => {
	it('are selects with None first and the loaded names, sorted and without repeats', async () => {
		stub();
		mount(true, async () => ({ names: ['zeta', 'alpha', 'zeta'], complete: true }), async () => ({ names: ['reviewer', 'coder'], complete: true }));
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(options('Skill (optional)')).toEqual(['None', 'alpha', 'zeta', 'Other…']));
		expect(options('Profile (optional)')).toEqual(['None', 'coder', 'reviewer', 'Other…']);
		expect(field('Skill (optional)').tagName).toBe('SELECT');
		expect(field('Profile (optional)').tagName).toBe('SELECT');
		expect(field('Skill (optional)').value).toBe('');
	});

	it('take a name that is not listed through Other, for a project’s own skill or profile', async () => {
		const reg = stub();
		mount(true, async () => ({ names: ['alpha'], complete: true }), async () => ({ names: ['coder'], complete: true }));
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(options('Skill (optional)')).toContain('alpha'));
		await fireEvent.input(field('Name'), { target: { value: 'N' } });
		await fireEvent.change(field('Skill (optional)'), { target: { value: '__other__' } });
		await fireEvent.input(screen.getByLabelText('Skill (optional) name'), { target: { value: 'a-project-only-skill' } });
		await fireEvent.change(field('Profile (optional)'), { target: { value: '__other__' } });
		await fireEvent.input(screen.getByLabelText('Profile (optional) name'), { target: { value: 'proj-profile' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith(expect.objectContaining({ skill: 'a-project-only-skill', profile: 'proj-profile' })));
	});

	it('keep a name that is no longer listed, marked as not in this organization, and save it unchanged', async () => {
		const reg = stub();
		mount(true, async () => ({ names: ['alpha'], complete: true }), async () => ({ names: ['reviewer'], complete: true }));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(options('Skill (optional)')).toContain('issue-flow (not in this organization)'));
		expect(options('Profile (optional)')).toContain('coder (not in this organization)');
		expect(field('Skill (optional)').value).toBe('issue-flow');
		expect(field('Profile (optional)').value).toBe('coder');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ skill: 'issue-flow', profile: 'coder' })));
	});

	it('show no mark when the role cannot read the lists (a Workflow Manager), and save the value unchanged', async () => {
		const reg = stub();
		mount(true, async () => null, async () => null);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(options('Skill (optional)')).toEqual(['None', 'issue-flow', 'Other…']));
		expect(options('Profile (optional)')).toEqual(['None', 'coder', 'Other…']);
		expect(options('Skill (optional)').join()).not.toContain('not in this organization');
		expect(field('Skill (optional)').value).toBe('issue-flow');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ skill: 'issue-flow', profile: 'coder' })));
	});

	it('close Other when another step is edited', async () => {
		stub({ list: vi.fn(async () => [step(), step({ id: 's2', name: 'Check', skill: 'alpha', profile: '', position: 1 })]) });
		mount(true, async () => ({ names: ['alpha'], complete: true }), async () => ({ names: ['coder'], complete: true }));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(options('Skill (optional)')).toContain('alpha'));
		await fireEvent.change(field('Skill (optional)'), { target: { value: '__other__' } });
		expect(screen.getByLabelText('Skill (optional) name')).toBeTruthy();
		await fireEvent.click(within(await row('Check')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(field('Skill (optional)').value).toBe('alpha'));
		expect(screen.queryByLabelText('Skill (optional) name')).toBeNull();
	});

	it('show the current value without a mark while the lists load', async () => {
		stub();
		mount(true, () => new Promise<never>(() => {}), () => new Promise<never>(() => {}));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		expect(field('Skill (optional)').value).toBe('issue-flow');
		expect(options('Skill (optional)').join()).not.toContain('not in this organization');
	});

	it('fall back to the text input with a note when a list cannot be loaded', async () => {
		const reg = stub();
		mount(true, async () => Promise.reject(new Error('403')), async () => Promise.reject(new Error('403')));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(field('Skill (optional)').tagName).toBe('INPUT'));
		expect(field('Profile (optional)').tagName).toBe('INPUT');
		expect(screen.getAllByText('The list could not be loaded, so type the name.')).toHaveLength(2);
		await fireEvent.input(field('Skill (optional)'), { target: { value: 'typed' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ skill: 'typed', profile: 'coder' })));
	});
});

describe('editing a step', () => {
	it('opens with the step’s values and sends all four fields, with the ones kept', async () => {
		const reg = stub();
		mount(true);
		const r = await row('Code');
		await fireEvent.click(within(r).getByRole('button', { name: /Edit/ }));
		expect(field('Name').value).toBe('Code');
		expect(field('Prompt').value).toBe('write the change');
		expect(field('Answer 1').value).toBe('done');
		expect(field('Answer 2').value).toBe('stuck');
		expect(field('When to pick answer 1 (optional)').value).toBe('when the change is finished');
		expect(field('When to pick answer 2 (optional)').value).toBe('');
		expect(field('Skill (optional)').value).toBe('issue-flow');
		expect(field('Profile (optional)').value).toBe('coder');
		await fireEvent.input(field('Name'), { target: { value: 'Build' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect(reg.patch).toHaveBeenCalledWith('s1', { name: 'Build', prompt: 'write the change', answers: [
				{ id: 'a-done', label: 'done', condition: 'when the change is finished' },
				{ id: 'a-stuck', label: 'stuck', condition: '' }
			], skill: 'issue-flow', profile: 'coder' });
		expect((await screen.findByRole('status')).textContent).toBe('Build saved.');
	});

	it('shows an answer’s condition to a reader and sends an edited or cleared one', async () => {
		const reg = stub();
		mount(true);
		const r = await row('Code');
		expect(within(r).getByText('When: when the change is finished')).toBeTruthy();
		expect(within(r).queryAllByText(/^When:/)).toHaveLength(1);
		await fireEvent.click(within(r).getByRole('button', { name: /Edit/ }));
		await fireEvent.input(field('When to pick answer 1 (optional)'), { target: { value: '  when it is done  ' } });
		await fireEvent.input(field('When to pick answer 2 (optional)'), { target: { value: 'when blocked' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ answers: [{ id: 'a-done', label: 'done', condition: 'when it is done' }, { id: 'a-stuck', label: 'stuck', condition: 'when blocked' }] }));
	});

	it('keeps an answer’s id through a rename and a removal, and sends a new answer without one', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await fireEvent.input(field('Answer 1'), { target: { value: 'finished' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Remove answer 2' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.input(field('Answer 2'), { target: { value: 'new one' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ answers: [{ id: 'a-done', label: 'finished', condition: 'when the change is finished' }, { label: 'new one', condition: '' }] }));
	});

	it('clears the profile by sending an empty one, and sends a changed one trimmed', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await fireEvent.change(field('Profile (optional)'), { target: { value: '' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ profile: '' })));
	});

	it('clears the skill by sending an empty one', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await fireEvent.change(field('Skill (optional)'), { target: { value: '' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ skill: '' })));
	});

	it('shows a 409 in the server’s words and closes the form and reloads on a 404', async () => {
		const patch = vi.fn().mockRejectedValueOnce(problem(409, 'a step with that name already exists in this workflow')).mockRejectedValueOnce(problem(404));
		const reg = stub({ patch });
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe('a step with that name already exists in this workflow');
		expect(screen.getByRole('form', { name: 'Edit a step' })).toBeTruthy();
		await submit();
		await waitFor(() => expect(screen.queryByRole('form')).toBeNull());
		expect(reg.list).toHaveBeenCalledTimes(2);
	});
});

describe('moving a step', () => {
	it('moves a step up or down by one place and reloads', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Move down/ }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { position: 1 }));
		expect((await screen.findByRole('status')).textContent).toBe('Code moved to place 2.');
		expect(reg.list).toHaveBeenCalledTimes(2);
		await fireEvent.click(within(await row('Check')).getByRole('button', { name: /Move up/ }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s2', { position: 0 }));
	});

	it('cannot move the first step up or the last one down', async () => {
		stub();
		mount(true);
		expect((within(await row('Code')).getByRole('button', { name: /Move up/ }) as HTMLButtonElement).disabled).toBe(true);
		expect((within(await row('Code')).getByRole('button', { name: /Move down/ }) as HTMLButtonElement).disabled).toBe(false);
		expect((within(await row('Check')).getByRole('button', { name: /Move down/ }) as HTMLButtonElement).disabled).toBe(true);
		expect((within(await row('Check')).getByRole('button', { name: /Move up/ }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('says why a move failed, and reloads when the step is gone', async () => {
		const reg = stub({ patch: vi.fn(async () => Promise.reject(problem(404))) });
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Move down/ }));
		expect((await screen.findByRole('alert')).textContent).toBe('That step or workflow is already gone.');
		expect(reg.list).toHaveBeenCalledTimes(2);
	});
});

describe('deleting a step', () => {
	it('asks first, names the step, and deletes only on confirm', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Delete/ }));
		expect(screen.getByRole('alertdialog').textContent).toContain('Delete Code?');
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Cancel' }));
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('s1'));
		expect((await screen.findByRole('status')).textContent).toBe('Code deleted.');
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('shows a refusal and reloads when the step was already gone', async () => {
		const reg = stub({ remove: vi.fn(async () => Promise.reject(problem(404))) });
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toBe('That step or workflow is already gone.');
		expect(reg.list).toHaveBeenCalledTimes(2);
	});

	it('closes the open edit form when its step is deleted', async () => {
		stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		expect(screen.getByRole('form')).toBeTruthy();
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(screen.queryByRole('form')).toBeNull());
	});
});

// Links (IMM-2030): a target picker on every output, the verdict inline.
describe('linking steps', () => {
	const link = (over: Partial<WorkflowStepLink>): WorkflowStepLink =>
		({ id: 'l1', workflow_id: WF, from_step_id: 's1', answer_id: null, to_step_id: null, created_by: 'u', created_at: '2026-12-01T00:00:00Z', ...over }) as WorkflowStepLink;
	const picker = (r: HTMLElement, label: string, stepName = 'Code') => within(r).getByLabelText(`Next step after ${label} of ${stepName}`) as HTMLSelectElement;

	it('offers every output, each declared answer and Any, a picker of the workflow’s steps, End and no link, set from the links', async () => {
		stub();
		stubLinks({ links: [link({ id: 'l1', answer_id: 'a-done', to_step_id: 's2' }), link({ id: 'l2', answer_id: null, to_step_id: null })] });
		mount(true);
		const code = await row('Code');
		const done = picker(code, 'done');
		expect([...done.options].map((o) => `${o.value}:${o.textContent}`)).toEqual([':Follows Any', 's1:Code', 's2:Check', 'end:End']);
		expect(done.value).toBe('s2');
		expect(picker(code, 'Any').value).toBe('end');
		expect([...picker(code, 'Any').options][0].textContent).toBe('Ends the run (no link)');
		expect(picker(code, 'stuck').value).toBe('');
	});

	it('links an answer to a step, Any to End and clears a link, one request each, then reloads the verdict', async () => {
		stub();
		const reg = stubLinks({ links: [link({ id: 'l9', answer_id: 'a-stuck', to_step_id: 's2' })] });
		mount(true);
		const code = await row('Code');
		await fireEvent.change(picker(code, 'done'), { target: { value: 's2' } });
		await waitFor(() => expect(reg.set).toHaveBeenCalledWith('s1', 'a-done', 's2'));
		await fireEvent.change(picker(code, 'Any'), { target: { value: 'end' } });
		await waitFor(() => expect(reg.set).toHaveBeenCalledWith('s1', null, null));
		await fireEvent.change(picker(code, 'stuck'), { target: { value: '' } });
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('l9'));
		expect(reg.set).toHaveBeenCalledTimes(2);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(4));
	});

	it('clearing an output that has no link calls nothing', async () => {
		stub();
		const reg = stubLinks();
		mount(true);
		const code = await row('Code');
		await fireEvent.change(picker(code, 'done'), { target: { value: '' } });
		expect(reg.remove).not.toHaveBeenCalled();
		expect(reg.set).not.toHaveBeenCalled();
	});

	it('shows the server’s words when a link is refused and reloads', async () => {
		stub();
		const reg = stubLinks({}, { set: vi.fn(async () => Promise.reject(problem(422, 'to_step_id is not a step of this workflow'))) });
		mount(true);
		const code = await row('Code');
		await fireEvent.change(picker(code, 'done'), { target: { value: 's2' } });
		expect((await screen.findByRole('alert')).textContent).toBe('That link was not saved: to_step_id is not a step of this workflow');
		expect(reg.list).toHaveBeenCalledTimes(2);
	});

	it('shows the warnings on the step they are about, as warnings and not errors, with a summary', async () => {
		stub();
		stubLinks({
			validation: {
				ok: false,
				warnings: [
					{ kind: 'unreachable', step_id: 's2', message: 'step "Check" cannot be reached from the first step' },
					{ kind: 'no_exit', step_id: 's2', message: 'step "Check" is in a loop with no way out' }
				]
			}
		});
		mount(false);
		const check = await row('Check');
		expect([...check.querySelectorAll('.warning')].map((e) => e.textContent)).toEqual([
			'step "Check" cannot be reached from the first step',
			'step "Check" is in a loop with no way out'
		]);
		expect((await row('Code')).querySelector('.warning')).toBeNull();
		expect((await screen.findByText(/Check this workflow/)).textContent).toContain('2 warnings');
		// Warnings are not errors: nothing is an alert, and the wording never says the workflow cannot run or be saved.
		expect(screen.queryByRole('alert')).toBeNull();
		expect(document.body.textContent).not.toMatch(/cannot run|problem|dead end/i);
		cleanup();
		stub();
		stubLinks({ validation: { ok: false, warnings: [{ kind: 'no_exit', step_id: 's1', message: 'm' }] } });
		mount(false);
		expect((await screen.findByText(/Check this workflow/)).textContent).toContain('1 warning.');
		cleanup();
		stub();
		mount(false);
		expect((await screen.findByText('No warnings.')).textContent).toBeTruthy();
	});

	it('shows a reader the targets as text, with no picker, and an unlinked answer following Any', async () => {
		stub();
		stubLinks({ links: [link({ id: 'l1', answer_id: 'a-done', to_step_id: 's2' }), link({ id: 'l2', answer_id: null, to_step_id: 's1' })] });
		mount(false);
		const code = await row('Code');
		expect(within(code).queryByRole('combobox')).toBeNull();
		const text = [...code.querySelectorAll('.output')].map((o) => `${o.querySelector('.answer')?.textContent}>${o.querySelector('.target-text')?.textContent}`);
		expect(text).toEqual(['done>Check', 'stuck>Code (follows Any)', 'Any>Code']);
	});

	it('reads an Any link to End as End, an unlinked output as ending the run and a link to a deleted step by that name', async () => {
		stub();
		stubLinks({ links: [link({ id: 'l1', answer_id: null, to_step_id: null }), link({ id: 'l2', answer_id: 'a-done', to_step_id: 'gone' })] });
		mount(false);
		const code = await row('Code');
		const text = [...code.querySelectorAll('.output')].map((o) => o.querySelector('.target-text')?.textContent);
		expect(text).toEqual(['a deleted step', 'End (follows Any)', 'End']);
		const check = await row('Check');
		expect(check.querySelector('.target-text')?.textContent).toBe('Ends the run');
	});

	it('shows an answer with no link and no Any link as ending the run, to a reader and in the picker', async () => {
		stub();
		stubLinks({ links: [link({ id: 'l2', answer_id: 'a-done', to_step_id: 's2' })] });
		mount(false);
		const code = await row('Code');
		const text = [...code.querySelectorAll('.output')].map((o) => `${o.querySelector('.answer')?.textContent}>${o.querySelector('.target-text')?.textContent}`);
		expect(text).toEqual(['done>Check', 'stuck>Ends the run', 'Any>Ends the run']);
		cleanup();
		stub();
		stubLinks({ links: [link({ id: 'l2', answer_id: 'a-done', to_step_id: 's2' })] });
		mount(true);
		expect(picker(await row('Code'), 'Any').value).toBe('');
	});

	it('says so when the links cannot be loaded, and still shows the steps', async () => {
		stub();
		stubLinks({}, { list: vi.fn(async () => Promise.reject(problem(500))) });
		mount(false);
		expect((await screen.findByRole('alert')).textContent).toBe('Could not load the links. Please try again.');
		await row('Code');
		cleanup();
		stub();
		stubLinks({}, { list: vi.fn(async () => Promise.reject(problem(403))) });
		mount(false);
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to see this workflow’s links.');
	});

	it('reloads the links after a step is deleted, which removes the links to it', async () => {
		stub();
		const reg = stubLinks();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('has a picker for each of the four outputs of the two steps', async () => {
		stub();
		stubLinks();
		mount(true);
		await row('Code');
		expect(document.querySelectorAll('select.target').length).toBe(4);
	});

	it('show no mark when only one tier was read (an Organization Admin who is not a global Admin)', async () => {
		stub();
		mount(true, async () => ({ names: ['alpha'], complete: false }), async () => ({ names: ['reviewer'], complete: false }));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(options('Skill (optional)')).toContain('alpha'));
		expect(options('Skill (optional)')).toEqual(['None', 'alpha', 'issue-flow', 'Other…']);
		expect(options('Profile (optional)')).toEqual(['None', 'reviewer', 'coder', 'Other…']);
		expect(field('Skill (optional)').value).toBe('issue-flow');
	});

	it('mark an unknown value when both tiers were read', async () => {
		stub();
		mount(true, async () => ({ names: ['alpha', 'beta'], complete: true }), async () => ({ names: ['reviewer'], complete: true }));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(options('Skill (optional)')).toContain('issue-flow (not in this organization)'));
	});

	it('do not list a partial name typed in Other as an option', async () => {
		stub();
		mount(true, async () => ({ names: ['alpha'], complete: true }), async () => ({ names: ['coder'], complete: true }));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await waitFor(() => expect(options('Skill (optional)')).toContain('alpha'));
		await fireEvent.change(field('Skill (optional)'), { target: { value: '__other__' } });
		await fireEvent.input(screen.getByLabelText('Skill (optional) name'), { target: { value: 'par' } });
		expect(options('Skill (optional)').join()).not.toContain('par');
	});
});

describe('the Advanced limits (IMM-3094)', () => {
	const openAdvanced = () => fireEvent.click(screen.getByRole('button', { name: /Advanced/ }));

	it('is collapsed, with aria-expanded, and has a labelled field for each limit', async () => {
		stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		const toggle = screen.getByRole('button', { name: /Advanced/ });
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		await openAdvanced();
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		expect(field('Memory limit (optional)').placeholder).toBe('e.g. 4Gi');
		expect(field('Memory request (optional)')).toBeTruthy();
		expect(field('CPU limit (optional)')).toBeTruthy();
		expect(screen.getByText(/inherits from the profile, then the image/i)).toBeTruthy();
	});

	it('sends the three fields on create, leaving empty ones out', async () => {
		const reg = stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.input(field('Name'), { target: { value: 'Build' } });
		await openAdvanced();
		await fireEvent.input(field('Memory limit (optional)'), { target: { value: '4Gi' } });
		await fireEvent.input(field('CPU limit (optional)'), { target: { value: '2' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		const body = vi.mocked(reg.create).mock.calls[0][0];
		expect(body.memory_limit).toBe('4Gi');
		expect(body.cpu_limit).toBe('2');
		expect(body.memory_request).toBeUndefined();
	});

	it('clearing a field on a step sends null', async () => {
		const reg = stub({ list: vi.fn(async () => [step({ memory_limit: '4Gi', cpu_limit: '2' })]) });
		mount(true);
		const code = await row('Code');
		expect(within(code).getByText('Limits: 4Gi / 2 CPU')).toBeTruthy();
		await fireEvent.click(within(code).getByRole('button', { name: /^Edit/ }));
		await openAdvanced();
		expect(field('Memory limit (optional)').value).toBe('4Gi');
		await fireEvent.input(field('Memory limit (optional)'), { target: { value: '' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalled());
		const body = vi.mocked(reg.patch).mock.calls[0][1];
		expect(body.memory_limit).toBeNull();
		expect(body.cpu_limit).toBe('2');
	});

	it('refuses 9Gi and abc before calling the server', async () => {
		const reg = stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.input(field('Name'), { target: { value: 'Build' } });
		await openAdvanced();
		await fireEvent.input(field('Memory limit (optional)'), { target: { value: '9Gi' } });
		await submit();
		expect((await screen.findByRole('alert')).textContent).toMatch(/over the most allowed, 8Gi/);
		await fireEvent.input(field('Memory limit (optional)'), { target: { value: 'abc' } });
		await submit();
		await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/not a Kubernetes quantity/));
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('shows the server’s 422 message', async () => {
		stub({ create: vi.fn(async () => Promise.reject(problem(422, 'memory request is over the memory limit'))) });
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.input(field('Name'), { target: { value: 'Build' } });
		await openAdvanced();
		await fireEvent.input(field('Memory limit (optional)'), { target: { value: '4Gi' } });
		await submit();
		expect((await screen.findByRole('alert')).textContent).toContain('memory request is over the memory limit');
	});
});


// ---- visual step groups (IMM-3170) ------------------------------------------------------------------------------

describe('step groups', () => {
	const three = () => [step({ group_id: 'g1' }), step({ id: 's2', name: 'Check', prompt: '', answers: [], skill: '', profile: '', position: 1, group_id: 'g1' }), step({ id: 's3', name: 'Ship', prompt: '', answers: [], skill: '', profile: '', position: 2 })];
	const withGroups = (list = [grp(), grp({ id: 'g-empty', label: 'Later', color: 'red' })]) => {
		const reg = stub({ list: vi.fn(async () => three()) });
		const groups = stubGroups(list);
		return { reg, groups };
	};

	it('shows the group as a heading where a run of its steps starts, and a heading where steps leave groups', async () => {
		withGroups();
		mount(false);
		await row('Code');
		const list = screen.getByRole('list', { name: 'Workflow steps' });
		const heads = within(list).getAllByRole('heading').map((h) => h.textContent);
		expect(heads).toEqual(['Plan', 'No group']);
		// Plan comes first, before Code; the heading for no group sits before Ship.
		const items = [...list.children].map((li) => li.textContent ?? '');
		expect(items[0]).toContain('Plan');
		expect(items[1]).toContain('Code');
		expect(items[2]).toContain('Check');
		expect(items[3]).toContain('No group');
		expect(items[4]).toContain('Ship');
	});

	it('draws no heading when the workflow has no groups', async () => {
		stub();
		mount(false);
		await row('Code');
		expect(within(screen.getByRole('list', { name: 'Workflow steps' })).queryAllByRole('heading')).toEqual([]);
	});

	it('gives a reader the headings and nothing to change', async () => {
		withGroups();
		mount(false);
		await row('Code');
		expect(screen.queryByRole('region', { name: 'Groups' })).toBeNull();
		expect(screen.queryByLabelText('Name of the new group')).toBeNull();
	});

	it('puts a step in a group from its form, sending the group only when it changed', async () => {
		const { reg } = withGroups();
		mount(true);
		await fireEvent.click(within(await row('Ship')).getByRole('button', { name: /^Edit/ }));
		const pick = screen.getByLabelText('Group (optional)') as HTMLSelectElement;
		expect(pick.value).toBe('');
		await fireEvent.change(pick, { target: { value: 'g1' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', expect.objectContaining({ group_id: 'g1' })));
	});

	it('sends no group when it was not changed', async () => {
		const { reg } = withGroups();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /^Edit/ }));
		expect((screen.getByLabelText('Group (optional)') as HTMLSelectElement).value).toBe('g1');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalled());
		expect((reg.patch as any).mock.calls[0][1]).not.toHaveProperty('group_id');
	});

	it('takes a step out of its group with No group (null)', async () => {
		const { reg } = withGroups();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /^Edit/ }));
		await fireEvent.change(screen.getByLabelText('Group (optional)'), { target: { value: '' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ group_id: null })));
	});

	it('adds a new step to a group in a second write, since the create route has no group', async () => {
		const { reg } = withGroups();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.input(field('Name'), { target: { value: 'Deploy' } });
		await fireEvent.change(screen.getByLabelText('Group (optional)'), { target: { value: 'g1' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { group_id: 'g1' }));
		expect((reg.create as any).mock.calls[0][0]).not.toHaveProperty('group_id');
	});

	it('adds, renames, recolours and deletes groups (the delete after a confirmation that says the steps stay)', async () => {
		const { groups } = withGroups();
		mount(true);
		await row('Code');
		await fireEvent.input(screen.getByLabelText('Name of the new group'), { target: { value: ' Release ' } });
		await fireEvent.change(screen.getByLabelText('Colour of the new group'), { target: { value: 'teal' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a group' }));
		await waitFor(() => expect(groups.create).toHaveBeenCalledWith({ label: 'Release', color: 'teal' }));
		await fireEvent.change(await screen.findByLabelText('Name of group Plan'), { target: { value: 'Build' } });
		await waitFor(() => expect(groups.patch).toHaveBeenCalledWith('g1', { label: 'Build' }));
		await fireEvent.change(await screen.findByLabelText('Colour of group Plan'), { target: { value: 'green' } });
		await waitFor(() => expect(groups.patch).toHaveBeenCalledWith('g1', { color: 'green' }));
		await fireEvent.click(await screen.findByRole('button', { name: /^Delete group Later/ }));
		expect(groups.remove).not.toHaveBeenCalled();
		const dialog = screen.getByRole('alertdialog', { name: 'Delete group Later?' });
		expect(dialog.textContent).toContain('Its steps stay');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete group' }));
		await waitFor(() => expect(groups.remove).toHaveBeenCalledWith('g-empty'));
	});

	it('says what the server refused for a group', async () => {
		const { groups } = withGroups();
		(groups.create as any).mockRejectedValueOnce(problem(422, 'a workflow may have at most 50 groups'));
		mount(true);
		await row('Code');
		await fireEvent.input(screen.getByLabelText('Name of the new group'), { target: { value: 'One more' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a group' }));
		expect((await screen.findByRole('alert')).textContent).toContain('a workflow may have at most 50 groups');
	});
});

describe('step kinds in the list editor (IMM-3169)', () => {
	const link = (over: Partial<WorkflowStepLink>): WorkflowStepLink =>
		({ id: 'l1', workflow_id: WF, from_step_id: 's1', answer_id: null, to_step_id: null, created_by: 'u', created_at: '2026-12-01T00:00:00Z', ...over }) as WorkflowStepLink;
	const kinds = () => [
		step(),
		step({ id: 's2', name: 'Check', prompt: '', answers: [], skill: '', profile: '', position: 1 }),
		step({ id: 'j1', name: 'Wait', kind: 'join', prompt: '', answers: [], skill: '', profile: '', position: 2 } as Partial<WorkflowStep>),
		step({ id: 'w1', name: 'Run child', kind: 'sub_workflow', call_workflow_id: 'wf-child', input_map: { topic: 'x' }, prompt: '', answers: [], skill: '', profile: '', position: 3 } as Partial<WorkflowStep>),
		step({ id: 'f1', name: 'Each leaf', kind: 'for_each', call_workflow_id: 'wf-child', list_path: 'steps.check.output', concurrency: 2, prompt: '', answers: [], skill: '', profile: '', position: 4 } as Partial<WorkflowStep>)
	];

	it('shows the kind of each step and what a call step runs', async () => {
		workflowList = [{ id: 'wf-child', name: 'Child flow', inputs: [] }];
		stub({ list: vi.fn(async () => kinds()) });
		mount(false);
		const wait = await row('Wait');
		expect(wait.textContent).toContain('Join');
		expect(wait.textContent).toContain('Waits for every branch');
		await waitFor(async () => expect((await row('Each leaf')).textContent).toContain('Runs Child flow for each item of steps.check.output, 2 at a time.'));
		expect((await row('Run child')).textContent).toContain('Runs Child flow.');
	});

	it('adds a join: only a name and the kind are sent', async () => {
		const reg = stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.change(field('Kind'), { target: { value: 'join' } });
		expect(screen.queryByLabelText('Prompt')).toBeNull();
		expect(screen.queryByRole('group', { name: 'Answers' })).toBeNull();
		await fireEvent.input(field('Name'), { target: { value: 'Wait' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'Wait', kind: 'join' }));
	});

	it('adds a sub-workflow with its workflow, mapping and answers', async () => {
		workflowList = [{ id: 'wf-child', name: 'Child flow', inputs: [{ name: 'topic', label: 'Topic', required: true }] }];
		const reg = stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.change(field('Kind'), { target: { value: 'sub_workflow' } });
		await fireEvent.input(field('Name'), { target: { value: 'Run child' } });
		await waitFor(() => expect(within(field('Workflow to run')).getByRole('option', { name: 'Child flow' })).toBeTruthy());
		await fireEvent.change(field('Workflow to run'), { target: { value: 'wf-child' } });
		await fireEvent.input(field('Topic (required)'), { target: { value: 'the {{' + 'issue}}' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer' }));
		await fireEvent.input(field('Answer 1'), { target: { value: 'pass' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'Run child', kind: 'sub_workflow', answers: [{ label: 'pass', condition: '' }], call_workflow_id: 'wf-child', input_map: { topic: 'the {{issue}}' } }));
	});

	it('adds a for-each with a list and a concurrency, and cannot change the kind of an existing step', async () => {
		workflowList = [{ id: 'wf-child', name: 'Child flow', inputs: [] }];
		const reg = stub({ list: vi.fn(async () => kinds()) });
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.change(field('Kind'), { target: { value: 'for_each' } });
		await fireEvent.input(field('Name'), { target: { value: 'Every leaf' } });
		await waitFor(() => expect(within(field('Workflow to run for each item')).getByRole('option', { name: 'Child flow' })).toBeTruthy());
		await fireEvent.change(field('Workflow to run for each item'), { target: { value: 'wf-child' } });
		// A new step is not linked yet, so no earlier step can offer it a list: the menu says so.
		expect(within(field('List to go over')).getAllByRole('option')).toHaveLength(1);
		await fireEvent.change(field('Items at once'), { target: { value: '4' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'Every leaf', kind: 'for_each', call_workflow_id: 'wf-child', input_map: {}, list_path: '', concurrency: 4 }));
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /^Edit/ }));
		expect((field('Kind') as unknown as HTMLSelectElement).disabled).toBe(true);
	});

	it('adds a parallel next step to an output with one link, with add true', async () => {
		stub({ list: vi.fn(async () => kinds()) });
		const reg = stubLinks({ links: [link({ id: 'l1', answer_id: 'a-done', to_step_id: 's2' })] });
		mount(true);
		const code = await row('Code');
		const add = within(code).getByLabelText('Add a parallel next step after done of Code') as HTMLSelectElement;
		expect([...add.options].map((o) => o.textContent)).not.toContain('Check');
		await fireEvent.change(add, { target: { value: 'j1' } });
		await waitFor(() => expect(reg.set).toHaveBeenCalledWith('s1', 'a-done', 'j1', true));
	});

	it('lists the branches of a split, each with its own remove, and removes only that one', async () => {
		stub({ list: vi.fn(async () => kinds()) });
		const reg = stubLinks({ links: [link({ id: 'l1', answer_id: 'a-done', to_step_id: 's2' }), link({ id: 'l2', answer_id: 'a-done', to_step_id: 'j1' })] });
		mount(true);
		const code = await row('Code');
		expect(within(code).getByRole('list', { name: 'Parallel next steps after done of Code' }).textContent).toContain('Check');
		expect(within(code).queryByLabelText('Next step after done of Code')).toBeNull();
		await fireEvent.click(within(code).getByRole('button', { name: 'Remove the link from done of Code to Wait' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('l2'));
		expect(reg.remove).toHaveBeenCalledTimes(1);
	});

	it('tells a reader every target of a split', async () => {
		stub({ list: vi.fn(async () => kinds()) });
		stubLinks({ links: [link({ id: 'l1', answer_id: 'a-done', to_step_id: 's2' }), link({ id: 'l2', answer_id: 'a-done', to_step_id: 'j1' })] });
		mount(false);
		expect((await row('Code')).textContent).toContain('Check and Wait (in parallel)');
	});
});

describe('step outputs (IMM-3176)', () => {
	const select = (label: string) => screen.getByLabelText(label) as HTMLSelectElement;
	const click = (name: string) => fireEvent.click(screen.getByRole('button', { name }));

	it('adds a list of text with a label and a type, without typing JSON or a name, and saves it', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		expect(screen.queryByLabelText('Output 1 label')).toBeNull();
		await click('Add an output');
		await fireEvent.input(field('Output 1 label'), { target: { value: 'Issue ids' } });
		await fireEvent.change(select('Output 1 type'), { target: { value: 'text_list' } });
		expect(screen.getByText('output.issue_ids')).toBeTruthy();
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ output_fields: [{ name: 'issue_ids', label: 'Issue ids', type: 'text_list', description: '' }] }));
	});

	it('nests rows for a list of objects, and refuses one with no fields', async () => {
		const reg = stub();
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await click('Add an output');
		await fireEvent.input(field('Output 1 label'), { target: { value: 'Leaves' } });
		await fireEvent.change(select('Output 1 type'), { target: { value: 'object_list' } });
		// A first item field is offered, and a list of objects is not a choice inside it.
		expect(field('Output 1 item field 1 label')).toBeTruthy();
		expect([...select('Output 1 item field 1 type').options].map((o) => o.value)).toEqual(['text', 'number', 'yes_no', 'text_list']);
		await click('Remove item field 1 of output 1');
		await submit();
		expect((await screen.findByRole('alert')).textContent).toContain('at least one field');
		expect(reg.patch).not.toHaveBeenCalled();
		await click('Add a field to each item');
		await fireEvent.input(field('Output 1 item field 1 label'), { target: { value: 'Id' } });
		await click('Add a field to each item');
		await fireEvent.input(field('Output 1 item field 2 label'), { target: { value: 'Size' } });
		await fireEvent.change(select('Output 1 item field 2 type'), { target: { value: 'number' } });
		await click('Move item field 2 of output 1 up');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		const body = (reg.patch as ReturnType<typeof vi.fn>).mock.calls[0][1];
		expect(body.output_fields).toEqual([
			{ name: 'leaves', label: 'Leaves', type: 'object_list', description: '', fields: [
				{ name: 'size', label: 'Size', type: 'number', description: '' },
				{ name: 'id', label: 'Id', type: 'text', description: '' }
			] }
		]);
	});

	it('shows what a step declares, keeps a saved name when the label changes, and reorders and removes rows', async () => {
		const reg = stub({
			list: vi.fn(async () => [step({ output_fields: [
				{ name: 'a', label: 'A', type: 'text', description: '' },
				{ name: 'b', label: 'B', type: 'yes_no', description: 'ok?' }
			] })])
		});
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		expect(field('Output 1 label').value).toBe('A');
		expect(select('Output 2 type').value).toBe('yes_no');
		expect(field('Output 2 description').value).toBe('ok?');
		await fireEvent.input(field('Output 1 label'), { target: { value: 'Alpha' } });
		expect(screen.getByText('output.a')).toBeTruthy();
		await click('Move output 2 up');
		expect(field('Output 1 label').value).toBe('B');
		await click('Remove output 1');
		expect(field('Output 1 label').value).toBe('Alpha');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect((reg.patch as ReturnType<typeof vi.fn>).mock.calls[0][1].output_fields).toEqual([{ name: 'a', label: 'Alpha', type: 'text', description: '' }]);
	});

	it('edits an item field description and refuses to drop a saved field whose label was cleared', async () => {
		const reg = stub({ list: vi.fn(async () => [step({ output_fields: [{ name: 'leaves', label: 'Leaves', type: 'object_list', description: '', fields: [{ name: 'id', label: 'Id', type: 'text', description: '' }] }] })]) });
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await fireEvent.input(field('Output 1 item field 1 description'), { target: { value: 'The issue id' } });
		await fireEvent.input(field('Output 1 item field 1 label'), { target: { value: '' } });
		await submit();
		expect((await screen.findByRole('alert')).textContent).toContain('a label');
		expect(reg.patch).not.toHaveBeenCalled();
		await fireEvent.input(field('Output 1 item field 1 label'), { target: { value: 'Id' } });
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect((reg.patch as ReturnType<typeof vi.fn>).mock.calls[0][1].output_fields[0].fields).toEqual([{ name: 'id', label: 'Id', type: 'text', description: 'The issue id' }]);
	});

	it('clears the declaration with an empty list when every row is removed', async () => {
		const reg = stub({ list: vi.fn(async () => [step({ output_fields: [{ name: 'a', label: 'A', type: 'text', description: '' }] })]) });
		mount(true);
		await fireEvent.click(within(await row('Code')).getByRole('button', { name: /Edit/ }));
		await click('Remove output 1');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect((reg.patch as ReturnType<typeof vi.fn>).mock.calls[0][1].output_fields).toEqual([]);
	});
});

describe('approval gates in the list editor (IMM-3179)', () => {
	it('adds a gate with default answers, a message and shown outputs, and sends no skill or profile', async () => {
		const reg = stub();
		mount(true);
		await row('Code');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await fireEvent.change(field('Kind'), { target: { value: 'approval' } });
		expect((field('Answer 1') as unknown as HTMLInputElement).value).toBe('Approve');
		expect((field('Answer 2') as unknown as HTMLInputElement).value).toBe('Request changes');
		await fireEvent.input(field('Name'), { target: { value: 'Sign off' } });
		await fireEvent.input(field('Message'), { target: { value: 'Ship it?' } });
		await fireEvent.click(screen.getByLabelText('Code: everything it returned'));
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		const body = (reg.create as ReturnType<typeof vi.fn>).mock.calls[0][0];
		expect(body).toMatchObject({ name: 'Sign off', kind: 'approval', prompt: 'Ship it?', show_outputs: ['steps.code.output'] });
		expect(body.answers.map((a: { label: string }) => a.label)).toEqual(['Approve', 'Request changes']);
		expect(body).not.toHaveProperty('skill');
		expect(body).not.toHaveProperty('profile');
	});
});

describe('pickers for wiring values (IMM-3178)', () => {
	const fields = [{ name: 'leaves', label: 'Leaves', type: 'object_list', fields: [{ name: 'title', label: 'Title', type: 'text' }] }, { name: 'note', label: 'Note', type: 'text' }];
	const wired = () => [
		step({ id: 's1', name: 'Code', position: 0 }),
		step({ id: 's2', name: 'Split', prompt: '', answers: [], skill: '', profile: '', position: 1, output_fields: fields } as Partial<WorkflowStep>),
		step({ id: 'f1', name: 'Each leaf', kind: 'for_each', call_workflow_id: 'wf-child', input_map: {}, list_path: 'steps.split.output.leaves', concurrency: 1, prompt: '', answers: [], skill: '', profile: '', position: 2 } as Partial<WorkflowStep>),
		step({ id: 's9', name: 'Later', prompt: '', answers: [], skill: '', profile: '', position: 3, output_fields: [{ name: 'secret', label: 'Secret', type: 'text' }] } as Partial<WorkflowStep>)
	];
	const link = (id: string, from: string, to: string) => ({ id, workflow_id: WF, from_step_id: from, answer_id: null, to_step_id: to }) as WorkflowStepLink;
	const edit = async (name: string) => fireEvent.click(within(await row(name)).getByRole('button', { name: /^Edit/ }));

	it('maps a sub-workflow input and a for-each item by picking from the menu, with only earlier steps offered', async () => {
		workflowList = [{ id: 'wf-child', name: 'Child flow', inputs: [{ name: 'title', label: 'Title', required: true }] }];
		const reg = stub({ list: vi.fn(async () => wired()) });
		stubLinks({ links: [link('l1', 's1', 's2'), link('l2', 's2', 'f1'), link('l3', 'f1', 's9')] });
		mount(true);
		await edit('Each leaf');
		const list = field('List to go over') as unknown as HTMLSelectElement;
		expect([...list.options].map((o) => o.text)).toEqual(['Choose a list…', 'Leaves (list of objects)']);
		const insert = screen.getByLabelText('Insert value') as HTMLSelectElement;
		const offered = [...insert.options].map((o) => o.value).filter(Boolean);
		expect(offered).toContain('steps.split.output.note');
		expect(offered).toContain('item.title');
		expect(offered).toContain('item_index');
		// A step that only runs after this one cannot be read from it.
		expect(offered.some((v) => v.includes('later'))).toBe(false);
		await fireEvent.change(insert, { target: { value: 'item.title' } });
		expect(insert.value).toBe('');
		expect((field('Title (required)') as unknown as HTMLTextAreaElement).value).toBe('{{item.title}}');
		await submit();
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('f1', expect.objectContaining({ input_map: { title: '{{item.title}}' }, list_path: 'steps.split.output.leaves' })));
	});

	it('inserts into a prompt at the caret from the same menu', async () => {
		stub({ list: vi.fn(async () => wired()) });
		stubLinks({ links: [link('l1', 's1', 's2')] });
		render(WorkflowSteps, { orgID: ORG, workflowID: WF, canManage: true, inputs: [{ name: 'issue', label: 'Issue id', required: true, description: '' }] });
		await edit('Split');
		const box = field('Prompt') as unknown as HTMLTextAreaElement;
		box.focus();
		await fireEvent.input(box, { target: { value: 'Look at  now' } });
		box.setSelectionRange(8, 8);
		const insert = screen.getByLabelText('Insert value') as HTMLSelectElement;
		expect([...insert.options].map((o) => o.value).filter(Boolean)).toEqual(['issue', 'steps.code.answer', 'steps.code.output']);
		await fireEvent.change(insert, { target: { value: 'issue' } });
		expect(box.value).toBe('Look at {{issue}} now');
	});
});
