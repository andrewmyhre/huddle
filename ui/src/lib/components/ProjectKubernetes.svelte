<script lang="ts">
	import { onMount } from 'svelte';
	import { getProjectKubernetes, ApiError, type ProjectKubernetes, type KubeGrant } from '$lib/api';
	import { copyText } from '$lib/clipboard';
	import { KUBE_ROLES, renderRoleBinding, validNamespace, type KubeRole } from '$lib/kubeRoleBinding';

	/**
	 * A project's Kubernetes grants (IMM-2964). Every session of the project runs
	 * as one ServiceAccount; a namespace grants it a role by holding a RoleBinding
	 * to that account in its own manifests, added by pull request and merged by the
	 * namespace's owner. Huddle only detects the bindings and explains: it writes
	 * none, and so there is no grant button, only a manifest to copy. Everyone who
	 * can open the project reads it.
	 */
	let { projectID }: { projectID: string } = $props();

	let data = $state<ProjectKubernetes | null>(null);
	let loading = $state(true);
	let loadError: string | null = $state(null);
	let namespace = $state('');
	let role: KubeRole = $state('view');
	let copyStatus: '' | 'copied' | 'failed' = $state('');
	let copyTimer: ReturnType<typeof setTimeout> | undefined;

	async function load() {
		try {
			data = await getProjectKubernetes(undefined, projectID);
			loadError = null;
		} catch (e) {
			data = null;
			loadError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this project’s Kubernetes grants.'
					: 'Could not load the Kubernetes grants. Please try again.';
		}
		loading = false;
	}

	onMount(() => {
		load();
		return () => clearTimeout(copyTimer);
	});

	const nsOK = $derived(validNamespace(namespace));
	const manifest = $derived(
		data
			? renderRoleBinding({
					namespace: nsOK ? namespace : '<namespace>',
					role,
					serviceAccount: data.service_account,
					serviceAccountNamespace: data.namespace
				})
			: ''
	);

	async function copy() {
		const r = await copyText(manifest);
		copyStatus = r === 'ok' ? 'copied' : 'failed';
		clearTimeout(copyTimer);
		copyTimer = setTimeout(() => (copyStatus = ''), 2000);
	}

	function where(g: KubeGrant): string {
		return g.cluster_wide ? 'Whole cluster' : g.namespace;
	}

	function source(g: KubeGrant): string {
		const kind = g.argocd_managed ? 'Managed by ArgoCD' : 'Not managed by ArgoCD';
		const via = g.via_group ? `, through group ${g.via_group}` : '';
		return `${g.binding_kind} ${g.binding}${via}. ${kind}.`;
	}
</script>

<section class="kube" aria-label="Kubernetes grants">
	<h3>Kubernetes</h3>
	{#if loading}
		<p role="status">Loading Kubernetes grants…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else if data}
		{#if !data.subject}
			<p class="meta">Sessions have no Kubernetes ServiceAccount on this server.</p>
		{:else}
			<p class="meta">
				Every session of this project runs as one ServiceAccount. It holds no role until a namespace grants one: the
				namespace's own manifests hold a RoleBinding to it, added by pull request and merged by the namespace's owner. Huddle
				never writes a binding, it only shows the ones it finds.
			</p>
			<p class="meta">Subject: <code class="subject">{data.subject}</code></p>
			{#if !data.api_server_configured}
				<p class="error" role="alert">
					No API server address is configured on this server, so launches carry no NetworkPolicy rule to the API server. The
					cluster's Cilium policy may still let sessions reach it.
				</p>
			{/if}

			<h4>Grants</h4>
			{#if data.roles_unknown}
				<p class="error" role="alert">
					The bindings could not be read, so this cannot say what the project holds. Ask the agent to run
					<code>kubectl auth can-i --list -n &lt;namespace&gt;</code>.
				</p>
			{:else if data.grants.length === 0}
				<p class="empty">
					No grants. The project's agents can do only what any authenticated account can, so they cannot read pods or logs in any
					namespace. To give them access, add a RoleBinding like the one below to the namespace's manifests.
				</p>
			{:else}
				<ul class="grants" aria-label="Grants">
					{#each data.grants as g (g.binding_kind + '/' + g.namespace + '/' + g.binding + '/' + g.via_group)}
						<li>
							<span class="where">{where(g)}</span>
							<span class="role">{g.role_kind} {g.role_name}</span>
							<span class="meta">{source(g)}</span>
						</li>
					{/each}
				</ul>
			{/if}

			<h4>Request access</h4>
			<p class="meta">Ask the project agent to open a PR adding this to the namespace's manifests.</p>
			<div class="field">
				<label for="kube-ns">Namespace</label>
				<input id="kube-ns" type="text" bind:value={namespace} autocomplete="off" autocapitalize="none" spellcheck="false" maxlength="63" placeholder="media" aria-invalid={namespace !== '' && !nsOK} />
				{#if namespace !== '' && !nsOK}
					<p class="error">A namespace is lowercase letters, digits and hyphens, and starts and ends with a letter or digit.</p>
				{/if}
			</div>
			<div class="field">
				<label for="kube-role">Role</label>
				<select id="kube-role" value={role} onchange={(e) => (role = e.currentTarget.value as KubeRole)}>
					{#each KUBE_ROLES as r (r)}<option value={r}>{r}</option>{/each}
				</select>
				<p class="meta">view reads most objects and pod logs, not Secrets. edit also changes workloads. admin also manages roles in the namespace.</p>
			</div>
			<pre class="manifest" aria-label="RoleBinding manifest"><code>{manifest}</code></pre>
			<div class="actions">
				<button type="button" class="button primary" onclick={copy} disabled={!nsOK}>Copy RoleBinding</button>
				<span class="status" role="status" aria-live="polite">
					{#if copyStatus === 'copied'}Copied{:else if copyStatus === 'failed'}Could not copy. Select the text above instead.{/if}
				</span>
			</div>
		{/if}
	{/if}
</section>

<style>
	.kube {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	h3,
	h4 {
		margin: var(--space-s, 0.5rem) 0 0;
	}

	h3 {
		font-size: 1rem;
	}

	h4 {
		font-size: 0.95rem;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.meta,
	.empty {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.subject {
		overflow-wrap: anywhere;
		user-select: all;
	}

	.grants {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.grants li {
		display: grid;
		gap: 0.15rem;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.where {
		font-weight: var(--font-semibold);
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.field input,
	.field select {
		font: inherit;
		padding: 8px 10px;
		min-height: var(--touch, 44px);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
		box-sizing: border-box;
	}

	.manifest {
		margin: 0;
		padding: var(--space-s, 0.5rem);
		overflow-x: auto;
		max-width: 100%;
		font-size: 0.8rem;
		user-select: all;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-s, 0.5rem);
	}

	.status {
		font-size: 0.85rem;
		color: var(--ink-dim);
	}
</style>
