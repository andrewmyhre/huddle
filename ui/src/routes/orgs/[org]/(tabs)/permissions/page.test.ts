import { describe, it, expect, vi, beforeEach } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import {
	ApiError,
	createOrganizationPermissionRule,
	deleteOrganizationPermissionRule,
	listOrganizationPermissionRules,
	getOrganizationPermissionMode,
	setOrganizationPermissionMode,
	type ProjectPermissionRule
} from '$lib/api';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listOrganizationPermissionRules: vi.fn(),
		createOrganizationPermissionRule: vi.fn(),
		deleteOrganizationPermissionRule: vi.fn(),
		getOrganizationPermissionMode: vi.fn(),
		setOrganizationPermissionMode: vi.fn()
	};
});

const listMock = vi.mocked(listOrganizationPermissionRules);
const createMock = vi.mocked(createOrganizationPermissionRule);
const deleteMock = vi.mocked(deleteOrganizationPermissionRule);

const bash: ProjectPermissionRule = {
	id: '11111111-1111-4111-8111-111111111111',
	tool_name: 'Bash',
	rule_content: 'npm test',
	rule: 'Bash(npm test)',
	tier: 'organization',
	switched_off: false,
	created_by: 'u1',
	created_at: '2026-11-28T00:00:00Z'
};

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([bash]);
	createMock.mockResolvedValue(bash);
	deleteMock.mockResolvedValue(undefined);
	vi.mocked(getOrganizationPermissionMode).mockResolvedValue({ mode: 'auto', ownMode: null, source: 'install', inheritedMode: 'auto', inheritedSource: 'install' });
	vi.mocked(setOrganizationPermissionMode).mockResolvedValue({ mode: 'ask', ownMode: 'ask', source: 'organization', inheritedMode: 'auto', inheritedSource: 'install' });
});

describe('organization Permissions tab (IMM-2908)', () => {
	it('shows the organization’s default permission mode with what it inherits, and saves a choice (IMM-2928)', async () => {
		renderTab(Page, { me: acmeAdmin });
		const select = (await screen.findByRole('combobox', { name: /Default permission mode/ })) as HTMLSelectElement;
		expect(select.value).toBe('inherit');
		expect(screen.getByRole('option', { name: 'Inherit (auto from install)' })).toBeTruthy();
		expect(getOrganizationPermissionMode).toHaveBeenCalledWith(undefined, acme.id);
		await fireEvent.change(select, { target: { value: 'ask' } });
		await waitFor(() => expect(setOrganizationPermissionMode).toHaveBeenCalledWith(undefined, acme.id, 'ask'));
	});


	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('lists the organization’s rules for %s, over the organization routes', async (_n, me) => {
		renderTab(Page, { me });
		const list = await screen.findByRole('list', { name: 'Always allow rules' });
		expect(within(list).getByText('Bash(npm test)')).toBeTruthy();
		expect(listMock).toHaveBeenCalledWith(undefined, acme.id);
		expect(within(list).getByRole('button', { name: 'Delete' })).toBeTruthy();
	});

	it('adds a rule in this organization and deletes one, and shows the refusal text', async () => {
		renderTab(Page, { me: acmeAdmin });
		await screen.findByText('Bash(npm test)');
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'Read' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledWith(undefined, acme.id, 'Read', ''));
		createMock.mockRejectedValue(
			new ApiError(422, 'POST x', { type: 'about:blank', title: 'Unprocessable Entity', status: 422, detail: 'an MCP rule must name a server this tier can see' })
		);
		await fireEvent.input(screen.getByLabelText('Tool'), { target: { value: 'mcp__x__y' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain('an MCP rule must name a server this tier can see');
		await fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, acme.id, bash.id));
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['nobody signed in', null]
	])('says what it needs, and loads nothing, for %s', (_n, me) => {
		renderTab(Page, { me });
		expect(screen.getByRole('alert').textContent).toContain('needs an Organization Admin or Owner');
		expect(screen.queryByRole('list', { name: 'Always allow rules' })).toBeNull();
		expect(listMock).not.toHaveBeenCalled();
		expect(getOrganizationPermissionMode).not.toHaveBeenCalled();
	});
});
