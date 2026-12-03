import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import DefaultPermissionMode from './DefaultPermissionMode.svelte';
import {
	ApiError,
	getInstallPermissionMode,
	getOrganizationPermissionMode,
	getProjectPermissionMode,
	setInstallPermissionMode,
	setOrganizationPermissionMode,
	setProjectPermissionMode,
	type PermissionDefault
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		getProjectPermissionMode: vi.fn(),
		setProjectPermissionMode: vi.fn(),
		getOrganizationPermissionMode: vi.fn(),
		setOrganizationPermissionMode: vi.fn(),
		getInstallPermissionMode: vi.fn(),
		setInstallPermissionMode: vi.fn()
	};
});

const getProject = vi.mocked(getProjectPermissionMode);
const setProject = vi.mocked(setProjectPermissionMode);
const getOrg = vi.mocked(getOrganizationPermissionMode);
const setOrg = vi.mocked(setOrganizationPermissionMode);
const getInstall = vi.mocked(getInstallPermissionMode);
const setInstall = vi.mocked(setInstallPermissionMode);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const ORG = '44444444-4444-4444-8444-444444444444';

const unset: PermissionDefault = { mode: 'auto', ownMode: null, source: 'organization', inheritedMode: 'auto', inheritedSource: 'organization' };
const own = (mode: PermissionDefault['mode']): PermissionDefault => ({ ...unset, mode, ownMode: mode, source: 'project' });

beforeEach(() => {
	vi.clearAllMocks();
	getProject.mockResolvedValue(unset);
	getOrg.mockResolvedValue({ mode: 'ask', ownMode: null, source: 'default', inheritedMode: 'ask', inheritedSource: 'default' });
	getInstall.mockResolvedValue({ mode: 'ask', ownMode: null, source: 'default', inheritedMode: 'ask', inheritedSource: 'default' });
	setProject.mockImplementation(async (_c, _p, mode) => (mode ? own(mode) : unset));
	setOrg.mockImplementation(async (_c, _o, mode) => ({ mode: mode ?? 'ask', ownMode: mode, source: mode ? 'organization' : 'default', inheritedMode: 'ask', inheritedSource: 'default' }));
	setInstall.mockImplementation(async (_c, mode) => ({ mode: mode ?? 'ask', ownMode: mode, source: mode ? 'install' : 'default', inheritedMode: 'ask', inheritedSource: 'default' }));
});
afterEach(cleanup);

const select = async () => (await screen.findByRole('combobox', { name: /Default permission mode/ })) as HTMLSelectElement;
const choose = async (value: string) => fireEvent.change(await select(), { target: { value } });

describe('the default permission mode select (IMM-2928)', () => {
	it('shows the inherited value in the Inherit option when the tier is unset', async () => {
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		const s = await select();
		expect(s.value).toBe('inherit');
		expect(screen.getByRole('option', { name: 'Inherit (auto from organization)' })).toBeTruthy();
		expect(screen.getByText(/New sessions start in Auto \(from the organization\)/)).toBeTruthy();
	});

	it('labels an install and a built-in inheritance', async () => {
		getProject.mockResolvedValue({ mode: 'accept_edits', ownMode: null, source: 'install', inheritedMode: 'accept_edits', inheritedSource: 'install' });
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await select();
		expect(screen.getByRole('option', { name: 'Inherit (auto-accept edits from install)' })).toBeTruthy();
		cleanup();
		render(DefaultPermissionMode, { scope: { tier: 'install' } });
		await select();
		expect(screen.getByRole('option', { name: 'Inherit (ask from the built-in default)' })).toBeTruthy();
		expect(screen.getByText(/New sessions start in Ask \(nothing sets a default\)/)).toBeTruthy();
	});

	it('shows the tier’s own mode when it is set', async () => {
		getProject.mockResolvedValue({ ...own('ask'), inheritedMode: 'auto' });
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		expect((await select()).value).toBe('ask');
		expect(screen.getByRole('option', { name: 'Inherit (auto from organization)' })).toBeTruthy();
		expect(screen.getByText(/New sessions start in Ask \(from the project\)/)).toBeTruthy();
	});

	it('saves a non-Auto choice at once, at each tier', async () => {
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('ask');
		await waitFor(() => expect(setProject).toHaveBeenCalledWith(undefined, PROJECT, 'ask'));
		cleanup();
		render(DefaultPermissionMode, { scope: { tier: 'organization', id: ORG } });
		await choose('accept_edits');
		await waitFor(() => expect(setOrg).toHaveBeenCalledWith(undefined, ORG, 'accept_edits'));
		cleanup();
		render(DefaultPermissionMode, { scope: { tier: 'install' } });
		await choose('accept_edits');
		await waitFor(() => expect(setInstall).toHaveBeenCalledWith(undefined, 'accept_edits'));
		expect(getOrg).toHaveBeenCalledWith(undefined, ORG);
	});

	it('asks before making Auto the default, and Cancel saves nothing', async () => {
		getProject.mockResolvedValue({ mode: 'ask', ownMode: null, source: 'default', inheritedMode: 'ask', inheritedSource: 'default' });
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('auto');
		expect(setProject).not.toHaveBeenCalled();
		expect((await select()).value).toBe('auto');
		expect(screen.getByRole('group', { name: 'Make Auto the default?' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(setProject).not.toHaveBeenCalled();
		expect((await select()).value).toBe('inherit');
		expect(screen.queryByRole('group', { name: 'Make Auto the default?' })).toBeNull();
	});

	it('saves Auto after the confirm, and the organization and install warnings name who is affected', async () => {
		getProject.mockResolvedValue({ mode: 'ask', ownMode: null, source: 'default', inheritedMode: 'ask', inheritedSource: 'default' });
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('auto');
		await fireEvent.click(screen.getByRole('button', { name: 'Make Auto the default' }));
		await waitFor(() => expect(setProject).toHaveBeenCalledWith(undefined, PROJECT, 'auto'));
		cleanup();
		render(DefaultPermissionMode, { scope: { tier: 'organization', id: ORG } });
		await choose('auto');
		expect(screen.getByText(/every project of this organization that has no default of its own/)).toBeTruthy();
		cleanup();
		render(DefaultPermissionMode, { scope: { tier: 'install' } });
		await choose('auto');
		expect(screen.getByText(/every project of every organization that has no default of its own/)).toBeTruthy();
	});

	it('clears back to inherit with null, and asks first when inheriting would land on Auto', async () => {
		getProject.mockResolvedValue({ ...own('ask'), inheritedMode: 'auto' });
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('inherit');
		expect(setProject).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Inherit Auto' }));
		await waitFor(() => expect(setProject).toHaveBeenCalledWith(undefined, PROJECT, null));
		cleanup();
		getProject.mockResolvedValue({ ...own('auto'), inheritedMode: 'ask', inheritedSource: 'default' });
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('inherit');
		await waitFor(() => expect(setProject).toHaveBeenLastCalledWith(undefined, PROJECT, null));
		expect(screen.queryByRole('group', { name: 'Make Auto the default?' })).toBeNull();
	});

	it('does nothing when the choice is the one already set', async () => {
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('inherit');
		expect(setProject).not.toHaveBeenCalled();
		expect(screen.queryByRole('group', { name: 'Make Auto the default?' })).toBeNull();
	});

	it('shows a refused change and keeps the old value', async () => {
		setProject.mockRejectedValue(new ApiError(403, 'PUT x'));
		render(DefaultPermissionMode, { scope: { tier: 'project', id: PROJECT } });
		await choose('ask');
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
	});

	it('says when the default cannot be read', async () => {
		getOrg.mockRejectedValue(new ApiError(403, 'GET x'));
		render(DefaultPermissionMode, { scope: { tier: 'organization', id: ORG } });
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to see this organization');
		expect(screen.queryByRole('combobox')).toBeNull();
		cleanup();
		getInstall.mockRejectedValue(new ApiError(500, 'GET x'));
		render(DefaultPermissionMode, { scope: { tier: 'install' } });
		expect((await screen.findByRole('alert')).textContent).toContain('Could not load');
	});
});
