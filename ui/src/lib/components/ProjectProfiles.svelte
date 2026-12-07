<script lang="ts">
	import { onMount, tick } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import ResourceLimitsFields from './ResourceLimitsFields.svelte';
	import { limitsSummary, validateResourceLimits, type ResourceLimits } from '$lib/api/resourceLimits';
	import {
		profilesRegistry,
		profileErrorText,
		type Profile,
		type EffectiveProfile,
		type ProfileBody,
		type ProfileScope
	} from '$lib/api/profiles';
	import { ApiError, listProjectProviders, listOrganizationProviders, listInheritedProviders, listInstallProviders } from '$lib/api';

	/**
	 * Named sub-agent profiles at one tier (IMM-2894, epic IMM-2889): the
	 * install's, an organization's or a project's, in the structure of the Skills
	 * tab (ProjectSkills). A profile is a name plus the provider, model, tools and
	 * system prompt a sub-agent of that name runs with.
	 *
	 * Every member sees the list (ProjectProfiles: Read). The controls (add, edit,
	 * delete, and the per-project switch) show only with `canManage`; the API still
	 * decides, so a 403, a 409 (name taken) and a 422 (a model the tier may not use,
	 * a bad tool name) are shown as the server words them.
	 *
	 * The project's list is its effective set: its own profiles plus the ones it
	 * inherits from its organization and the install, each with its tier. A Project
	 * Manager can switch an inherited one off for this project (it is edited where
	 * it lives). A switched-off profile keeps its name.
	 *
	 * allowed_tools has three states and the form says so: "Launch default"
	 * (not sent, null), "These tools" (a list) and "No tools" (an empty list).
	 */
	let {
		projectID = '',
		scope = undefined,
		canManage = false
	}: {
		projectID?: string;
		// Which tier to edit; omitted, the project's own and what it inherits.
		scope?: ProfileScope;
		canManage?: boolean;
	} = $props();

	const sc: ProfileScope = $derived(scope ?? { tier: 'project', id: projectID });
	const tier = $derived(sc.tier);
	const reg = $derived(profilesRegistry(sc));

	const TIER_LABEL: Record<string, string> = { project: 'Project', organization: 'Organization', install: 'Install' };
	const MANAGED_AT: Record<string, string> = { organization: 'the organization’s Profiles tab', install: 'Settings' };

	type Row = Profile | EffectiveProfile;
	let profiles: Row[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);
	let confirm: Row | null = $state(null);

	// The provider and model choices the form offers, loaded when it first opens.
	type Choice = { id: string; name: string; tier: string; models: string[] };
	let choices: Choice[] = $state([]);
	let choicesLoaded = false;
	let choicesError: string | null = $state(null);

	type ToolsMode = 'default' | 'custom' | 'none';
	// null: the form is closed; id null: a new profile.
	let form: { id: string | null; deletedProvider: boolean } | null = $state(null);
	let name = $state('');
	let description = $state('');
	let providerID = $state('');
	let model = $state('');
	let toolsMode: ToolsMode = $state('default');
	let toolsText = $state('');
	let systemPrompt = $state('');
	let limits: ResourceLimits = $state({ memory_limit: '', memory_request: '', cpu_limit: '' });
	// The install's ceiling, read by the fields when this person may (IMM-3094).
	let limitsCeiling: ResourceLimits | null = $state(null);
	let formError: string | null = $state(null);
	let formEl: HTMLFormElement | undefined = $state();

	async function load() {
		loading = true;
		listError = null;
		try {
			profiles = tier === 'project' ? await reg.effective() : await reg.list();
		} catch (e) {
			profiles = [];
			listError =
				e instanceof ApiError && e.status === 403
					? `You do not have permission to see ${tier === 'project' ? 'this project’s' : tier === 'organization' ? 'this organization’s' : 'the installation’s'} profiles.`
					: 'Could not load the profiles. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	const isInherited = (p: Row) => tier === 'project' && p.tier !== 'project';
	const isOff = (p: Row) => 'switched_off' in p && p.switched_off;

	function clearMessages() {
		actionError = null;
		notice = null;
	}

	async function loadChoices() {
		if (choicesLoaded) return;
		choicesLoaded = true;
		choicesError = null;
		try {
			if (sc.tier === 'project') {
				const got = await listProjectProviders(undefined, sc.id);
				choices = got.providers.map((p) => ({ id: p.id, name: p.name, tier: p.tier, models: p.models }));
			} else if (sc.tier === 'organization') {
				const [own, inherited] = await Promise.all([listOrganizationProviders(undefined, sc.id), listInheritedProviders(undefined, sc.id)]);
				choices = [
					...own.map((p) => ({ id: p.id, name: p.name, tier: 'organization', models: p.allowed_models })),
					...inherited.map((p) => ({ id: p.id, name: p.name, tier: 'install', models: p.allowed_models }))
				];
			} else {
				const got = await listInstallProviders();
				choices = got.map((p) => ({ id: p.id, name: p.name, tier: 'install', models: p.allowed_models }));
			}
		} catch (e) {
			choicesLoaded = false;
			choicesError =
				e instanceof ApiError && e.status === 403
					? 'You cannot list the providers here, so the profile can only use the dispatching session’s own model.'
					: 'Could not load the providers. The profile can only use the dispatching session’s own model until they load.';
		}
	}

	const chosen = $derived(choices.find((c) => c.id === providerID) ?? null);
	// A provider the profile names but the picker no longer offers stays selectable, so an edit does not silently change it.
	const options = $derived(
		providerID !== '' && !chosen ? [...choices, { id: providerID, name: 'A provider no longer offered', tier: '', models: model ? [model] : [] }] : choices
	);
	const pickedModels = $derived(options.find((c) => c.id === providerID)?.models ?? []);

	function pickProvider(id: string) {
		providerID = id;
		const c = choices.find((x) => x.id === id);
		model = c && c.models.length > 0 ? (c.models.includes(model) ? model : c.models[0]) : '';
	}

	async function open(p: Row | null) {
		clearMessages();
		formError = null;
		name = p?.name ?? '';
		description = p?.description ?? '';
		providerID = p?.provider_id ?? '';
		model = p?.provider_id ? (p.model ?? '') : '';
		systemPrompt = p?.system_prompt ?? '';
		limits = { memory_limit: p?.memory_limit ?? '', memory_request: p?.memory_request ?? '', cpu_limit: p?.cpu_limit ?? '' };
		const tools = p?.allowed_tools ?? null;
		toolsMode = tools === null ? 'default' : tools.length === 0 ? 'none' : 'custom';
		toolsText = (tools ?? []).join('\n');
		form = { id: p?.id ?? null, deletedProvider: !!p && p.provider_id === null && p.model !== null };
		void loadChoices();
		await tick();
		formEl?.scrollIntoView?.({ block: 'nearest' });
	}

	function parseTools(text: string): string[] {
		return text
			.split(/[\n,]/)
			.map((t) => t.trim())
			.filter((t) => t !== '');
	}

	function body(): ProfileBody | string {
		const b: ProfileBody = { name: name.trim(), description: description.trim(), system_prompt: systemPrompt };
		if (providerID !== '') {
			if (model.trim() === '') return 'Choose a model for that provider, or choose the dispatching session’s own.';
			b.provider_id = providerID;
			b.model = model.trim();
		}
		if (toolsMode === 'none') b.allowed_tools = [];
		else if (toolsMode === 'custom') {
			const tools = parseTools(toolsText);
			if (tools.length === 0) return 'List at least one tool, or choose No tools or Launch default.';
			b.allowed_tools = tools;
		}
		const problem = validateResourceLimits(limits, limitsCeiling);
		if (problem) return problem;
		if (limits.memory_limit.trim() !== '') b.memory_limit = limits.memory_limit.trim();
		if (limits.memory_request.trim() !== '') b.memory_request = limits.memory_request.trim();
		if (limits.cpu_limit.trim() !== '') b.cpu_limit = limits.cpu_limit.trim();
		return b;
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!form) return;
		clearMessages();
		formError = null;
		if (name.trim() === '') {
			formError = 'Give the profile a name.';
			return;
		}
		const b = body();
		if (typeof b === 'string') {
			formError = b;
			return;
		}
		const id = form.id;
		busy = true;
		try {
			const saved = id === null ? await reg.create(b) : await reg.replace(id, b);
			form = null;
			notice = id === null ? `${saved.name} added.` : `${saved.name} saved.`;
			await load();
		} catch (e) {
			formError = profileErrorText(e, tier, id === null ? 'add' : 'change');
			if (e instanceof ApiError && e.status === 404) {
				form = null;
				await load();
			}
		} finally {
			busy = false;
		}
	}

	async function remove(p: Row) {
		busy = true;
		clearMessages();
		try {
			await reg.remove(p.id);
			confirm = null;
			if (form?.id === p.id) form = null;
			notice = `${p.name} deleted.`;
			await load();
		} catch (e) {
			confirm = null;
			actionError = profileErrorText(e, tier, 'delete');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	async function useInProject(p: Row, use: boolean) {
		busy = true;
		clearMessages();
		try {
			const next = await reg.setUse(p.id, use);
			profiles = profiles.map((x) => (x.id === next.id ? next : x));
		} catch (e) {
			actionError = profileErrorText(e, tier, 'change');
			// The checkbox moved before the answer; the list says what is stored.
			await load();
		} finally {
			busy = false;
		}
	}

	const providerName = (p: Row) => (p.provider_id ? (choices.find((c) => c.id === p.provider_id)?.name ?? null) : null);
	function modelText(p: Row): string {
		if (p.provider_id === null && p.model !== null) return `Model ${p.model}: its provider was deleted, so edit the profile to choose another.`;
		if (p.provider_id === null || p.model === null) return 'Model: the dispatching session’s own';
		const prov = providerName(p);
		return prov ? `Model: ${p.model} on ${prov}` : `Model: ${p.model}`;
	}
	function toolsSummary(p: Row): string {
		if (p.allowed_tools === null) return 'Tools: launch default';
		if (p.allowed_tools.length === 0) return 'Tools: none';
		return `Tools: ${p.allowed_tools.join(', ')}`;
	}
</script>

<section class="profiles" aria-labelledby="profiles-heading">
	<h2 id="profiles-heading">Profiles</h2>
	{#if tier === 'project'}
		<p class="lede">
			A profile names a sub-agent role, such as coder or reviewer, and sets the model, tools and system prompt it runs with. A skill
			asks for a sub-agent by that name. Profiles marked Organization or Install are inherited: they are managed in
			{MANAGED_AT.organization} and {MANAGED_AT.install}, and here you can only turn one off for this project. A profile of the same
			name in this project takes the place of an inherited one.
		</p>
	{:else if tier === 'organization'}
		<p class="lede">
			Profiles added here are inherited by every project of this organization. A project’s own profile of the same name takes its
			place in that project.
		</p>
	{:else}
		<p class="lede">
			Profiles added here are inherited by every project of every organization on this installation. An organization’s or a
			project’s own profile of the same name takes its place there.
		</p>
	{/if}

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading profiles…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if profiles.length === 0}
		<p class="empty">No profiles yet.</p>
	{:else}
		<ul class="list" aria-label="Profiles">
			{#each profiles as p (p.id)}
				{@const inherited = isInherited(p)}
				{@const off = isOff(p)}
				<li class="row" class:dim={off} data-tier={p.tier}>
					<div class="row-head">
						<code class="name">{p.name}</code>
						{#if tier === 'project'}
							<span class="chip chip-tier" data-tier={p.tier}>{TIER_LABEL[p.tier] ?? p.tier}</span>
						{/if}
						{#if off}<span class="chip chip-off">Off in this project</span>{/if}
					</div>
					{#if p.description}<p class="description">{p.description}</p>{/if}
					<p class="meta">{modelText(p)}</p>
					<p class="meta">{toolsSummary(p)}</p>
					<p class="meta">{p.system_prompt === '' ? 'No system prompt' : 'Has a system prompt'}</p>
					{#if limitsSummary(p)}<p class="meta">Limits: {limitsSummary(p)}</p>{/if}
					{#if inherited}
						<p class="meta">Inherited from the {p.tier}. Manage it in {MANAGED_AT[p.tier] ?? 'its own tier'}.</p>
					{/if}
					<div class="row-actions">
						{#if inherited}
							{#if canManage}
								<label class="check">
									<input type="checkbox" checked={!off} disabled={busy} onchange={(e) => useInProject(p, e.currentTarget.checked)} />
									<span>Use in this project<span class="sr-only"> {p.name}</span></span>
								</label>
							{/if}
						{:else if canManage}
							<button type="button" class="button" disabled={busy} onclick={() => open(p)}>
								Edit<span class="sr-only"> {p.name}</span>
							</button>
							<button type="button" class="button danger" disabled={busy} onclick={() => ((confirm = p), clearMessages())}>
								Delete<span class="sr-only"> {p.name}</span>
							</button>
						{/if}
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	{#if confirm}
		<!-- A fixed dialog over the page, so it is on screen wherever the button that opened it sits (IMM-2803). -->
		<ConfirmDialog
			title="Delete {confirm.name}?"
			confirmLabel="Delete"
			busyLabel="Deleting…"
			{busy}
			oncancel={() => (confirm = null)}
			onconfirm={() => confirm && remove(confirm)}
		>
			<p>The profile is removed. A skill that asks for a sub-agent by this name will no longer find it here.</p>
		</ConfirmDialog>
	{/if}

	{#if canManage}
		{#if form === null}
			<div class="form-actions">
				<button type="button" class="button primary" disabled={busy} onclick={() => open(null)}>Add a profile</button>
			</div>
		{:else}
			<form class="set" bind:this={formEl} onsubmit={save} aria-label={form.id === null ? 'Add a profile' : 'Edit a profile'} novalidate>
				<h3>{form.id === null ? 'Add a profile' : `Edit ${name}`}</h3>

				<div class="field">
					<label for="profile-name">Name</label>
					<input id="profile-name" type="text" bind:value={name} disabled={busy} maxlength="64" autocomplete="off" spellcheck="false" aria-describedby="profile-name-note" />
					<p class="field-note" id="profile-name-note">1 to 64 lowercase letters, digits and single hyphens. A skill asks for the sub-agent by this name.</p>
				</div>

				<div class="field">
					<label for="profile-description">Description</label>
					<input id="profile-description" type="text" bind:value={description} disabled={busy} maxlength="1024" />
				</div>

				<div class="field">
					<label for="profile-provider">Provider</label>
					<select id="profile-provider" value={providerID} disabled={busy} onchange={(e) => pickProvider(e.currentTarget.value)}>
						<option value="">The dispatching session’s own</option>
						{#each options as c (c.id)}
							<option value={c.id}>{c.name}{c.tier ? ` (${c.tier})` : ''}</option>
						{/each}
					</select>
					{#if choicesError}<p class="field-error" role="alert">{choicesError}</p>{/if}
					{#if form.deletedProvider}
						<p class="field-note">This profile’s provider was deleted. Choose one, or save to use the session’s own model.</p>
					{/if}
				</div>

				{#if providerID !== ''}
					<div class="field">
						<label for="profile-model">Model</label>
						{#if pickedModels.length > 0}
							<select id="profile-model" value={model} disabled={busy} onchange={(e) => (model = e.currentTarget.value)}>
								{#each pickedModels as m (m)}
									<option value={m}>{m}</option>
								{/each}
							</select>
						{:else}
							<input id="profile-model" type="text" bind:value={model} disabled={busy} autocomplete="off" spellcheck="false" aria-describedby="profile-model-note" />
							<p class="field-note" id="profile-model-note">This provider allows any model: type the model id.</p>
						{/if}
					</div>
				{/if}

				<fieldset class="field">
					<legend>Allowed tools</legend>
					<label class="check">
						<input type="radio" name="profile-tools" value="default" bind:group={toolsMode} disabled={busy} />
						<span>Launch default</span>
					</label>
					<label class="check">
						<input type="radio" name="profile-tools" value="custom" bind:group={toolsMode} disabled={busy} />
						<span>Only these tools</span>
					</label>
					<label class="check">
						<input type="radio" name="profile-tools" value="none" bind:group={toolsMode} disabled={busy} />
						<span>No tools</span>
					</label>
					{#if toolsMode === 'custom'}
						<label class="sub-label" for="profile-tools-list">Tools, one per line</label>
						<textarea id="profile-tools-list" rows="4" bind:value={toolsText} disabled={busy} spellcheck="false" aria-describedby="profile-tools-note"></textarea>
						<p class="field-note" id="profile-tools-note">A built-in tool by its own name (Read, Grep) or an exact MCP tool, mcp__server__tool.</p>
					{:else}
						<p class="field-note">
							{toolsMode === 'default'
								? 'The sub-agent gets the tools a launch gives it by default.'
								: 'The sub-agent gets no tools at all: it can only answer.'}
						</p>
					{/if}
				</fieldset>

				<div class="field">
					<label for="profile-prompt">System prompt</label>
					<textarea id="profile-prompt" rows="8" bind:value={systemPrompt} disabled={busy}></textarea>
				</div>

				<ResourceLimitsFields idPrefix="profile" bind:value={limits} disabled={busy} inheritsFrom="the image" bind:ceiling={limitsCeiling} />

				{#if formError}<p class="field-error" role="alert">{formError}</p>{/if}
				<div class="form-actions">
					<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : form.id === null ? 'Add profile' : 'Save profile'}</button>
					<button type="button" class="button" disabled={busy} onclick={() => ((form = null), (formError = null))}>Cancel</button>
				</div>
			</form>
		{/if}
	{/if}
</section>

<style>
	.profiles {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	.lede,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.error,
	.field-error {
		margin: 0;
		color: var(--tone-red);
	}

	.field-error {
		font-size: 0.85rem;
	}

	.notice {
		margin: 0;
		color: var(--tone-green, inherit);
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.row {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-xs);
	}

	.row.dim .name {
		opacity: 0.7;
	}

	.row-head {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.row-actions,
	.form-actions {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}

	.name {
		overflow-wrap: anywhere;
	}

	.description {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.chip {
		display: inline-flex;
		align-items: center;
		padding: 0.1rem 0.5rem;
		border: 1px solid currentColor;
		border-radius: 999px;
		font-size: 0.85rem;
		white-space: nowrap;
	}

	.chip-tier {
		background: var(--surface-2, transparent);
		border: 1px solid var(--border, currentColor);
	}

	.chip-off {
		color: var(--ink-dim);
	}

	.meta,
	.field-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.set {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.set h3 {
		margin: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}

	.field label:not(.check),
	.field legend {
		font-weight: var(--font-semibold);
		padding: 0;
	}

	.field .sub-label {
		font-weight: normal;
	}

	.field input[type='text'],
	.field select,
	.field textarea {
		font: inherit;
		min-height: 44px;
		max-width: 40rem;
		width: 100%;
		box-sizing: border-box;
	}

	.field textarea {
		resize: vertical;
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}

	.profiles :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
