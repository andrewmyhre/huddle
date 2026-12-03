<script lang="ts">
	import { tick } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		listOrganizationProviders,
		listInheritedProviders,
		createOrganizationProvider,
		patchOrganizationProvider,
		deleteOrganizationProvider,
		listOrganizationProviderModels,
		detectOrganizationProviderCapabilities,
		providerAccess,
		problemText,
		PROVIDER_KIND_LABELS,
		ApiError,
		type Me,
		type Organization,
		type Provider,
		type InheritedProvider,
		type ModelCapability,
		type CreateProviderInput,
		type PatchProviderInput
	} from '$lib/api';
	import { getOrgContext } from '$lib/components/orgContext';
	import ProviderForm from '$lib/components/ProviderForm.svelte';
	import OrgProviderDefault from '$lib/components/OrgProviderDefault.svelte';

	/**
	 * An organization's model providers (IMM-2243): list, add, edit and remove
	 * them through /api/v1/orgs/{org}/providers. Whoever holds Providers: Read
	 * there sees the list; the controls to change it show for Providers:
	 * Create, Patch and Delete (a Provider Manager or an Owner). /me only
	 * decides what to show: the API decides, and a 403 is shown as it comes.
	 */

	type Load =
		| { kind: 'loading' }
		| { kind: 'forbidden'; org: Organization }
		| { kind: 'error'; org: Organization; message: string }
		| { kind: 'ready'; org: Organization; canWrite: boolean };

	const ctx = getOrgContext();
	let phase: Load = $state({ kind: 'loading' });

	// What is on screen right now.
	let view: 'list' | 'add' | 'edit' = $state('list');
	let editing: Provider | null = $state(null);
	let toDelete: Provider | null = $state(null);
	let headingEl: HTMLElement | undefined = $state();

	let providers: Provider[] = $state([]);
	// The install's providers this organization inherits (IMM-2731). A failed read leaves the list empty and says so: the organization's own providers still work.
	let inherited: InheritedProvider[] = $state([]);
	let inheritedError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let actionErrorEl: HTMLElement | undefined = $state();
	let busy = $state(false);
	// The models the provider being edited lists, offered as suggestions for
	// allowed_models. Fetched in startEdit; empty in add mode and the list.
	let availableModels: string[] = $state([]);
	// What each of those takes as input (IMM-2718), detected from the provider.
	let capabilities: ModelCapability[] = $state([]);
	// A non-blocking note when that fetch fails; the edit still works.
	let modelsError: string | null = $state(null);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 409) return 'A provider with that name already exists in this organization.';
			if (e.status === 403) return text ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			return text || e.message;
		}
		return 'Something went wrong. Please try again.';
	}

	/** Show an error and move focus to it, so a screen reader and a scrolled phone view both land on it. */
	async function fail(e: unknown) {
		actionError = describe(e);
		await tick();
		actionErrorEl?.focus();
	}

	async function loadProviders(org: Organization) {
		providers = await listOrganizationProviders(undefined, org.id);
	}

	async function loadInherited(org: Organization) {
		try {
			inherited = await listInheritedProviders(undefined, org.id);
			inheritedError = null;
		} catch (e) {
			inherited = [];
			const text = e instanceof ApiError ? problemText(e.problem) : '';
			inheritedError = text ? `Could not load the install providers this organization inherits: ${text}` : 'Could not load the install providers this organization inherits.';
		}
	}

	async function load(org: Organization, me: Me | null) {
		phase = { kind: 'loading' };
		view = 'list';
		editing = null;
		const access = providerAccess(me);
		if (!access.canRead(org.id)) {
			phase = { kind: 'forbidden', org };
			return;
		}
		try {
			await loadProviders(org);
		} catch (e) {
			// 403 is a real, user-facing state (a stale /me, or a revoked role), not a crash.
			phase =
				e instanceof ApiError && e.status === 403
					? { kind: 'forbidden', org }
					: { kind: 'error', org, message: 'Could not load providers. Please try again.' };
			return;
		}
		await loadInherited(org);
		phase = { kind: 'ready', org, canWrite: access.canWrite(org.id) };
	}

	// The organization and the caller come from the layout, loaded once for all tabs.
	$effect(() => {
		load(ctx.org, ctx.me);
	});

	function startAdd() {
		view = 'add';
		editing = null;
		actionError = null;
		availableModels = [];
		capabilities = [];
		modelsError = null;
	}

	async function detectCapabilities(org: Organization, p: Provider): Promise<ModelCapability[]> {
		try {
			return await detectOrganizationProviderCapabilities(undefined, org.id, p.id);
		} catch {
			return [];
		}
	}

	async function startEdit(org: Organization, p: Provider) {
		view = 'edit';
		editing = p;
		actionError = null;
		// Suggestion-only: a failure (e.g. the upstream is down) degrades to
		// free-text entry rather than blocking the edit. A slow answer for
		// this provider must not land after the user has moved on, so check
		// it is still the one being edited.
		availableModels = [];
		capabilities = [];
		modelsError = null;
		try {
			const models = await listOrganizationProviderModels(undefined, org.id, p.id);
			if (view === 'edit' && editing?.id === p.id) availableModels = models;
			// Asked after the list, and only a note on failure: the provider may be up for listing and not say.
			const caps = await detectCapabilities(org, p);
			if (view === 'edit' && editing?.id === p.id) capabilities = caps;
		} catch {
			if (view === 'edit' && editing?.id === p.id) {
				modelsError = "Could not load this provider's models; you can still type model ids.";
			}
		}
	}

	function backToList() {
		view = 'list';
		editing = null;
		actionError = null;
	}

	/** Handle a form submit from either mode, then return to the list. */
	async function submit(org: Organization, payload: CreateProviderInput | PatchProviderInput) {
		busy = true;
		actionError = null;
		try {
			if (view === 'edit' && editing) {
				await patchOrganizationProvider(undefined, org.id, editing.id, payload as PatchProviderInput);
			} else {
				await createOrganizationProvider(undefined, org.id, payload as CreateProviderInput);
			}
			await loadProviders(org);
			backToList();
		} catch (e) {
			await fail(e);
		} finally {
			busy = false;
		}
	}

	async function confirmRemove(org: Organization) {
		if (busy) return;
		const target = toDelete;
		if (!target) return;
		busy = true;
		actionError = null;
		try {
			await deleteOrganizationProvider(undefined, org.id, target.id);
			toDelete = null;
			await loadProviders(org);
			// The deleted row held focus; park it on the heading instead of the body.
			await tick();
			if (!document.activeElement || document.activeElement === document.body) headingEl?.focus();
		} catch (e) {
			toDelete = null;
			await fail(e);
		} finally {
			busy = false;
		}
	}
</script>

{#if phase.kind === 'loading'}
	<p role="status">Loading providers…</p>
{:else if phase.kind === 'forbidden'}
	<div class="stack">
		<header>
			<h2>Model providers</h2>
		</header>
		<p class="error" role="alert">You do not have permission to view providers in this organization.</p>
	</div>
{:else if phase.kind === 'error'}
	<p class="error" role="alert">{phase.message}</p>
{:else}
	{@const org = phase.org}
	{@const canWrite = phase.canWrite}
	<div class="stack">
		<header>
			<h2 tabindex="-1" bind:this={headingEl}>Model providers</h2>
			<p class="lede">
				{canWrite
					? `Add, edit and remove the LLM providers ${org.name} uses. Its projects can use only these.`
					: `The LLM providers ${org.name} uses. Its projects can use only these.`}
			</p>
		</header>

		{#if view === 'list'}
			{#if actionError}
				<p class="error" role="alert" tabindex="-1" bind:this={actionErrorEl}>{actionError}</p>
			{/if}
			{#if canWrite}
				<div class="list-head">
					<button type="button" class="button primary" onclick={startAdd}>Add provider</button>
				</div>
			{/if}
			{#if providers.length === 0}
				<p class="empty">{canWrite ? 'No providers yet. Add one to get started.' : 'No providers yet.'}</p>
			{:else}
				<ul class="providers" aria-label="Providers in {org.name}">
					{#each providers as p (p.id)}
						<li class="provider">
							<div class="provider-main">
								<span class="provider-name">{p.name}</span>
								<span class="provider-kind">{PROVIDER_KIND_LABELS[p.kind]} · Organization</span>
								<span class="provider-baseurl">{p.base_url}</span>
								<span class="provider-cred">{p.credential_set ? 'Credential set' : 'No credential'}</span>
								<span class="provider-cred">{p.concurrency_limit != null ? `Limit ${p.concurrency_limit}` : 'No limit'}</span>
								{#if p.run_cap_seconds != null}<span class="provider-cred">Run cap {Math.round(p.run_cap_seconds / 60)} min</span>{/if}
							</div>
							{#if canWrite}
								<div class="provider-actions">
									<button type="button" class="button" onclick={() => startEdit(org, p)} aria-label="Edit {p.name}">Edit</button>
									<button type="button" class="button danger" onclick={() => (toDelete = p)} aria-label="Delete {p.name}">Delete</button>
								</div>
							{/if}
						</li>
					{/each}
				</ul>
			{/if}
			<section class="inherited" aria-labelledby="inherited-heading">
				<h3 id="inherited-heading">Inherited from the install</h3>
				<p class="lede">The Admin registered these for everyone. {org.name}'s projects can use them, and you can choose one as the organization default below. You cannot change them here.</p>
				{#if inheritedError}
					<p class="error" role="alert">{inheritedError}</p>
				{:else if inherited.length === 0}
					<p class="empty">The install has no shared providers.</p>
				{:else}
					<ul class="providers" aria-label="Install providers inherited by {org.name}">
						{#each inherited as p (p.id)}
							<li class="provider">
								<div class="provider-main">
									<span class="provider-name">{p.name}</span>
									<span class="provider-kind">Install</span>
									<span class="provider-cred">{p.allowed_models.length > 0 ? `Models: ${p.allowed_models.join(', ')}` : 'Any model it offers'}</span>
									<span class="provider-cred">{p.concurrency_limit != null ? `Limit ${p.concurrency_limit}` : 'No limit'}</span>
									{#if p.run_cap_seconds != null}<span class="provider-cred">Run cap {Math.round(p.run_cap_seconds / 60)} min</span>{/if}
								</div>
							</li>
						{/each}
					</ul>
				{/if}
			</section>
			{#key `${providers.length}:${inherited.length}`}
				<OrgProviderDefault orgID={org.id} own={providers} {inherited} {canWrite} />
			{/key}
		{:else}
			<h2>{view === 'add' ? 'Add a provider' : `Edit ${editing?.name ?? 'provider'}`}</h2>
			{#if actionError}
				<p class="error" role="alert" tabindex="-1" bind:this={actionErrorEl}>{actionError}</p>
			{/if}
			{#if modelsError}
				<p class="models-note" role="status">{modelsError}</p>
			{/if}
			{#key editing?.id ?? 'new'}
				<ProviderForm
					mode={view === 'add' ? 'add' : 'edit'}
					existing={editing ?? undefined}
					availableModels={availableModels}
					capabilities={capabilities}
					busy={busy}
					onSubmit={(payload) => submit(org, payload)}
				/>
			{/key}
			<button type="button" class="button" onclick={backToList} disabled={busy}>Back to providers</button>
		{/if}

		{#if toDelete}
			<ConfirmDialog
				title="Remove “{toDelete.name}”?"
				confirmLabel="Remove"
				busyLabel="Removing…"
				{busy}
				restoreFocus={() => headingEl}
				oncancel={() => (toDelete = null)}
				onconfirm={() => confirmRemove(org)}
			>
				<p>
					{org.name} will stop using this provider, and every project that lists it loses it. Its credential is deleted and cannot be recovered.
				</p>
			</ConfirmDialog>
		{/if}
	</div>
{/if}

<style>
	.stack {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-xl);
	}

	.list-head {
		display: flex;
		justify-content: flex-end;
	}

	.lede {
		margin: var(--space-xs) 0 0;
		color: var(--ink-dim);
	}

	.empty {
		color: var(--ink-dim);
	}

	.inherited {
		display: grid;
		gap: var(--space-s);
	}

	.inherited h3 {
		margin: 0;
	}

	.models-note {
		color: var(--ink-dim);
		font-size: 0.9em;
	}
	.error {
		color: var(--red);
	}

	.providers {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-xs);
		max-width: 44rem;
	}

	.provider {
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

	.provider-main {
		flex: 1 1 14rem;
		display: grid;
		grid-template-columns: minmax(0, max-content) minmax(0, 1fr);
		gap: 0 var(--space-s);
		min-width: 0;
	}

	.provider-name {
		font-weight: var(--font-semibold);
	}

	.provider-kind {
		color: var(--ink-dim);
	}

	.provider-name,
	.provider-baseurl,
	.provider-cred {
		overflow-wrap: anywhere;
	}

	.provider-baseurl,
	.provider-cred {
		grid-column: 1 / -1;
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.provider-actions {
		display: inline-flex;
		gap: var(--space-xs);
		flex-shrink: 0;
	}
</style>
