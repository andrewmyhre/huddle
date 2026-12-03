<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		listOrganizations,
		listProjects,
		patchOrganization,
		deleteOrganization,
		getMe,
		organizationAccess,
		problemText,
		ApiError,
		type Organization,
		type OrganizationAccess,
		type Project
	} from '$lib/api';
	import { organizationHref } from '$lib/routing';
	import OrganizationForm from '$lib/components/OrganizationForm.svelte';

	/**
	 * The organizations the caller is bound in (IMM-2185): add one (any signed-in
	 * user, who becomes its Owner, IMM-2249), rename one (Organizations: Patch
	 * there), and remove an empty one (its Owner, or a global Admin), the default
	 * organization included. The API refuses removing one that still has a
	 * project with 409; that answer is shown as it comes.
	 */

	let organizations: Organization[] = $state([]);
	let projects: Project[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);
	let access = $state<OrganizationAccess>(organizationAccess(null));

	// Whether the add form is open.
	let adding = $state(false);
	// The organization being renamed, and its draft name.
	let renaming: Organization | null = $state(null);
	let renameTo = $state('');
	let toDelete: Organization | null = $state(null);

	function describe(e: unknown, conflict: string): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 409) return text ? `${conflict} ${text}` : conflict;
			if (e.status === 403) return text ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			return text || `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	/** The projects of an organization the caller can read. */
	function projectsOf(o: Organization): Project[] {
		return projects.filter((p) => p.organization_id === o.id);
	}

	async function load() {
		loading = true;
		listError = null;
		try {
			[organizations, projects] = await Promise.all([listOrganizations(), listProjects()]);
		} catch (e) {
			organizations = [];
			listError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to view organizations.'
					: 'Could not load organizations. Please try again.';
		} finally {
			loading = false;
		}
	}

	async function loadAccess() {
		try {
			access = organizationAccess(await getMe());
		} catch {
			access = organizationAccess(null);
		}
	}

	onMount(() => {
		load();
		loadAccess();
	});

	function startRename(o: Organization) {
		renaming = o;
		renameTo = o.name;
		actionError = null;
	}

	async function rename(e: SubmitEvent) {
		e.preventDefault();
		const target = renaming;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			await patchOrganization(undefined, target.id, { name: renameTo.trim() });
			renaming = null;
			await load();
		} catch (err) {
			actionError = describe(err, 'The organization could not be renamed.');
		} finally {
			busy = false;
		}
	}

	async function confirmRemove() {
		const target = toDelete;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			await deleteOrganization(undefined, target.id);
			toDelete = null;
			await load();
		} catch (err) {
			actionError = describe(err, `“${target.name}” cannot be removed.`);
			toDelete = null;
		} finally {
			busy = false;
		}
	}
</script>

<div class="stack">
	<header>
		<h1>Organizations</h1>
		<p class="lede">Every project belongs to one organization. A role bound in an organization applies in each of its projects.</p>
	</header>

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}

	{#if access.canCreate}
		{#if adding}
			<OrganizationForm id="org" label="Add an organization" oncancel={() => (adding = false)} />
		{:else}
			<div class="list-head">
				<button type="button" class="button primary" onclick={() => ((adding = true), (actionError = null))} disabled={loading}>
					Add organization
				</button>
			</div>
		{/if}
	{/if}

	{#if loading}
		<p role="status">Loading organizations…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if organizations.length === 0}
		<p class="empty">You are not in any organization yet.</p>
	{:else}
		<ul class="orgs" aria-label="Organizations">
			{#each organizations as o (o.id)}
				{@const count = projectsOf(o).length}
				<li class="org">
					{#if renaming?.id === o.id}
						<form class="rename" onsubmit={rename} aria-label="Rename {o.name}">
							<label for="org-rename">Name</label>
							<input id="org-rename" type="text" bind:value={renameTo} required autocomplete="off" disabled={busy} />
							<button type="submit" class="button primary" disabled={busy}>Save</button>
							<button type="button" class="button" onclick={() => (renaming = null)} disabled={busy}>Cancel</button>
						</form>
					{:else}
						<div class="org-main">
							<a class="org-name" href={organizationHref(o)}>{o.name}</a>
							<span class="org-slug">{o.slug}</span>
							<span class="org-meta">
								{count} project{count === 1 ? '' : 's'}
							</span>
						</div>
						<div class="org-actions">
							{#if access.canRename(o.id)}
								<button type="button" class="button" onclick={() => startRename(o)}>Rename</button>
							{/if}
							{#if access.canDelete(o.id) && count === 0}
								<button type="button" class="button danger" onclick={() => ((toDelete = o), (actionError = null))}>Delete</button>
							{/if}
						</div>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if toDelete}
		<ConfirmDialog
			title="Remove “{toDelete.name}”?"
			confirmLabel="Remove"
			busyLabel="Removing…"
			{busy}
			oncancel={() => (toDelete = null)}
			onconfirm={confirmRemove}
		>
			<p>Its role bindings are deleted and it cannot be recovered. Only an organization with no projects can be removed.</p>
		</ConfirmDialog>
	{/if}
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-xl);
	}

	.lede {
		margin: var(--space-xs) 0 0;
		color: var(--ink-dim);
	}

	.empty {
		color: var(--ink-dim);
	}

	.error {
		color: var(--red);
	}

	.list-head {
		display: flex;
		justify-content: flex-end;
		max-width: 44rem;
	}

	.rename {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xs);
	}

	.orgs {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
		max-width: 44rem;
	}

	.org {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-m);
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		background: var(--surface);
	}

	/* Name, then slug, then meta. Flex rather than a grid of columns: an item
	   that does not fit on the line takes a line of its own at full width, so
	   a long slug wraps at its hyphens instead of becoming a narrow column. */
	.org-main {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 var(--space-s);
		min-width: 0;
		flex: 1 1 12rem;
	}

	.org-main > * {
		min-width: 0;
		max-width: 100%;
	}

	.org-name {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	.org-slug {
		color: var(--ink-dim);
		font-family: var(--font-mono);
		overflow-wrap: anywhere;
	}

	.org-meta {
		flex-basis: 100%;
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.org-actions {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.stack,
	.org,
	.rename {
		min-width: 0;
	}

	/* The same as the project form's inputs, and never wider than the screen. */
	input[type='text'] {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: inherit;
		box-sizing: border-box;
		width: 100%;
		max-width: 30rem;
		min-width: 0;
	}

	input[type='text']:focus {
		outline: 2px solid var(--focus-ring);
		outline-offset: 1px;
	}


	/* Below about 520px the actions go under the text rather than beside it,
	   so the text has the card's full width. */
	@media (max-width: 520px) {
		.org {
			flex-direction: column;
			align-items: stretch;
		}

		.org-main {
			flex: 0 0 auto;
		}
	}
</style>
