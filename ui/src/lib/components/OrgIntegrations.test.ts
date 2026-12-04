import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import OrgIntegrations from './OrgIntegrations.svelte';
import { ApiError } from '$lib/api';
import {
	listIntegrationKinds,
	listOrgIntegrations,
	removeOrgIntegration,
	setOrgIntegration,
	startGitHubInstall,
	type IntegrationKind,
	type OrgIntegration
} from '$lib/api/integrations';

vi.mock('$lib/api/integrations', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listIntegrationKinds: vi.fn(), listOrgIntegrations: vi.fn(), setOrgIntegration: vi.fn(), removeOrgIntegration: vi.fn(), startGitHubInstall: vi.fn() };
});

const kindsMock = vi.mocked(listIntegrationKinds);
const listMock = vi.mocked(listOrgIntegrations);
const setMock = vi.mocked(setOrgIntegration);
const removeMock = vi.mocked(removeOrgIntegration);
const installMock = vi.mocked(startGitHubInstall);

const ORG = '00000000-0000-4000-8000-000000000002';
const TOKEN = 'xoxb-secret-value-0001';

const slack: IntegrationKind = {
	kind: 'slack',
	name: 'Slack',
	description: 'Post to channels.',
	auth_model: 'keys',
	linkable: true,
	requires: [],
	levels: [
		{
			level: 'org',
			schema: {
				type: 'object',
				required: ['workspace', 'bot_token'],
				properties: {
					workspace: { type: 'string', title: 'Workspace' },
					team_id: { type: 'string', title: 'Team', readOnly: true },
					bot_token: { type: 'string', title: 'Bot token', writeOnly: true },
					signing_secret: { type: 'string', title: 'Signing secret', writeOnly: true }
				}
			}
		}
	]
};

const row = (over: Partial<OrgIntegration> = {}): OrgIntegration => ({
	id: '11111111-1111-4111-8111-111111111111',
	kind: 'slack',
	enabled: true,
	config: { workspace: 'acme', team_id: 'T123' },
	secrets_set: ['bot_token'],
	updated_by: 'u-1',
	created_at: '2026-12-01T00:00:00Z',
	updated_at: '2026-12-01T00:00:00Z',
	...over
});

const problem = (status: number, detail: string) => new ApiError(status, 'x', { title: 'x', status, detail } as never);

beforeEach(() => {
	vi.clearAllMocks();
	kindsMock.mockResolvedValue([slack]);
	listMock.mockResolvedValue([]);
});
afterEach(cleanup);

const mount = () => render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
const input = (label: string) => screen.getByLabelText(label) as HTMLInputElement;

describe('organization integrations (IMM-2999)', () => {
	it('says plainly that nothing is available while no integration is compiled in', async () => {
		kindsMock.mockResolvedValue([]);
		mount();
		expect((await screen.findByText(/No integrations are available on this server yet/)).textContent).toContain('nothing is installed in Acme');
		expect(screen.queryByRole('list', { name: 'Integrations' })?.children.length ?? 0).toBe(0);
		expect(kindsMock).toHaveBeenCalledWith(undefined, ORG);
	});

	it('lists a kind that is not installed with an Add button and installs it, sending each secret once', async () => {
		setMock.mockResolvedValue(row());
		mount();
		const list = await screen.findByRole('list', { name: 'Integrations' });
		expect(within(list).getByText('Not installed')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: /^Add/ }));
		// A server-set field is shown read-only, never as an input.
		expect(screen.queryByLabelText('Team')).toBeNull();
		expect(screen.getByText(/Set by Huddle when the account is connected/)).toBeTruthy();
		await fireEvent.input(input('Workspace'), { target: { value: ' acme ' } });
		await fireEvent.input(input('Bot token'), { target: { value: TOKEN } });
		expect(input('Bot token').type).toBe('password');
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(setMock).toHaveBeenCalledTimes(1));
		expect(setMock).toHaveBeenCalledWith(undefined, ORG, 'slack', { enabled: true, config: { workspace: 'acme' }, secrets: { bot_token: TOKEN } });
		expect(await screen.findByText('Slack saved.')).toBeTruthy();
		expect(within(screen.getByRole('list', { name: 'Integrations' })).getByText('Installed')).toBeTruthy();
	});

	it('never shows a saved secret: the form after a save and an edit have empty secret inputs and a "set" indicator', async () => {
		listMock.mockResolvedValue([row()]);
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		// The summary says the secret is set, and carries no value.
		const summary = screen.getByRole('list', { name: 'Slack settings' });
		expect(within(summary).getByText('Set')).toBeTruthy();
		expect(within(summary).getByText('Not set')).toBeTruthy();
		expect(document.body.textContent).not.toContain(TOKEN);
		await fireEvent.click(screen.getByRole('button', { name: /^Edit/ }));
		const token = input('Bot token');
		expect(token.value).toBe('');
		expect(token.placeholder).toBe('Stored. Leave empty to keep it.');
		expect(token.required).toBe(false);
		// Typing then saving, the answer says set and the input is gone, with the typed value nowhere in the page.
		setMock.mockResolvedValue(row());
		await fireEvent.input(token, { target: { value: TOKEN } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await screen.findByText('Slack saved.');
		expect(document.body.textContent).not.toContain(TOKEN);
		expect(document.querySelectorAll('input[type="password"]').length).toBe(0);
		await fireEvent.click(screen.getByRole('button', { name: /^Edit/ }));
		expect(input('Bot token').value).toBe('');
		expect(input('Signing secret').required).toBe(false);
	});

	it('keeps a stored secret when its input is left empty: no secrets in the request', async () => {
		listMock.mockResolvedValue([row()]);
		setMock.mockResolvedValue(row({ config: { workspace: 'acme2', team_id: 'T123' } }));
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('button', { name: /^Edit/ }));
		expect(input('Workspace').value).toBe('acme');
		await fireEvent.input(input('Workspace'), { target: { value: 'acme2' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(setMock).toHaveBeenCalled());
		const sent = setMock.mock.calls[0][3];
		expect(sent).toEqual({ enabled: true, config: { workspace: 'acme2' } });
		expect('secrets' in sent).toBe(false);
	});

	it('requires a secret that has none stored', async () => {
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('button', { name: /^Add/ }));
		expect(input('Bot token').required).toBe(true);
		expect(input('Signing secret').required).toBe(false);
	});

	it('turns an integration off without sending any secret, so every stored one is kept', async () => {
		listMock.mockResolvedValue([row()]);
		setMock.mockResolvedValue(row({ enabled: false }));
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('checkbox', { name: /Enabled/ }));
		await waitFor(() => expect(setMock).toHaveBeenCalled());
		expect(setMock).toHaveBeenCalledWith(undefined, ORG, 'slack', { enabled: false, config: { workspace: 'acme' } });
		expect(await screen.findByText('Installed, turned off')).toBeTruthy();
	});

	it('removes only after an in-page confirmation', async () => {
		listMock.mockResolvedValue([row()]);
		removeMock.mockResolvedValue(undefined);
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('button', { name: /^Remove/ }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Remove Slack?' });
		expect(removeMock).not.toHaveBeenCalled();
		// Cancel does nothing.
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		expect(removeMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: /^Remove/ }));
		await fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Remove' }));
		await waitFor(() => expect(removeMock).toHaveBeenCalledWith(undefined, ORG, 'slack'));
		expect(await screen.findByText('Slack removed.')).toBeTruthy();
		expect(within(screen.getByRole('list', { name: 'Integrations' })).getByText('Not installed')).toBeTruthy();
	});

	it('shows the server’s reason for a refusal as text', async () => {
		setMock.mockRejectedValue(problem(422, 'config.workspace is required'));
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('button', { name: /^Add/ }));
		await fireEvent.input(input('Workspace'), { target: { value: 'x' } });
		await fireEvent.input(input('Bot token'), { target: { value: TOKEN } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((await screen.findByRole('alert')).textContent).toBe('config.workspace is required');
		expect(document.body.textContent).not.toContain(TOKEN);
	});

	it('offers only Remove for an installed kind this server no longer includes', async () => {
		kindsMock.mockResolvedValue([]);
		listMock.mockResolvedValue([row({ kind: 'github' })]);
		mount();
		expect(await screen.findByText('Not available on this server')).toBeTruthy();
		expect(screen.queryByRole('button', { name: /^Edit/ })).toBeNull();
		expect(screen.getByRole('button', { name: /^Remove/ })).toBeTruthy();
	});

	it('says what failed when the lists cannot be loaded', async () => {
		kindsMock.mockRejectedValue(problem(403, ''));
		mount();
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
	});

	it('draws typed inputs from the org-level schema, sends numbers, booleans and JSON typed, and shows what the kind requires (IMM-3025)', async () => {
		const typed: IntegrationKind = {
			kind: 'email',
			name: 'Mail',
			description: '',
			auth_model: 'keys',
			linkable: false,
			requires: ['slack'],
			levels: [
				{ level: 'project', schema: { type: 'object', properties: { never: { type: 'string' } } } },
				{
					level: 'org',
					schema: {
						type: 'object',
						properties: {
							port: { type: 'integer', minimum: 1, maximum: 65535 },
							mode: { type: 'string', enum: ['plain', 'tls'] },
							verbose: { type: 'boolean' },
							routes: { type: 'array', items: { type: 'object' } }
						}
					}
				}
			]
		};
		kindsMock.mockResolvedValue([slack, typed]);
		setMock.mockResolvedValue(row({ kind: 'email', config: {}, secrets_set: [] }));
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		expect(screen.getByText(/Needs Slack installed and turned on first/)).toBeTruthy();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Add/ })[1]);
		// Only the org-level schema is drawn, not the project one.
		expect(screen.queryByLabelText('never')).toBeNull();
		await fireEvent.input(input('port'), { target: { value: '587' } });
		expect(input('port').type).toBe('number');
		await fireEvent.change(screen.getByLabelText('mode'), { target: { value: 'tls' } });
		await fireEvent.click(input('verbose'));
		await fireEvent.input(screen.getByLabelText('routes (JSON)'), { target: { value: '[{"to":"a"}]' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(setMock).toHaveBeenCalledTimes(1));
		expect(setMock).toHaveBeenCalledWith(undefined, ORG, 'email', { enabled: true, config: { port: 587, mode: 'tls', verbose: true, routes: [{ to: 'a' }] } });
	});

	it('shows JSON that does not parse as a field problem and sends nothing', async () => {
		kindsMock.mockResolvedValue([
			{ ...slack, levels: [{ level: 'org', schema: { type: 'object', properties: { routes: { type: 'array', items: { type: 'object' } } } } }] }
		]);
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('button', { name: /^Add/ }));
		await fireEvent.input(screen.getByLabelText('routes (JSON)'), { target: { value: '[{' } });
		await fireEvent.submit(screen.getByRole('form', { name: 'Add Slack' }));
		expect((await screen.findByText(/routes is not valid JSON/)).textContent).toContain('JSON');
		expect(setMock).not.toHaveBeenCalled();
	});

	it('shows the server’s refusal of a requirement as it comes', async () => {
		setMock.mockRejectedValue(problem(422, '"slack" requires "github", which is not installed and enabled in this organization'));
		mount();
		await screen.findByRole('list', { name: 'Integrations' });
		await fireEvent.click(screen.getByRole('button', { name: /^Add/ }));
		await fireEvent.input(input('Workspace'), { target: { value: 'a' } });
		await fireEvent.input(input('Bot token'), { target: { value: TOKEN } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((await screen.findByRole('alert')).textContent).toContain('requires "github"');
	});
});

describe('app-install kinds (IMM-2980)', () => {
	const github: IntegrationKind = {
		kind: 'github',
		name: 'GitHub',
		description: 'Repos.',
		auth_model: 'app_install',
		linkable: false,
		requires: [],
		global: { present: false, valid: false },
		levels: [
			{ level: 'global', schema: { type: 'object', properties: { private_key: { type: 'string', writeOnly: true } } } },
			{
				level: 'org',
				schema: {
					type: 'object',
					properties: {
						installation_id: { type: 'integer', title: 'Installation ID', readOnly: true },
						account_login: { type: 'string', title: 'GitHub account', readOnly: true }
					}
				}
			}
		]
	};

	it('says a kind with no valid global config needs operator configuration and hides the install hint', async () => {
		kindsMock.mockResolvedValue([github]);
		render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
		expect(await screen.findByTestId('needs-operator')).toBeTruthy();
		expect(screen.queryByTestId('not-installed-yet')).toBeNull();
		expect(screen.queryByRole('button', { name: /Install on GitHub/ })).toBeNull();
	});

	it('shows "Not installed yet" with an enabled install button that sends the browser to the URL the server issued', async () => {
		kindsMock.mockResolvedValue([{ ...github, global: { present: true, valid: true } }]);
		installMock.mockResolvedValue('https://github.com/apps/huddle/installations/new?state=abc');
		const assign = vi.fn();
		const real = window.location;
		Object.defineProperty(window, 'location', { configurable: true, value: { ...real, href: real.href, assign } });
		try {
			render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
			expect(await screen.findByTestId('not-installed-yet')).toBeTruthy();
			const button = screen.getByRole('button', { name: /Install on GitHub/ }) as HTMLButtonElement;
			expect(button.disabled).toBe(false);
			await fireEvent.click(button);
			await waitFor(() => expect(assign).toHaveBeenCalledWith('https://github.com/apps/huddle/installations/new?state=abc'));
			expect(installMock).toHaveBeenCalledWith(undefined, ORG);
		} finally {
			Object.defineProperty(window, 'location', { configurable: true, value: real });
		}
	});

	it('shows the server text when starting the install is refused', async () => {
		kindsMock.mockResolvedValue([{ ...github, global: { present: true, valid: true } }]);
		installMock.mockRejectedValue(problem(409, 'the GitHub App is not configured on this server'));
		render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
		await fireEvent.click(await screen.findByRole('button', { name: /Install on GitHub/ }));
		expect((await screen.findByRole('alert')).textContent).toContain('not configured');
	});

	it('says what happened when GitHub sends the browser back with ?github=<code>', async () => {
		kindsMock.mockResolvedValue([{ ...github, global: { present: true, valid: true } }]);
		window.history.replaceState({}, '', '/orgs/acme/integrations?github=installation_claimed');
		try {
			render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
			expect((await screen.findByRole('alert')).textContent).toContain('already connected to another organization');
			expect(window.location.search).toBe('');
		} finally {
			window.history.replaceState({}, '', '/');
		}
	});

	it('links to uninstall on GitHub for an installed account (an organization has its own settings page)', async () => {
		kindsMock.mockResolvedValue([{ ...github, global: { present: true, valid: true } }]);
		listMock.mockResolvedValue([row({ kind: 'github', config: { installation_id: 7, account_login: 'acme-inc', account_type: 'Organization' }, secrets_set: [] })]);
		render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
		const link = (await screen.findByRole('link', { name: 'Uninstall on GitHub' })) as HTMLAnchorElement;
		expect(link.href).toBe('https://github.com/organizations/acme-inc/settings/installations/7');
		expect(screen.queryByRole('button', { name: /Install on GitHub/ })).toBeNull();
	});

	it('links a personal account to its own settings page', async () => {
		kindsMock.mockResolvedValue([{ ...github, global: { present: true, valid: true } }]);
		listMock.mockResolvedValue([row({ kind: 'github', config: { installation_id: 9, account_login: 'me', account_type: 'User' }, secrets_set: [] })]);
		render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
		const link = (await screen.findByRole('link', { name: 'Uninstall on GitHub' })) as HTMLAnchorElement;
		expect(link.href).toBe('https://github.com/settings/installations/9');
	});

	it('shows the account once bound and no install hint', async () => {
		kindsMock.mockResolvedValue([{ ...github, global: { present: true, valid: true } }]);
		listMock.mockResolvedValue([row({ kind: 'github', config: { installation_id: 7, account_login: 'acme-inc' }, secrets_set: [] })]);
		render(OrgIntegrations, { orgID: ORG, orgName: 'Acme' });
		expect((await screen.findAllByText('acme-inc')).length).toBeGreaterThan(0);
		expect(screen.queryByTestId('not-installed-yet')).toBeNull();
	});
	it('shows email as set up on its own tab: its status, and no Add, Edit, Enable or Remove (IMM-3005)', async () => {
		const email: IntegrationKind = { kind: 'email', name: 'Email', description: 'Mail.', auth_model: 'keys', linkable: false, requires: [], levels: [], managed_elsewhere: true };
		kindsMock.mockResolvedValue([email]);
		listMock.mockResolvedValue([row({ kind: 'email', config: { kind: 'ses' }, secrets_set: ['secret_access_key'] })]);
		mount();
		expect(await screen.findByText('Installed')).toBeTruthy();
		expect(screen.getByTestId('managed-elsewhere').textContent).toContain('Email tab');
		for (const name of [/^Add/, /^Edit/, /^Remove/, /^Enabled/]) {
			expect(screen.queryByRole('button', { name })).toBeNull();
		}
		expect(screen.queryByRole('checkbox')).toBeNull();
	});
});
