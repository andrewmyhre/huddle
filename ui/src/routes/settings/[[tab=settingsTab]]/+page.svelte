<script lang="ts">
	import { onMount, tick, untrack } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import AdminImages from '$lib/components/AdminImages.svelte';
	import ProjectMcpServers from '$lib/components/ProjectMcpServers.svelte';
	import ProjectSkills from '$lib/components/ProjectSkills.svelte';
	import ProjectProfiles from '$lib/components/ProjectProfiles.svelte';
	import ProjectPermissionRules from '$lib/components/ProjectPermissionRules.svelte';
	import DefaultPermissionMode from '$lib/components/DefaultPermissionMode.svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { settingsTabOf, settingsHref, type SettingsTabKey } from '$lib/settingsTabs';
	import { parseMcpCallback, type McpCallback } from '$lib/mcpCallback';
	import AdminFloorGrants from '$lib/components/AdminFloorGrants.svelte';
	import AdminActivity from '$lib/components/AdminActivity.svelte';
	import AdminDirectory from '$lib/components/AdminDirectory.svelte';
	import AdminInstallProviders from '$lib/components/AdminInstallProviders.svelte';
	import AdminIntegrations from '$lib/components/AdminIntegrations.svelte';
	import ProjectTokens from '$lib/components/ProjectTokens.svelte';
	import TokenRotateAction from '$lib/components/TokenRotateAction.svelte';
	import {
		ApiError,
		blockUser,
		canManageInstallTokens,
		deleteOrganization,
		getMe,
		isGlobalAdmin,
		listAdminOrganizations,
		listAdminUsers,
		problemText,
		setOrganizationProjectLimit,
		unblockUser,
		type AdminOrganization,
		type AdminUser,
		type Me
	} from '$lib/api';

	/**
	 * The Settings page (IMM-2257, design 2.8; was the Admin page, renamed and moved from /admin by IMM-2941): for the
	 * global Admin only. Anyone else gets the not-allowed state and no admin request is made, and is sent on to
	 * Account > Appearance, where the old personal /settings page now lives. The sections are the menu in this
	 * route's layout (+layout.svelte), each at /settings/<segment> (lib/settingsTabs.ts), so the open one is the URL.
	 * The sections:
	 * Organizations (counts, delete; an organization with projects needs its
	 * slug typed before the cascade delete, decision Q5), Users (a paged
	 * list, block and unblock; a 409 shows the server's reason) and Images
	 * (the agent image catalog, IMM-2484) and MCP servers (the installation's
	 * own, which every project of every organization inherits, IMM-2745: its
	 * sign-in returns to /settings/mcp-servers) and Skills (the installation's own, IMM-2880) and Profiles (IMM-2894).
	 */

	type Gate = 'loading' | 'allowed' | 'denied' | 'error';
	let gate = $state<Gate>('loading');
	let me = $state<Me | null>(null);
	// The open section is the path (/settings/<segment>); a missing segment is Organizations.
	const tab = $derived<SettingsTabKey>(settingsTabOf(page.params.tab) ?? 'organizations');
	// What an install MCP server's sign-in sent the browser back with (/settings/mcp-servers?mcp_result=...).
	let mcpCallback = $state<McpCallback | null>(null);

	// ---- Organizations ----
	let orgs = $state<AdminOrganization[]>([]);
	let orgsLoading = $state(false);
	let orgsError = $state<string | null>(null);
	let orgNotice = $state<string | null>(null);
	let toDelete = $state<AdminOrganization | null>(null);
	let typedSlug = $state('');
	let deleting = $state(false);
	let deleteError = $state<string | null>(null);

	// The project limit being edited per organization (IMM-2849): the typed value, and which one is saving.
	let limitDraft = $state<Record<string, string>>({});
	let limitSaving = $state<string | null>(null);
	let limitError = $state<string | null>(null);

	/** The draft for an organization, else its current limit. */
	function draftOf(o: AdminOrganization): string {
		return limitDraft[o.id] ?? String(o.project_limit);
	}

	/** Save a limit, or null for the install default. A refusal is shown and the typed value kept. */
	async function saveLimit(o: AdminOrganization, limit: number | null) {
		limitSaving = o.id;
		limitError = null;
		orgNotice = null;
		try {
			const saved = await setOrganizationProjectLimit(undefined, o.id, limit);
			orgs = orgs.map((x) => (x.id === o.id ? { ...x, project_limit: saved.project_limit, project_limit_custom: saved.custom } : x));
			delete limitDraft[o.id];
			orgNotice = `Project limit of ${o.name} is ${saved.project_limit}${saved.custom ? '' : ' (the default)'}.`;
		} catch (e) {
			limitError = reason(e, `Could not change the project limit of ${o.name}.`);
		} finally {
			limitSaving = null;
		}
	}

	/** A whole number from 0 to 100000, the range the API accepts. */
	function parseLimit(text: string): number | null {
		const t = text.trim();
		if (!/^\d{1,6}$/.test(t)) return null;
		const n = Number(t);
		return n <= 100000 ? n : null;
	}

	// ---- Users ----
	let users = $state<AdminUser[]>([]);
	let usersLoaded = false;
	let usersLoading = $state(false);
	let usersError = $state<string | null>(null);
	let nextAfter = $state<string | null>(null);
	let userError = $state<string | null>(null);
	let toBlock = $state<AdminUser | null>(null);
	let busySubject = $state<string | null>(null);

	let orgAlert: HTMLElement | undefined = $state();
	let userAlert: HTMLElement | undefined = $state();
	let deleteAlert: HTMLElement | undefined = $state();

	const PAGE_SIZE = 50;

	function reason(e: unknown, what: string): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 403) return `${what} You do not have permission.${text ? ` ${text}` : ''}`;
			return text ? `${what} ${text}` : `${what} The server refused that (${e.status}).`;
		}
		return `${what} Something went wrong. Please try again.`;
	}

	/** An alert takes focus when it appears, so a screen reader reads it and the keyboard is next to it. */
	async function focusIn(get: () => HTMLElement | undefined) {
		await tick();
		get()?.focus();
	}

	async function loadOrganizations() {
		orgsLoading = true;
		orgsError = null;
		try {
			orgs = await listAdminOrganizations();
		} catch (e) {
			orgs = [];
			orgsError = reason(e, 'Could not load organizations.');
			focusIn(() => orgAlert);
		} finally {
			orgsLoading = false;
		}
	}

	async function loadUsers(more = false) {
		usersLoading = true;
		usersError = null;
		try {
			const page = await listAdminUsers(undefined, { limit: PAGE_SIZE, ...(more && nextAfter ? { after: nextAfter } : {}) });
			users = more ? [...users, ...page.users] : page.users;
			nextAfter = page.next_after ?? null;
			usersLoaded = true;
		} catch (e) {
			usersError = reason(e, 'Could not load users.');
			focusIn(() => userAlert);
		} finally {
			usersLoading = false;
		}
	}

	onMount(async () => {
		try {
			me = await getMe();
		} catch {
			gate = 'error';
			return;
		}
		if (!isGlobalAdmin(me)) {
			gate = 'denied';
			// Not an Admin: the old personal /settings page (theme, palette) is Account > Appearance now.
			void goto('/account/appearance', { replaceState: true });
			return;
		}
		gate = 'allowed';
		if (tab === 'mcp') mcpCallback = parseMcpCallback(new URLSearchParams(page.url.search));
		loadOrganizations();
	});

	// The users are read the first time their section opens.
	$effect(() => {
		if (gate === 'allowed' && tab === 'users' && !usersLoaded && !usersLoading) untrack(() => loadUsers());
	});

	// ---- Delete an organization ----

	/** An organization with projects is deleted with the cascade, behind the typed slug. */
	const cascading = $derived((toDelete?.project_count ?? 0) > 0);
	const slugMatches = $derived(toDelete !== null && typedSlug === toDelete.slug);

	function askDelete(o: AdminOrganization) {
		toDelete = o;
		typedSlug = '';
		deleteError = null;
		orgNotice = null;
	}

	function cancelDelete() {
		if (deleting) return;
		toDelete = null;
	}

	function cancelBlock() {
		if (busySubject !== null) return;
		toBlock = null;
	}

	async function confirmDelete() {
		const target = toDelete;
		if (!target) return;
		deleting = true;
		deleteError = null;
		try {
			await deleteOrganization(undefined, target.id, target.project_count > 0 ? { cascade: true } : {});
			toDelete = null;
			orgNotice = `Deleted ${target.name}.`;
			await loadOrganizations();
		} catch (e) {
			deleteError = reason(e, `${target.name} could not be deleted.`);
			focusIn(() => deleteAlert);
			// Some projects may be gone already (a failed cascade stops part way): show the real counts.
			await loadOrganizations();
			const fresh = orgs.find((x) => x.id === target.id);
			if (fresh && toDelete?.id === fresh.id) toDelete = fresh;
		} finally {
			deleting = false;
		}
	}

	// ---- Block and unblock ----

	function replaceUser(u: AdminUser) {
		users = users.map((x) => (x.subject === u.subject ? u : x));
	}

	function askBlock(u: AdminUser) {
		toBlock = u;
		userError = null;
	}

	async function act(u: AdminUser, block: boolean) {
		busySubject = u.subject;
		userError = null;
		try {
			replaceUser(block ? await blockUser(undefined, u.subject) : await unblockUser(undefined, u.subject));
			toBlock = null;
		} catch (e) {
			toBlock = null;
			userError = reason(e, `${u.name || u.subject} could not be ${block ? 'blocked' : 'unblocked'}.`);
			focusIn(() => userAlert);
		} finally {
			busySubject = null;
		}
	}

	const day = (iso: string) => iso.slice(0, 10);
</script>

<div class="stack">
	<header>
		<h1>Settings</h1>
		<p class="lede">Operate the instance: organizations, users and agent images. Counts and metadata only, never content.</p>
	</header>

	{#if gate === 'loading'}
		<p role="status">Loading…</p>
	{:else if gate === 'denied'}
		<p class="error" role="alert">You do not have access to this page.</p>
		<p><a href="/">Back to Home</a></p>
	{:else if gate === 'error'}
		<p class="error" role="alert">Could not check your access. Try again.</p>
	{:else}
		{#if tab === 'organizations'}
			<div id="panel-organizations" role="region" aria-label="Organizations" class="panel">
				{#if orgNotice}<p role="status" class="notice">{orgNotice}</p>{/if}
				{#if limitError}<p class="error" role="alert">{limitError}</p>{/if}
				{#if orgsError}<p class="error" role="alert" tabindex="-1" bind:this={orgAlert}>{orgsError}</p>{/if}
				{#if orgsLoading && orgs.length === 0}
					<p role="status">Loading organizations…</p>
				{:else if orgs.length === 0 && !orgsError}
					<p class="empty">There are no organizations.</p>
				{:else}
					<ul class="rows" aria-label="Organizations">
						{#each orgs as o (o.id)}
							<li class="row">
								<div class="main">
									<a class="name" href="/orgs/{o.slug}">{o.name}</a>
									<span class="slug">{o.slug}</span>
									<span class="meta">
										{o.project_count} project{o.project_count === 1 ? '' : 's'}, {o.provider_count} provider{o.provider_count === 1 ? '' : 's'}, {o.member_count} member{o.member_count === 1 ? '' : 's'}
									</span>
									<span class="meta">Created by {o.created_by} on {day(o.created_at)}</span>
									<form
										class="limit"
										onsubmit={(e) => {
											e.preventDefault();
											const n = parseLimit(draftOf(o));
											if (n === null) limitError = `The project limit of ${o.name} must be a whole number from 0 to 100000.`;
											else saveLimit(o, n);
										}}
									>
										<label for="limit-{o.id}">Project limit ({o.project_count} used{o.project_limit_custom ? '' : ', default'})</label>
										<input
											id="limit-{o.id}"
											type="text"
											inputmode="numeric"
											autocomplete="off"
											value={draftOf(o)}
											oninput={(e) => (limitDraft[o.id] = e.currentTarget.value)}
											disabled={limitSaving === o.id}
										/>
										<button type="submit" class="button" disabled={limitSaving === o.id} aria-label="Save project limit of {o.name}">Save</button>
										{#if o.project_limit_custom}
											<button type="button" class="button" disabled={limitSaving === o.id} onclick={() => saveLimit(o, null)} aria-label="Use the default project limit for {o.name}">Use default</button>
										{/if}
									</form>
								</div>
								<div class="actions">
									<a class="button" href="/?organization={encodeURIComponent(o.slug)}&scope=all" aria-label="Sessions of {o.name}">Sessions</a>
									<button type="button" class="button danger" onclick={() => askDelete(o)} aria-label="Delete organization {o.name}">Delete organization</button>
								</div>
							</li>
						{/each}
					</ul>
				{/if}

				{#if toDelete}
					<ConfirmDialog
						title="Delete “{toDelete.name}”?"
						confirmLabel={cascading
							? `Delete organization and ${toDelete.project_count} project${toDelete.project_count === 1 ? '' : 's'}`
							: 'Delete organization'}
						busyLabel="Deleting…"
						busy={deleting}
						confirmDisabled={cascading && !slugMatches}
						oncancel={cancelDelete}
						onconfirm={confirmDelete}
					>
						{#if cascading}
							<p class="warn">
								This permanently deletes <strong>{toDelete.project_count} project{toDelete.project_count === 1 ? '' : 's'}</strong>,
								<strong>{toDelete.provider_count} provider{toDelete.provider_count === 1 ? '' : 's'}</strong> and every role binding in
								<strong>{toDelete.slug}</strong>, with their sessions and files. It cannot be undone.
							</p>
							<label for="confirm-slug">Type <strong>{toDelete.slug}</strong> to confirm</label>
							<input id="confirm-slug" type="text" autocomplete="off" autocapitalize="off" spellcheck="false" bind:value={typedSlug} disabled={deleting} />
						{:else}
							<p>It has no projects. Its role bindings, providers and invitations are deleted with it. It cannot be undone.</p>
						{/if}
						{#if deleteError}<p class="error" role="alert" tabindex="-1" bind:this={deleteAlert}>{deleteError}</p>{/if}
					</ConfirmDialog>
				{/if}
			</div>
		{:else if tab === 'mcp'}
			<div id="panel-mcp" role="region" aria-label="MCP Servers" class="panel">
				<ProjectMcpServers
					scope={{ tier: 'install' }}
					canManage={true}
					callback={mcpCallback}
					onCallbackHandled={() => goto(settingsHref('mcp'), { replaceState: true })}
				/>
			</div>
		{:else if tab === 'skills'}
			<div id="panel-skills" role="region" aria-label="Skills" class="panel">
				<ProjectSkills scope={{ tier: 'install' }} canManage={true} />
			</div>
		{:else if tab === 'profiles'}
			<div id="panel-profiles" role="region" aria-label="Profiles" class="panel">
				<ProjectProfiles scope={{ tier: 'install' }} canManage={true} />
			</div>
		{:else if tab === 'permissions'}
			<div id="panel-permissions" role="region" aria-label="Permissions" class="panel">
				<DefaultPermissionMode scope={{ tier: 'install' }} />
				<ProjectPermissionRules scope={{ tier: 'install' }} />
			</div>
		{:else if tab === 'images'}
			<div id="panel-images" role="region" aria-label="Images" class="panel">
				<AdminImages />
			</div>
		{:else if tab === 'tokens' && canManageInstallTokens(me)}
			<div id="panel-tokens" role="region" aria-label="Tokens" class="panel">
				<ProjectTokens scope="install">
					{#snippet rowActions(t, actions)}
						<TokenRotateAction token={t} rotate={actions.rotate} busy={actions.busy} />
					{/snippet}
				</ProjectTokens>
			</div>
		{:else if tab === 'directory'}
			<div id="panel-directory" role="region" aria-label="Directory" class="panel">
				<AdminDirectory />
			</div>
		{:else if tab === 'floor'}
			<div id="panel-floor" role="region" aria-label="Protected namespaces" class="panel">
				<AdminFloorGrants />
			</div>
		{:else if tab === 'activity'}
			<div id="panel-activity" role="region" aria-label="Activity" class="panel">
				<AdminActivity />
			</div>
		{:else if tab === 'providers'}
			<div id="panel-providers" role="region" aria-label="Providers" class="panel">
				<AdminInstallProviders />
			</div>
		{:else if tab === 'integrations'}
			<div id="panel-integrations" role="region" aria-label="Integrations" class="panel">
				<AdminIntegrations />
			</div>
		{:else}
			<div id="panel-users" role="region" aria-label="Users" class="panel">
				{#if userError}<p class="error" role="alert" tabindex="-1" bind:this={userAlert}>{userError}</p>{/if}
				{#if usersError}<p class="error" role="alert" tabindex="-1" bind:this={userAlert}>{usersError}</p>{/if}
				{#if usersLoading && users.length === 0}
					<p role="status">Loading users…</p>
				{:else if users.length === 0 && !usersError}
					<p class="empty">There are no users.</p>
				{:else}
					<ul class="rows" aria-label="Users">
						{#each users as u (u.subject)}
							<li class="row" class:blocked={u.blocked}>
								<div class="main">
									<span class="name">{u.name || u.subject}</span>
									{#if u.admin}<span class="badge">Admin</span>{/if}
									{#if u.blocked}<span class="badge bad">Blocked</span>{/if}
									{#if u.email}<span class="slug">{u.email}</span>{/if}
									<span class="meta">Last seen {day(u.last_seen)}</span>
									<span class="meta">
										{#if u.organizations.length > 0}Organizations: {u.organizations.join(', ')}{:else}In no organization{/if}
									</span>
								</div>
								<div class="actions">
									{#if u.blocked}
										<button type="button" class="button" disabled={busySubject === u.subject} onclick={() => act(u, false)} aria-label="Unblock {u.name || u.subject}">Unblock</button>
									{:else if u.subject !== me?.id && !u.admin}
										<button type="button" class="button danger" disabled={busySubject === u.subject} onclick={() => askBlock(u)} aria-label="Block {u.name || u.subject}">Block</button>
									{/if}
								</div>
							</li>
						{/each}
					</ul>
					{#if nextAfter}
						<div><button type="button" class="button" onclick={() => loadUsers(true)} disabled={usersLoading}>{usersLoading ? 'Loading…' : 'Load more users'}</button></div>
					{/if}
				{/if}

				{#if toBlock}
					<ConfirmDialog
						title="Block {toBlock.name || toBlock.subject}?"
						confirmLabel="Block user"
						busyLabel="Blocking…"
						busy={busySubject !== null}
						oncancel={cancelBlock}
						onconfirm={() => toBlock && act(toBlock, true)}
					>
						<p>They are refused at sign-in and on every route, lose every role binding, and their invitations are voided. Unblocking lets them sign in again but does not restore the bindings.</p>
					</ConfirmDialog>
				{/if}
			</div>
		{/if}
	{/if}
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
		min-width: 0;
	}

	.lede,
	.empty,
	.meta,
	.slug {
		color: var(--ink-dim);
	}

	.lede {
		margin: var(--space-xs) 0 0;
	}

	.error {
		color: var(--red);
	}

	.notice {
		color: var(--tone-green);
	}

	.panel {
		display: grid;
		gap: var(--space-m);
		min-width: 0;
	}

	.rows a:focus-visible,
	input:focus-visible,
	[tabindex='-1']:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 2px;
	}

	.rows {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
		max-width: 52rem;
	}

	.row {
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
		min-width: 0;
	}

	.row.blocked {
		opacity: 0.8;
	}

	.main {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0 var(--space-s);
		flex: 1 1 14rem;
		min-width: 0;
	}

	.main > * {
		min-width: 0;
		max-width: 100%;
		overflow-wrap: anywhere;
	}

	.meta {
		flex-basis: 100%;
		font-size: var(--text-s);
	}

	.name {
		font-weight: var(--font-semibold);
	}

	.slug {
		font-family: var(--font-mono);
	}

	.badge {
		font-size: var(--text-s);
		padding: 0 var(--space-xs);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s);
	}

	.badge.bad {
		color: var(--red);
		border-color: var(--red);
	}

	.actions {
		display: inline-flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.actions :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
	}

	.warn {
		color: var(--ink);
	}

	input[type='text'] {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: inherit;
		box-sizing: border-box;
		width: 100%;
		min-height: 44px;
	}

	.limit {
		flex-basis: 100%;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xs);
	}

	.limit label {
		flex-basis: 100%;
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.limit input {
		flex: 0 1 8rem;
		min-width: 0;
	}

	.limit :global(.button) {
		min-height: 44px;
	}

	@media (max-width: 520px) {
		.row {
			flex-direction: column;
			align-items: stretch;
		}

		.main {
			flex: 0 0 auto;
		}
	}
</style>
