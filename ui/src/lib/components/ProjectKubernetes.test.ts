import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectKubernetes from './ProjectKubernetes.svelte';
import { ApiError, getProjectKubernetes, type ProjectKubernetes as Data, type KubeGrant } from '$lib/api';
import { renderRoleBinding, validNamespace } from '$lib/kubeRoleBinding';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getProjectKubernetes: vi.fn() };
});

const getMock = vi.mocked(getProjectKubernetes);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const SA = `proj-${PROJECT}`;
const SUBJECT = `system:serviceaccount:huddle-go-agents:${SA}`;

const grant = (over: Partial<KubeGrant> = {}): KubeGrant => ({
	namespace: 'media',
	cluster_wide: false,
	role_kind: 'ClusterRole',
	role_name: 'view',
	binding_kind: 'RoleBinding',
	binding: 'media-view',
	via_group: '',
	argocd_managed: true,
	...over
});

const data = (over: Partial<Data> = {}): Data => ({
	subject: SUBJECT,
	namespace: 'huddle-go-agents',
	service_account: SA,
	api_server_configured: true,
	grants: [],
	roles_unknown: false,
	...over
});

const problem = (status: number) => new ApiError(status, 'x', { title: 'x', status } as never);
const copyButton = () => screen.getByRole('button', { name: 'Copy RoleBinding' }) as HTMLButtonElement;
const manifestText = () => screen.getByLabelText('RoleBinding manifest').textContent ?? '';

let written: string[];
beforeEach(() => {
	vi.clearAllMocks();
	getMock.mockResolvedValue(data());
	written = [];
	vi.stubGlobal('navigator', { clipboard: { writeText: vi.fn(async (t: string) => void written.push(t)) } });
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

describe('ProjectKubernetes grants (IMM-2964)', () => {
	it('lists each grant with where, role, binding and whether ArgoCD manages it', async () => {
		getMock.mockResolvedValue(
			data({
				grants: [
					grant({ namespace: '', cluster_wide: true, binding_kind: 'ClusterRoleBinding', binding: 'all-view', argocd_managed: false }),
					grant(),
					grant({ namespace: 'lab', role_kind: 'Role', role_name: 'logs', binding: 'g', via_group: 'system:serviceaccounts:huddle-go-agents', argocd_managed: false })
				]
			})
		);
		render(ProjectKubernetes, { projectID: PROJECT });
		const rows = within(await screen.findByRole('list', { name: 'Grants' })).getAllByRole('listitem');
		expect(getMock).toHaveBeenCalledWith(undefined, PROJECT);
		expect(rows).toHaveLength(3);
		expect(rows[0].textContent).toContain('Whole cluster');
		expect(rows[0].textContent).toContain('ClusterRoleBinding all-view. Not managed by ArgoCD.');
		expect(rows[1].textContent).toContain('media');
		expect(rows[1].textContent).toContain('ClusterRole view');
		expect(rows[1].textContent).toContain('RoleBinding media-view. Managed by ArgoCD.');
		expect(rows[2].textContent).toContain('Role logs');
		expect(rows[2].textContent).toContain('through group system:serviceaccounts:huddle-go-agents');
	});

	it('explains the model when there are no grants, and shows the subject', async () => {
		render(ProjectKubernetes, { projectID: PROJECT });
		const subject = await screen.findByText(SUBJECT);
		expect(subject.tagName).toBe('CODE');
		expect(screen.getByText(/No grants\./)).toBeTruthy();
		expect(screen.getByText(/Huddle\s+never writes a binding/)).toBeTruthy();
		expect(screen.queryByRole('list', { name: 'Grants' })).toBeNull();
	});

	it('says the roles are unknown rather than none when the read failed', async () => {
		getMock.mockResolvedValue(data({ roles_unknown: true }));
		render(ProjectKubernetes, { projectID: PROJECT });
		expect(await screen.findByText(/The bindings could not be read/)).toBeTruthy();
		expect(screen.queryByText(/No grants\./)).toBeNull();
	});

	it('warns when no API server address is configured, and only then', async () => {
		getMock.mockResolvedValue(data({ api_server_configured: false }));
		render(ProjectKubernetes, { projectID: PROJECT });
		expect(await screen.findByText(/No API server address is configured/)).toBeTruthy();
		cleanup();
		getMock.mockResolvedValue(data());
		render(ProjectKubernetes, { projectID: PROJECT });
		await screen.findByText(SUBJECT);
		expect(screen.queryByText(/No API server address is configured/)).toBeNull();
	});

	it('offers no snippet without a Kubernetes runtime', async () => {
		getMock.mockResolvedValue(data({ subject: '', namespace: '' }));
		render(ProjectKubernetes, { projectID: PROJECT });
		expect(await screen.findByText('Sessions have no Kubernetes ServiceAccount on this server.')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Copy RoleBinding' })).toBeNull();
	});

	it('says when it cannot be read, and when a member may not', async () => {
		getMock.mockRejectedValue(problem(500));
		const { unmount } = render(ProjectKubernetes, { projectID: PROJECT });
		expect(await screen.findByText('Could not load the Kubernetes grants. Please try again.')).toBeTruthy();
		unmount();
		getMock.mockRejectedValue(problem(403));
		render(ProjectKubernetes, { projectID: PROJECT });
		expect(await screen.findByText('You do not have permission to see this project’s Kubernetes grants.')).toBeTruthy();
	});
});

describe('ProjectKubernetes Copy RoleBinding (IMM-2964)', () => {
	it('names the PR route and renders the subject exactly, copying what it shows', async () => {
		render(ProjectKubernetes, { projectID: PROJECT });
		await screen.findByText(SUBJECT);
		expect(screen.getByText("Ask the project agent to open a PR adding this to the namespace's manifests.")).toBeTruthy();
		expect(copyButton().disabled).toBe(true); // no namespace yet
		await fireEvent.input(screen.getByLabelText('Namespace'), { target: { value: 'media' } });
		expect(copyButton().disabled).toBe(false);
		const m = manifestText();
		expect(m).toContain(`  - kind: ServiceAccount\n    name: ${SA}\n    namespace: huddle-go-agents\n`);
		expect(m).toContain(`metadata:\n  name: ${SA}-view\n  namespace: media\n`);
		expect(m).toContain('  kind: ClusterRole\n  name: view\n');
		await fireEvent.click(copyButton());
		await waitFor(() => expect(written).toEqual([m]));
		expect(await screen.findByText('Copied')).toBeTruthy();
	});

	it('switches the role, defaulting to view', async () => {
		render(ProjectKubernetes, { projectID: PROJECT });
		await screen.findByText(SUBJECT);
		const select = screen.getByLabelText('Role') as HTMLSelectElement;
		expect(select.value).toBe('view');
		expect([...select.options].map((o) => o.value)).toEqual(['view', 'edit', 'admin']);
		await fireEvent.input(screen.getByLabelText('Namespace'), { target: { value: 'media' } });
		await fireEvent.change(select, { target: { value: 'admin' } });
		await waitFor(() => expect(manifestText()).toContain(`  name: ${SA}-admin\n`));
		expect(manifestText()).toContain('  kind: ClusterRole\n  name: admin\n');
	});

	it('refuses a namespace that is not a DNS label, with the reason, and copies nothing', async () => {
		render(ProjectKubernetes, { projectID: PROJECT });
		await screen.findByText(SUBJECT);
		await fireEvent.input(screen.getByLabelText('Namespace'), { target: { value: 'Media_1' } });
		expect(copyButton().disabled).toBe(true);
		expect(screen.getByText(/lowercase letters, digits and hyphens/)).toBeTruthy();
		expect(manifestText()).toContain('namespace: <namespace>');
		expect(written).toEqual([]);
	});

	it('says so when the browser refuses the copy', async () => {
		vi.stubGlobal('navigator', { clipboard: { writeText: vi.fn().mockRejectedValue(new Error('no')) } });
		render(ProjectKubernetes, { projectID: PROJECT });
		await screen.findByText(SUBJECT);
		await fireEvent.input(screen.getByLabelText('Namespace'), { target: { value: 'media' } });
		await fireEvent.click(copyButton());
		expect(await screen.findByText(/Could not copy/)).toBeTruthy();
	});
});

describe('the snippet template', () => {
	it('is the manifest agentdocs/pages/llms/kubernetes.md gives agents', () => {
		const md = readFileSync('../agentdocs/pages/llms/kubernetes.md', 'utf8');
		const block = /```yaml\n([\s\S]*?)```/.exec(md);
		expect(block, 'the page has a yaml block').not.toBeNull();
		const fromDocs = block![1]
			.replace('<your ServiceAccount name>-view', `${SA}-view`)
			.replace('<target namespace>', 'media')
			.replace('<your ServiceAccount name, from session.md>', SA)
			.replace('<your ServiceAccount namespace, from session.md>', 'huddle-go-agents');
		expect(fromDocs).not.toMatch(/[<>]/);
		expect(renderRoleBinding({ namespace: 'media', role: 'view', serviceAccount: SA, serviceAccountNamespace: 'huddle-go-agents' }).trimEnd()).toBe(fromDocs.trimEnd());
	});

	it('validates namespaces as DNS-1123 labels', () => {
		for (const ok of ['media', 'a', 'a-b', 'a1', '0a']) expect(validNamespace(ok), ok).toBe(true);
		for (const bad of ['', 'A', 'a_b', '-a', 'a-', 'a.b', 'a b', 'a'.repeat(64)]) expect(validNamespace(bad), bad).toBe(false);
		expect(validNamespace('a'.repeat(63))).toBe(true);
	});
});
