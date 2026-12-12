<script lang="ts">
	import { untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { ApiError, SIGN_IN_PATH, getMe, getProject, listProjects, projectAccess, type Me, type Project } from '$lib/api';
	import BarTitle from '$lib/components/BarTitle.svelte';
	import { narrow } from '$lib/narrow.svelte';
	import Breadcrumb from '$lib/components/Breadcrumb.svelte';
	import ProjectsMenuPane from '$lib/components/ProjectsMenuPane.svelte';
	import ProjectFiles from '$lib/components/ProjectFiles.svelte';
	import ProjectWorkflows from '$lib/components/ProjectWorkflows.svelte';
	import ProjectSessions from '$lib/components/ProjectSessions.svelte';
	import { orgSelection } from '$lib/orgSelection.svelte';
	import { rememberSignInReturn } from '$lib/signInReturn';
	import { ORG_PARAM, isMultiOrg, isProjectID, organizationHref, projectEditHref, projectFilesHref, projectPageHref, projectWorkflowsHref, resolveProjectSlug } from '$lib/routing';

	/**
	 * A project's page (IMM-2779): `/projects/<slug>`, with a Sessions tab (the default) and a Files tab,
	 * `?tab=files&path=<folder>&file=<path>`, the one link form for a folder or a file. The slug is resolved in the
	 * selected organization; a slug only one other organization has switches to it. An old `/projects/<id>` link
	 * redirects to the slug. The Files tab is shown to a caller with ProjectFiles: Read (`canReadFiles`, IMM-2760) and needs nothing else: no session is read to show it. A `?tab=files` link without the permission opens Sessions.
	 */
	const slug = $derived(page.params.slug ?? '');
	/** On a phone the project's name sits in the shell's bar (IMM-3066) and the page's h1 stays for screen readers only. */
	const phone = $derived(narrow.current);
	let project: Project | null = $state(null);
	let me: Me | null = $state(null);
	/** The Files tab is for a caller `/me` says holds ProjectFiles: Read here; the API still decides (a 403 reads inside the tab). */
	const mayReadFiles = $derived.by(() => {
		const p: Project | null = project;
		return p !== null && projectAccess(me).canReadFiles(p.id, p.organization_id);
	});
	/** A `?tab=files` link without that permission lands on Sessions, the default, rather than on a tab it cannot have. */
	/** The Workflows tab (IMM-3036) is for a caller who may run workflows or read their runs here; the API decides. */
	const mayRunWorkflows = $derived.by(() => {
		const p: Project | null = project;
		return p !== null && projectAccess(me).canRunWorkflows(p.id, p.organization_id);
	});
	const mayReadRuns = $derived.by(() => {
		const p: Project | null = project;
		return p !== null && projectAccess(me).canReadWorkflowRuns(p.id, p.organization_id);
	});
	const mayWorkflows = $derived(mayRunWorkflows || mayReadRuns);
	/** IMM-3236: the run form's Permission mode choice: the default is named with PermissionRules: Read, Auto needs Create. */
	const mayReadMode = $derived.by(() => {
		const p: Project | null = project;
		return p !== null && projectAccess(me).canReadPermissionRules(p.id, p.organization_id);
	});
	const mayChooseMode = $derived.by(() => {
		const p: Project | null = project;
		return p !== null && projectAccess(me).canCreatePermissionRules(p.id, p.organization_id);
	});
	const wanted = $derived(page.url.searchParams.get('tab'));
	const tab = $derived(wanted === 'files' && mayReadFiles ? 'files' : wanted === 'workflows' && mayWorkflows ? 'workflows' : 'sessions');
	const runID = $derived(page.url.searchParams.get('run') ?? '');
	const filesPath = $derived(page.url.searchParams.get('path') ?? '');
	const filesFile = $derived(page.url.searchParams.get('file') ?? '');

	let loading = $state(true);
	let error: string | null = $state(null);
	/** A signed-out visitor (a shared link opened before signing in) comes back to this address after sign-in. */
	function signIn() {
		rememberSignInReturn(page.url.pathname + page.url.search);
	}

	const notFound = 'No such project, or you cannot see it.';
	/** The link whose `org` has been applied: a later change of the menu's organization is the person's, and wins over the link's. */
	let applied = '';
	/** A load is running: its own selecting of an organization must not start another. */
	let inFlight = false;

	async function load(ref: string) {
		inFlight = true;
		// A project was on screen: this load follows the person's change of organization, not a link (IMM-2796).
		const hadProject = project !== null;
		loading = true;
		error = null;
		project = null;
		try {
			// A generated link names the project's organization (slugs repeat across organizations): select it when it is
			// one of the caller's. A link without it resolves in the selected organization.
			const linked = page.url.searchParams.get(ORG_PARAM);
			const key = `${ref}${page.url.search}`;
			if (linked && applied !== key) orgSelection.selectBySlug(linked);
			applied = key;
			const [all, who] = await Promise.all([listProjects(), getMe().catch(() => null)]);
			const hit = resolveProjectSlug(all, ref, orgSelection.selected?.id ?? null);
			if (hit.kind === 'not-found' && isProjectID(ref)) {
				// An old link: the id works in any organization, and no project has it as a slug (a slug wins). Select the
				// project's organization, then go to the slug, keeping the tab and folder.
				const p = await getProject(undefined, ref);
				orgSelection.selectBySlug(p.organization_slug);
				const rest = page.url.search.replace(/([?&])org=[^&]*&?/, '$1').replace(/[?&]$/, '');
				const org = `${ORG_PARAM}=${encodeURIComponent(p.organization_slug)}`;
				await goto(`/projects/${encodeURIComponent(p.slug)}${rest === '' ? '?' : rest + '&'}${org}`, { replaceState: true });
				return;
			}
			if (hit.kind === 'not-found') {
				error = notFound;
				return;
			}
			// The person switched organization while a project was on screen and the chosen one has no such slug: their choice
			// stands and they land on the project list. Switching back to the project's organization would be a ping-pong.
			if (hadProject && hit.kind === 'switch') {
				await goto('/projects', { replaceState: true });
				return;
			}
			// A project of another organization: the menu's organization becomes its (IMM-2599 does the same for a session).
			if (hit.kind === 'switch' || orgSelection.selected === null) orgSelection.selectBySlug(hit.project.organization_slug);
			me = who;
			project = hit.project;
		} catch (e) {
			error =
				e instanceof ApiError && (e.status === 404 || e.status === 403)
					? e.status === 403
						? 'You do not have permission to view this project.'
						: notFound
					: 'Could not load the project. Please try again.';
		} finally {
			inFlight = false;
			loading = false;
		}
	}

	// Load once the organizations are known (the selected one decides which project a slug names), again for another
	// slug or link, and again when the menu's organization changes.
	$effect(() => {
		const ref = slug;
		page.url.search;
		const selected = orgSelection.selectedID;
		if (!orgSelection.loaded && !orgSelection.failed) return;
		if (untrack(() => inFlight)) return;
		// A project already on screen from the selected organization stays as it is.
		if (untrack(() => project?.organization_id === selected && project.slug === ref)) return;
		untrack(() => void load(ref));
	});
</script>

<ProjectsMenuPane />

<div class="stack">
	{#if orgSelection.noUser === 'signed-out'}
		<!-- IMM-3078: the shell found nobody signed in, so the load would wait for organizations that never come. -->
		<p role="status">You are not signed in.</p>
		<!-- A full page load: sign-in is a server redirect, not an app route. The link is remembered so the home page sends the visitor back to it. -->
		<a class="button" href={SIGN_IN_PATH} data-sveltekit-reload onclick={signIn}>Sign in with Google</a>
	{:else if orgSelection.noUser === 'me-failed'}
		<p class="error" role="alert">Could not reach Huddle. Try again.</p>
		<button class="button" type="button" onclick={() => location.reload()}>Retry</button>
	{:else if loading}
		<p role="status">Loading the project…</p>
	{:else if error}
		<p class="error" role="alert">{error}</p>
		<Breadcrumb items={[{ label: 'Projects', href: '/projects' }, { label: 'Project' }]} />
	{:else if project}
		<!-- IMM-2797: the one breadcrumb: the organization when there are several, the projects list, this project. -->
		<Breadcrumb
			items={[
				...(isMultiOrg(me) ? [{ label: orgSelection.organizations.find((o) => o.slug === project?.organization_slug)?.name ?? project.organization_slug, href: organizationHref({ slug: project.organization_slug }) }] : []),
				{ label: 'Projects', href: '/projects' },
				{ label: project.name }
			]} />
		{#if phone}
			<BarTitle>
				<div class="bar-row">
					<span class="bar-name" data-testid="bar-name">{project?.name ?? ''}</span>
					<!-- IMM-3067: the edit button sits beside the name in the bar on a phone, and is not in the page then. -->
					{#if project && projectAccess(me).canEdit(project.id, project.organization_id)}
						<a class="bar-edit" href={projectEditHref(project)} aria-label="Edit project" title="Edit project">
							<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" /></svg>
						</a>
					{/if}
				</div>
			</BarTitle>
		{/if}
		<header>
			<h1 class:visually-hidden={phone}>{project.name}</h1>
			<p class="lede">
				<!-- IMM-2703: for a caller who may edit the project; the API still decides. -->
				{#if !phone && projectAccess(me).canEdit(project.id, project.organization_id)}
					<a class="edit-link" href={projectEditHref(project)}>Edit project</a>
				{/if}
			</p>
		</header>
		<nav class="tabs" aria-label="Project">
			<a href={projectPageHref(project)} aria-current={tab === 'sessions' ? 'page' : undefined} class:current={tab === 'sessions'}>Sessions</a>
			{#if mayReadFiles}
				<a href={projectFilesHref(project)} aria-current={tab === 'files' ? 'page' : undefined} class:current={tab === 'files'}>Files</a>
			{/if}
			{#if mayWorkflows}
				<a href={projectWorkflowsHref(project)} aria-current={tab === 'workflows' ? 'page' : undefined} class:current={tab === 'workflows'}>Workflows</a>
			{/if}
		</nav>
		{#if tab === 'workflows'}
			{#key project.id}
				<ProjectWorkflows {project} run={runID} canRun={mayRunWorkflows} canRead={mayReadRuns} canReadMode={mayReadMode} canChooseMode={mayChooseMode} />
			{/key}
		{:else if tab === 'files'}
			<ProjectFiles projectID={project.id} slug={project.slug} organization={project.organization_slug} path={filesPath} file={filesFile} />
		{:else}
			{#key project.id}
				<ProjectSessions {project} />
			{/key}
		{/if}
	{/if}
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
		min-width: 0;
	}
	.error,
	.lede {
		color: var(--ink-dim);
	}
	.error {
		color: var(--red);
	}
	.lede {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xs) var(--space-m);
	}
	.lede a {
		display: inline-flex;
		align-items: center;
		min-height: var(--touch, 44px);
	}
	h1 {
		overflow-wrap: anywhere;
	}
	.bar-row {
		display: flex;
		align-items: center;
		min-width: 0;
	}
	.bar-edit {
		flex: none;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		color: var(--ink-dim);
	}
	.bar-name {
		flex: 1 1 0;
		min-width: 0;
		display: block;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-weight: var(--font-semibold);
	}
	.tabs {
		display: flex;
		gap: var(--space-xs);
		border-bottom: 1px solid var(--border);
	}
	.tabs a {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		flex: 1 1 0;
		max-width: 10rem;
		min-height: var(--touch, 44px);
		padding: 0 var(--space-m);
		color: var(--ink-dim);
		text-decoration: none;
		border-bottom: 2px solid transparent;
	}
	.tabs a.current {
		color: var(--ink);
		font-weight: var(--font-semibold);
		border-bottom-color: currentColor;
	}
</style>
