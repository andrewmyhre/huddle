import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectPermissionRules from './ProjectPermissionRules.svelte';
import {
	ApiError,
	createProjectPermissionRule,
	deleteProjectPermissionRule,
	listProjectPermissionRules,
	listOrganizationPermissionRules,
	createOrganizationPermissionRule,
	deleteOrganizationPermissionRule,
	listInstallPermissionRules,
	createInstallPermissionRule,
	deleteInstallPermissionRule,
	setProjectPermissionRuleOff,
	type ProjectPermissionRule
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectPermissionRules: vi.fn(),
		deleteProjectPermissionRule: vi.fn(),
		createProjectPermissionRule: vi.fn(),
		listOrganizationPermissionRules: vi.fn(),
		createOrganizationPermissionRule: vi.fn(),
		deleteOrganizationPermissionRule: vi.fn(),
		listInstallPermissionRules: vi.fn(),
		createInstallPermissionRule: vi.fn(),
		deleteInstallPermissionRule: vi.fn(),
		setProjectPermissionRuleOff: vi.fn()
	};
});

const listMock = vi.mocked(listProjectPermissionRules);
const deleteMock = vi.mocked(deleteProjectPermissionRule);
const createMock = vi.mocked(createProjectPermissionRule);
const PROJECT = '33333333-3333-4333-8333-333333333333';

const rule = (id: string, text: string): ProjectPermissionRule => ({
	id,
	tool_name: text.split('(')[0],
	rule_content: text.includes('(') ? text.slice(text.indexOf('(') + 1, -1) : '',
	rule: text,
	tier: 'project',
	switched_off: false,
	created_by: 'u1',
	created_at: '2026-11-18T00:00:00Z'
});
const a = rule('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa', 'Bash(npm test)');
const b = rule('bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb', 'Read');

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([a, b]);
	deleteMock.mockResolvedValue({ stopped: [] });
	createMock.mockResolvedValue({ rule: a, undelivered: [] });
});
afterEach(cleanup);

describe('ProjectPermissionRules (IMM-2417)', () => {
	it('lists the rules and says when there are none', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		expect(await screen.findByText('Bash(npm test)')).toBeTruthy();
		expect(screen.getByText('Read')).toBeTruthy();
		cleanup();
		listMock.mockResolvedValue([]);
		render(ProjectPermissionRules, { projectID: PROJECT });
		expect(await screen.findByText('No rules yet.')).toBeTruthy();
	});

	it('deletes a rule only after confirming, then reads the list again', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('Bash(npm test)')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		expect(deleteMock).not.toHaveBeenCalled();
		listMock.mockResolvedValue([b]);
		const dialog = screen.getByRole('alertdialog', { name: 'Delete “Bash(npm test)”?' });
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, a.id));
		await waitFor(() => expect(screen.queryByText('Bash(npm test)')).toBeNull());
	});

	it('cancel deletes nothing', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('Read')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(deleteMock).not.toHaveBeenCalled();
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('Escape deletes nothing', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('Read')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		await fireEvent.keyDown(screen.getByRole('alertdialog'), { key: 'Escape' });
		expect(deleteMock).not.toHaveBeenCalled();
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('says when a session had to be stopped because it could not be told', async () => {
		deleteMock.mockResolvedValue({ stopped: ['c1', 'c2'] });
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('Read')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(screen.getByText(/2 running sessions were stopped/)).toBeTruthy());
	});

	it('shows a refused delete', async () => {
		deleteMock.mockRejectedValue(new ApiError(403, 'DELETE x'));
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('Read')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
	});

	it('lists who added each rule and when', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('Bash(npm test)')).closest('li') as HTMLElement;
		expect(row.textContent).toContain('Added by u1');
		expect(row.textContent).toContain('2026');
	});

	it('adds a rule by tool and pattern, clears the form and reads the list again', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		const add = screen.getByRole('button', { name: 'Add rule' }) as HTMLButtonElement;
		expect(add.disabled).toBe(true);
		const tool = screen.getByLabelText('Tool') as HTMLInputElement;
		const pat = screen.getByLabelText(/Pattern/) as HTMLInputElement;
		await fireEvent.input(tool, { target: { value: ' WebFetch ' } });
		await fireEvent.input(pat, { target: { value: ' domain:www.amazon.com.au ' } });
		listMock.mockClear();
		await fireEvent.click(add);
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, PROJECT, 'WebFetch', 'domain:www.amazon.com.au'));
		await waitFor(() => expect(listMock).toHaveBeenCalled());
		await waitFor(() => expect(tool.value).toBe(''));
		expect(pat.value).toBe('');
	});

	it('adds a whole-tool rule with no pattern', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Read' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, PROJECT, 'Read', ''));
	});

	it('says plainly that an empty pattern allows every call, and a whole-tool rule reads "every call" (IMM-2904)', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		expect(screen.getByTestId('whole-tool-note').textContent).toMatch(/empty to allow every call to that tool/);
		const items = screen.getAllByRole('listitem');
		expect(within(items[0]).queryByText('every call')).toBeNull();
		expect(within(items[1]).getByText('every call')).toBeTruthy();
	});

	it('adds a whole-tool Bash rule with no pattern', async () => {
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Bash' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, PROJECT, 'Bash', ''));
	});

	it('shows why the server refused a rule, such as a personal tool, and keeps the form', async () => {
		createMock.mockRejectedValue(
			new ApiError(422, 'POST x', { type: 'about:blank', title: 'Unprocessable Entity', status: 422, detail: 'a personal tool always asks the owner' })
		);
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		const tool = screen.getByLabelText('Tool') as HTMLInputElement;
		await fireEvent.input(tool, { target: { value: 'mcp__my_gmail__send' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain('a personal tool always asks the owner');
		expect(tool.value).toBe('mcp__my_gmail__send');
	});

	it('says so when adding is not permitted', async () => {
		createMock.mockRejectedValue(new ApiError(403, 'POST x'));
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Read' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to add');
	});

	it('says when running sessions did not take a new rule', async () => {
		createMock.mockResolvedValue({ rule: a, undelivered: ['s1'] });
		render(ProjectPermissionRules, { projectID: PROJECT });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Read' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('status')).textContent).toContain('1 running session has not taken the rule');
	});

	// IMM-2906: the list is the effective one.
	it('shows Delete only on the project’s own rules', async () => {
		const org = { ...rule('cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'WebSearch'), tier: 'organization' as const };
		const inst = { ...rule('dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'Grep'), tier: 'install' as const };
		listMock.mockResolvedValue([a, org, inst]);
		render(ProjectPermissionRules, { projectID: PROJECT });
		const own = (await screen.findByText('Bash(npm test)')).closest('li') as HTMLElement;
		expect(within(own).getByRole('button', { name: 'Delete' })).toBeTruthy();
		for (const text of ['WebSearch', 'Grep']) {
			const row = screen.getByText(text).closest('li') as HTMLElement;
			expect(within(row).queryByRole('button', { name: 'Delete' })).toBeNull();
		}
	});

	it('labels an inherited rule with its tier and a project rule with none', async () => {
		const org = { ...rule('cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'WebSearch'), tier: 'organization' as const };
		const inst = { ...rule('dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'Grep'), tier: 'install' as const };
		listMock.mockResolvedValue([a, org, inst]);
		render(ProjectPermissionRules, { projectID: PROJECT });
		const own = (await screen.findByText('Bash(npm test)')).closest('li') as HTMLElement;
		expect(within(own).queryByTestId('rule-tier')).toBeNull();
		expect(within(screen.getByText('WebSearch').closest('li') as HTMLElement).getByTestId('rule-tier').textContent).toBe('From the organization');
		expect(within(screen.getByText('Grep').closest('li') as HTMLElement).getByTestId('rule-tier').textContent).toBe('From the install');
	});

	it('marks a switched-off rule as off for this project and leaves the others unmarked', async () => {
		const off = { ...rule('cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'WebSearch'), tier: 'organization' as const, switched_off: true };
		listMock.mockResolvedValue([a, off]);
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = (await screen.findByText('WebSearch')).closest('li') as HTMLElement;
		expect(within(row).getByTestId('rule-off').textContent).toBe('Switched off for this project');
		expect(row.querySelector('.rule-main')?.classList.contains('off')).toBe(true);
		const own = screen.getByText('Bash(npm test)').closest('li') as HTMLElement;
		expect(within(own).queryByTestId('rule-off')).toBeNull();
		expect(own.querySelector('.rule-main')?.classList.contains('off')).toBe(false);
	});
});

describe('the switch on an inherited rule (IMM-2908)', () => {
	const switchMock = vi.mocked(setProjectPermissionRuleOff);
	const org = { ...rule('cccccccc-cccc-4ccc-8ccc-cccccccccccc', 'WebSearch'), tier: 'organization' as const };
	const off = { ...rule('dddddddd-dddd-4ddd-8ddd-dddddddddddd', 'Grep'), tier: 'install' as const, switched_off: true };
	const rowOf = async (text: string) => (await screen.findByText(text)).closest('li') as HTMLElement;

	it('has a switch on inherited rows only, checked unless switched off', async () => {
		listMock.mockResolvedValue([a, org, off]);
		render(ProjectPermissionRules, { projectID: PROJECT });
		const own = await rowOf('Bash(npm test)');
		expect(within(own).queryByRole('checkbox')).toBeNull();
		expect((within(await rowOf('WebSearch')).getByRole('checkbox') as HTMLInputElement).checked).toBe(true);
		expect((within(await rowOf('Grep')).getByRole('checkbox') as HTMLInputElement).checked).toBe(false);
	});

	it('switching off calls the override with off=true and dims the row from the answer', async () => {
		listMock.mockResolvedValue([a, org]);
		switchMock.mockResolvedValue({ ...org, switched_off: true });
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = await rowOf('WebSearch');
		await fireEvent.click(within(row).getByRole('checkbox'));
		await waitFor(() => expect(switchMock).toHaveBeenCalledWith(undefined, PROJECT, org.id, true));
		await waitFor(() => expect(within(row).getByTestId('rule-off')).toBeTruthy());
		expect(row.querySelector('.rule-main')?.classList.contains('off')).toBe(true);
	});

	it('switching back on calls the override with off=false and clears the label', async () => {
		listMock.mockResolvedValue([a, off]);
		switchMock.mockResolvedValue({ ...off, switched_off: false });
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = await rowOf('Grep');
		await fireEvent.click(within(row).getByRole('checkbox'));
		await waitFor(() => expect(switchMock).toHaveBeenCalledWith(undefined, PROJECT, off.id, false));
		await waitFor(() => expect(within(row).queryByTestId('rule-off')).toBeNull());
	});

	it('shows a refusal and leaves the row as it was', async () => {
		listMock.mockResolvedValue([a, org]);
		switchMock.mockRejectedValue(new ApiError(403, 'PUT x'));
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = await rowOf('WebSearch');
		await fireEvent.click(within(row).getByRole('checkbox'));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to switch');
		expect(within(row).queryByTestId('rule-off')).toBeNull();
	});

	it.each([
		['a 403', () => new ApiError(403, 'PUT x')],
		['a network error', () => new TypeError('Failed to fetch')]
	])('puts the box back after %s, whichever way it was turned', async (_n, fail) => {
		listMock.mockResolvedValue([a, org, off]);
		switchMock.mockRejectedValue(fail());
		render(ProjectPermissionRules, { projectID: PROJECT });
		const on = within(await rowOf('WebSearch')).getByRole('checkbox') as HTMLInputElement;
		const was = within(await rowOf('Grep')).getByRole('checkbox') as HTMLInputElement;
		await fireEvent.click(on);
		await waitFor(() => expect(screen.getByRole('alert')).toBeTruthy());
		expect(on.checked).toBe(true);
		switchMock.mockClear();
		await fireEvent.click(was);
		await waitFor(() => expect(switchMock).toHaveBeenCalledWith(undefined, PROJECT, off.id, false));
		await waitFor(() => expect(was.checked).toBe(false));
		expect(on.checked).toBe(true);
	});

	it('leaves the box as turned after a success', async () => {
		listMock.mockResolvedValue([a, org, off]);
		switchMock.mockImplementation(async (_c, _p, id, o) => ({ ...(id === org.id ? org : off), switched_off: o }));
		render(ProjectPermissionRules, { projectID: PROJECT });
		const on = within(await rowOf('WebSearch')).getByRole('checkbox') as HTMLInputElement;
		const was = within(await rowOf('Grep')).getByRole('checkbox') as HTMLInputElement;
		await fireEvent.click(on);
		await fireEvent.click(was);
		await waitFor(() => expect(switchMock).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(on.checked).toBe(false));
		await waitFor(() => expect(was.checked).toBe(true));
	});

	it('reloads the list when the rule is gone (404)', async () => {
		listMock.mockResolvedValue([a, org]);
		switchMock.mockRejectedValue(new ApiError(404, 'PUT x'));
		render(ProjectPermissionRules, { projectID: PROJECT });
		const row = await rowOf('WebSearch');
		listMock.mockClear();
		listMock.mockResolvedValue([a]);
		await fireEvent.click(within(row).getByRole('checkbox'));
		expect((await screen.findByRole('alert')).textContent).toContain('already gone');
		await waitFor(() => expect(listMock).toHaveBeenCalled());
		await waitFor(() => expect(screen.queryByText('WebSearch')).toBeNull());
	});
});

describe.each([
	{
		name: 'organization',
		scope: { tier: 'organization' as const, id: 'org-1' },
		list: vi.mocked(listOrganizationPermissionRules),
		create: vi.mocked(createOrganizationPermissionRule),
		del: vi.mocked(deleteOrganizationPermissionRule),
		lead: ['org-1'],
		seeText: 'see this organization’s rules',
		addText: 'add organization rules',
		delText: 'delete organization rules'
	},
	{
		name: 'install',
		scope: { tier: 'install' as const },
		list: vi.mocked(listInstallPermissionRules),
		create: vi.mocked(createInstallPermissionRule),
		del: vi.mocked(deleteInstallPermissionRule),
		lead: [] as string[],
		seeText: 'see the install’s rules',
		addText: 'add install rules',
		delText: 'delete install rules'
	}
])('the $name tier (IMM-2908)', ({ name, scope, list, create, del, lead, seeText, addText, delText }) => {
	const own = { ...a, tier: name as 'organization' | 'install' };
	const whole = { ...rule('bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb', 'Read'), tier: name as 'organization' | 'install' };

	beforeEach(() => {
		list.mockResolvedValue([own, whole]);
		create.mockResolvedValue(own);
		del.mockResolvedValue(undefined);
	});

	it('lists the tier’s rules with tool, pattern, every call, who and when, with Delete and no tier label or switch', async () => {
		render(ProjectPermissionRules, { scope });
		const row = (await screen.findByText('Bash(npm test)')).closest('li') as HTMLElement;
		expect(row.textContent).toContain('Added by u1');
		expect(row.textContent).toContain('2026');
		expect(within(row).getByRole('button', { name: 'Delete' })).toBeTruthy();
		expect(within(row).queryByTestId('rule-tier')).toBeNull();
		expect(within(row).queryByRole('checkbox')).toBeNull();
		expect(within(screen.getByText('Read').closest('li') as HTMLElement).getByText('every call')).toBeTruthy();
		expect(list).toHaveBeenCalledWith(...lead.map(() => undefined), ...lead);
		expect(listMock).not.toHaveBeenCalled();
		expect(screen.getByTestId('whole-tool-note').textContent).toMatch(/empty to allow every call to that tool/);
	});

	it('adds a rule with the trimmed tool and pattern, clears the form and reads the list again', async () => {
		render(ProjectPermissionRules, { scope });
		await screen.findByText('Bash(npm test)');
		const tool = screen.getByLabelText('Tool') as HTMLInputElement;
		await fireEvent.input(tool, { target: { value: ' WebFetch ' } });
		await fireEvent.input(screen.getByLabelText(/Pattern/), { target: { value: ' domain:example.com ' } });
		list.mockClear();
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		await waitFor(() => expect(create).toHaveBeenCalledWith(undefined, ...lead, 'WebFetch', 'domain:example.com'));
		await waitFor(() => expect(list).toHaveBeenCalled());
		await waitFor(() => expect(tool.value).toBe(''));
		expect(createMock).not.toHaveBeenCalled();
	});

	it('adds a whole-tool rule with an empty pattern', async () => {
		render(ProjectPermissionRules, { scope });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Bash' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		await waitFor(() => expect(create).toHaveBeenCalledWith(undefined, ...lead, 'Bash', ''));
	});

	it('shows the server’s refusal text in the form and keeps what was typed', async () => {
		create.mockRejectedValue(
			new ApiError(422, 'POST x', { type: 'about:blank', title: 'Unprocessable Entity', status: 422, detail: 'a personal tool always asks the owner' })
		);
		render(ProjectPermissionRules, { scope });
		await screen.findByText('Bash(npm test)');
		const tool = screen.getByLabelText('Tool') as HTMLInputElement;
		await fireEvent.input(tool, { target: { value: 'mcp__my_gmail__send' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain('a personal tool always asks the owner');
		expect(tool.value).toBe('mcp__my_gmail__send');
	});

	it('says so when adding is refused with 403', async () => {
		create.mockRejectedValue(new ApiError(403, 'POST x'));
		render(ProjectPermissionRules, { scope });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Read' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain(addText);
	});

	it('deletes a rule after confirming, by its id, and reads the list again', async () => {
		render(ProjectPermissionRules, { scope });
		const row = (await screen.findByText('Bash(npm test)')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		expect(del).not.toHaveBeenCalled();
		list.mockResolvedValue([whole]);
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(del).toHaveBeenCalledWith(undefined, ...lead, own.id));
		await waitFor(() => expect(screen.queryByText('Bash(npm test)')).toBeNull());
		expect(deleteMock).not.toHaveBeenCalled();
	});

	it('shows a refused delete and a refused list', async () => {
		del.mockRejectedValue(new ApiError(403, 'DELETE x'));
		render(ProjectPermissionRules, { scope });
		const row = (await screen.findByText('Read')).closest('li') as HTMLElement;
		await fireEvent.click(within(row).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toContain(delText);
		cleanup();
		list.mockRejectedValue(new ApiError(403, 'GET x'));
		render(ProjectPermissionRules, { scope });
		expect((await screen.findByRole('alert')).textContent).toContain(seeText);
	});
});
