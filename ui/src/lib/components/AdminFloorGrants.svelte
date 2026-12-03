<script lang="ts">
	import { onMount } from 'svelte';
	import ProjectProtectedNamespaces from './ProjectProtectedNamespaces.svelte';
	import { listAdminProjects, listEgressGrants, problemText, ApiError, type AdminProject, type ProjectEgressEntry } from '$lib/api';

	/**
	 * The Admin page's home for floor grants (IMM-2916). A global Admin with no
	 * organization role cannot open a project's Network tab, so the project is
	 * picked here from `GET /admin/projects` (IMM-2930), a drop-down grouped by
	 * organization. The grants come from `GET /admin/projects/{id}/egress-grants`
	 * (the Network tab reads them from the project's own list, which this Admin
	 * cannot read) and feed the same section component.
	 */
	let projects: AdminProject[] = $state([]);
	let listed = $state(false);
	let picked = $state('');
	let projectID: string | null = $state(null);
	let grants: ProjectEgressEntry[] = $state([]);
	let loading = $state(false);
	let error: string | null = $state(null);

	// Grouped by organization id whatever the input order, so a mis-sorted list cannot repeat a key.
	// Organization names are not unique (every personal organization is "Personal"), so a name
	// that is shared gets a short id suffix to tell the groups apart.
	const groups = $derived.by(() => {
		const byOrg = new Map<string, { id: string; name: string; projects: AdminProject[] }>();
		for (const p of projects) {
			const g = byOrg.get(p.organizationId);
			if (g) g.projects.push(p);
			else byOrg.set(p.organizationId, { id: p.organizationId, name: p.organizationName, projects: [p] });
		}
		const all = [...byOrg.values()];
		const count = new Map<string, number>();
		for (const g of all) count.set(g.name, (count.get(g.name) ?? 0) + 1);
		return all.map((g) => ({ ...g, label: (count.get(g.name) ?? 0) > 1 ? `${g.name} (${g.id.slice(0, 8)})` : g.name }));
	});
	const chosen = $derived(projects.find((p) => p.id === projectID) ?? null);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 404) return 'That project no longer exists.';
			const text = problemText(e.problem);
			if (e.status === 403) return text !== '' ? text : 'Only the global Admin can read a project’s protected-namespace grants.';
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function loadProjects() {
		error = null;
		listed = false;
		try {
			projects = await listAdminProjects();
		} catch (e) {
			error = describe(e);
		} finally {
			listed = true;
		}
	}

	onMount(loadProjects);

	async function reload(): Promise<void> {
		const asked = projectID;
		if (!asked) return;
		const fresh = await listEgressGrants(undefined, asked);
		// A reload that outlives a switch to another project must not overwrite that project's grants.
		if (projectID === asked) grants = fresh;
	}

	async function choose(ev: Event) {
		const id = (ev.currentTarget as HTMLSelectElement).value;
		picked = id;
		error = null;
		if (id === '') {
			projectID = null;
			grants = [];
			return;
		}
		loading = true;
		try {
			const found = await listEgressGrants(undefined, id);
			// A slower answer for an earlier pick must not replace a later one.
			if (picked !== id) return;
			grants = found;
			projectID = id;
		} catch (e) {
			if (picked !== id) return;
			projectID = null;
			grants = [];
			error = describe(e);
		} finally {
			if (picked === id) loading = false;
		}
	}
</script>

<section class="floor-admin" aria-labelledby="floor-admin-heading">
	<h2 id="floor-admin-heading">Protected namespaces</h2>
	<p class="meta">Grant a project a protected (system or infrastructure) namespace or Service, or revoke one, without an organization role. Pick the project.</p>
	<label>
		Project
		<select value={picked} onchange={choose} disabled={!listed || projects.length === 0}>
			<option value="">{!listed ? 'Loading projects…' : projects.length === 0 ? 'No projects' : 'Choose a project'}</option>
			{#each groups as g (g.id)}
				<optgroup label={g.label}>
					{#each g.projects as p (p.id)}
						<option value={p.id}>{p.name}</option>
					{/each}
				</optgroup>
			{/each}
		</select>
	</label>
	{#if error}
		<p class="error" role="alert">{error}</p>
	{/if}
	{#if listed && projects.length === 0 && error}
		<button type="button" class="button" onclick={loadProjects}>Retry</button>
	{/if}
	{#if projectID}
		<h3 class="chosen">{chosen?.name ?? 'Project'} <small>{projectID}</small></h3>
		{#key projectID}
			<ProjectProtectedNamespaces {projectID} {grants} onChanged={reload} />
		{/key}
	{/if}
</section>

<style>
	.floor-admin {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	h2 {
		margin: 0;
		font-size: 1.1rem;
	}
	label {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}
	select {
		min-height: 44px;
		min-width: 0;
		max-width: 100%;
	}
	.button {
		min-height: 44px;
	}
	.chosen {
		margin: 0;
		font-size: 1rem;
		overflow-wrap: anywhere;
	}
	.chosen small {
		color: var(--ink-dim);
		font-size: 0.75rem;
		font-weight: normal;
	}
	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}
	.error {
		margin: 0;
		color: var(--tone-red);
	}
</style>
