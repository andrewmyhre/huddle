<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import SchemaForm from '$lib/components/SchemaForm.svelte';
	import { fieldsOf, keepConfig, levelSchema } from '$lib/integrationSchema';
	import {
		integrationErrorText,
		listIntegrationKinds,
		listOrgIntegrations,
		removeOrgIntegration,
		setOrgIntegration,
		startGitHubInstall,
		githubManageUrl,
		GITHUB_INSTALL_MESSAGES,
		type IntegrationKind,
		type OrgIntegration,
		type SetIntegrationInput,
		optionLoader
	} from '$lib/api/integrations';

	/**
	 * An organization's integrations (IMM-2999, epic IMM-2989, ADR 0004): the
	 * kinds this server can install, each with the org-level JSON Schema an admin
	 * fills in (IMM-3025; a kind that does not list the org level has no fields and
	 * is only turned on or off), and the ones installed. For whoever holds OrganizationIntegrations (an Organization
	 * Admin or Owner); the page gates it, and a refusal from the API is shown as
	 * it comes.
	 *
	 * Secrets are write-only: the screen never receives one, only which secret
	 * fields have a stored value, and a secret input is always empty, saved or
	 * not. An empty secret input keeps the stored value. A field the server sets
	 * (a GitHub installation, a Slack team) is shown read-only: it is bound
	 * through the provider's own callback, never typed here.
	 *
	 * Until a concrete integration is compiled in, the list of kinds is empty and
	 * the screen says so.
	 */
	let { orgID, orgName }: { orgID: string; orgName: string } = $props();

	let loading = $state(true);
	// The storage class list for a form's x-options pickers: the admin route here; a text input when it fails.
	const loadOptions = $derived(optionLoader({}));
	let loadError: string | null = $state(null);
	let kinds = $state<IntegrationKind[]>([]);
	let installed = $state<OrgIntegration[]>([]);

	/** The kind being added or edited; one at a time. */
	let editing = $state<string | null>(null);
	let enabled = $state(true);

	let busy = $state(false);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let confirmRemove = $state<string | null>(null);

	const byKind = $derived(new Map(installed.map((i) => [i.kind, i])));
	const known = $derived(new Set(kinds.map((k) => k.kind)));
	// Installed once and no longer compiled in: it can only be removed.
	const orphans = $derived(installed.filter((i) => !known.has(i.kind)));
	const editingKind = $derived(kinds.find((k) => k.kind === editing) ?? null);

	async function load() {
		loading = true;
		loadError = null;
		try {
			[kinds, installed] = await Promise.all([listIntegrationKinds(undefined, orgID), listOrgIntegrations(undefined, orgID)]);
		} catch (e) {
			loadError = integrationErrorText(e, 'see');
		} finally {
			loading = false;
		}
	}

	onMount(() => {
		// The GitHub Setup URL sends the browser back with ?github=<code>.
		const url = new URL(window.location.href);
		const code = url.searchParams.get('github');
		if (code) {
			const m = GITHUB_INSTALL_MESSAGES[code] ?? { ok: false, text: 'GitHub could not be connected. Start again from here.' };
			if (m.ok) notice = m.text;
			else actionError = m.text;
			url.searchParams.delete('github');
			window.history.replaceState(window.history.state, '', url.pathname + url.search + url.hash);
		}
		load();
	});

	/** Sends the browser to the Huddle GitHub App's install page; GitHub brings it back to the server's Setup URL. */
	async function installOnGitHub() {
		busy = true;
		actionError = notice = null;
		try {
			window.location.assign(await startGitHubInstall(undefined, orgID));
		} catch (err) {
			actionError = integrationErrorText(err, 'install');
			busy = false;
		}
	}

	/** The github.com page that uninstalls the App, once an installation is bound. */
	function manageUrl(cur: OrgIntegration | undefined): string | null {
		const id = cur?.config?.installation_id;
		if (typeof id !== 'number') return null;
		const login = typeof cur?.config?.account_login === 'string' ? cur.config.account_login : '';
		const type = typeof cur?.config?.account_type === 'string' ? cur.config.account_type : undefined;
		return githubManageUrl(id, login, type);
	}

	function open(kind: IntegrationKind) {
		editing = kind.kind;
		enabled = byKind.get(kind.kind)?.enabled ?? true;
		actionError = notice = null;
	}

	function close() {
		editing = null;
	}

	const isSet = (cur: OrgIntegration | undefined, name: string) => !!cur?.secrets_set?.includes(name);

	function replace(next: OrgIntegration) {
		installed = [...installed.filter((i) => i.kind !== next.kind), next].sort((a, b) => a.kind.localeCompare(b.kind));
	}

	async function save(kind: IntegrationKind, form: SetIntegrationInput) {
		busy = true;
		actionError = notice = null;
		try {
			replace(await setOrgIntegration(undefined, orgID, kind.kind, { ...form, enabled }));
			notice = `${kind.name} saved.`;
			close();
		} catch (err) {
			actionError = integrationErrorText(err);
		} finally {
			busy = false;
		}
	}

	async function toggle(kind: IntegrationKind, cur: OrgIntegration, on: boolean) {
		busy = true;
		actionError = notice = null;
		try {
			// Everything the row holds public goes back as it is; no secret is sent, so every stored one is kept.
			replace(await setOrgIntegration(undefined, orgID, kind.kind, { enabled: on, config: keepConfig(orgFields(kind), cur.config) }));
		} catch (err) {
			actionError = integrationErrorText(err);
		} finally {
			busy = false;
		}
	}

	async function remove(kind: string, label: string) {
		busy = true;
		actionError = notice = null;
		try {
			await removeOrgIntegration(undefined, orgID, kind);
			installed = installed.filter((i) => i.kind !== kind);
			if (editing === kind) close();
			notice = `${label} removed.`;
			confirmRemove = null;
		} catch (err) {
			actionError = integrationErrorText(err, 'remove');
			confirmRemove = null;
		} finally {
			busy = false;
		}
	}

	const orgSchema = (k: IntegrationKind) => levelSchema(k.levels, 'org') ?? {};
	const orgFields = (k: IntegrationKind) => fieldsOf(orgSchema(k));
	/** An App-install kind (GitHub) is bound only by the provider's own callback, so it is "installed on the provider" once a server-set field has a value. */
	const needsOperator = (k: IntegrationKind) => !!k.global && !k.global.valid;
	const notBound = (k: IntegrationKind, cur: OrgIntegration | undefined) =>
		k.auth_model === 'app_install' &&
		!orgFields(k).some((f) => f.serverSet && cur?.config?.[f.name] !== undefined && cur?.config?.[f.name] !== null && cur?.config?.[f.name] !== '');
	const labelOf = (kind: string) => kinds.find((k) => k.kind === kind)?.name ?? kind;
</script>

<section class="integrations" aria-labelledby="integrations-heading">
	<h2 id="integrations-heading">Integrations</h2>
	<p class="lede">
		The services {orgName}'s agents and projects can connect to. An integration is installed once for the organization; each
		project then links the repositories or channels it uses. Keys and tokens are write-only: once saved they are never shown
		again, and leaving one empty keeps the stored one.
	</p>

	{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}

	{#if loading}
		<p role="status">Loading integrations…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else}
		{#if kinds.length === 0 && orphans.length === 0}
			<p class="empty">
				No integrations are available on this server yet. When one is added to Huddle it will be listed here for you to
				install; nothing is installed in {orgName} now.
			</p>
		{/if}

		<ul class="list" aria-label="Integrations">
			{#each kinds as kind (kind.kind)}
				{@const cur = byKind.get(kind.kind)}
				<li class="row" data-kind={kind.kind}>
					<div class="row-head">
						<strong class="name">{kind.name}</strong>
						{#if cur}
							<span class="chip" class:chip-off={!cur.enabled}>{cur.enabled ? 'Installed' : 'Installed, turned off'}</span>
						{:else}
							<span class="chip chip-off">Not installed</span>
						{/if}
					</div>
					{#if kind.description}<p class="description">{kind.description}</p>{/if}
					{#if needsOperator(kind)}
						<p class="meta" data-testid="needs-operator">
							Needs operator configuration: the server administrator must set up {kind.name} before it can be installed. See the documentation.
						</p>
					{:else if notBound(kind, cur)}
						<p class="meta" data-testid="not-installed-yet">
							Not installed yet. Installing {kind.name} on your account happens on {kind.name}'s own site: you are sent there and brought back here.
						</p>
						{#if kind.kind === 'github'}
							<button type="button" class="button primary" disabled={busy} onclick={installOnGitHub}>Install on {kind.name}</button>
						{/if}
					{:else if kind.kind === 'github' && manageUrl(cur)}
						<p class="meta" data-testid="github-installed">
							Installed on <strong>{cur?.config?.account_login}</strong>.
							<a href={manageUrl(cur)} rel="noreferrer noopener" target="_blank">Uninstall on GitHub</a>
						</p>
					{/if}
					{#if kind.docs_url}<p class="meta"><a href={kind.docs_url} rel="noreferrer noopener" target="_blank">Documentation</a></p>{/if}
					{#if cur}
						<ul class="meta fields" aria-label="{kind.name} settings">
							{#each orgFields(kind) as f (f.name)}
								<li>
									{f.label}:
									{#if f.secret}
										{#if isSet(cur, f.name)}<span class="set-mark">Set</span>{:else}<span class="unset-mark">Not set</span>{/if}
									{:else if cur.config?.[f.name] !== undefined && cur.config?.[f.name] !== null && cur.config?.[f.name] !== ''}
										<code>{typeof cur.config[f.name] === 'object' ? JSON.stringify(cur.config[f.name]) : String(cur.config[f.name])}</code>
									{:else}
										<span class="unset-mark">{f.serverSet ? 'Set by Huddle when connected' : 'Not set'}</span>
									{/if}
								</li>
							{/each}
						</ul>
					{/if}
					{#if kind.requires && kind.requires.length > 0}
						<p class="meta">Needs {kind.requires.map(labelOf).join(', ')} installed and turned on first.</p>
					{/if}
					{#if kind.managed_elsewhere}
						<p class="meta" data-testid="managed-elsewhere">
							{kind.name} is set up on the {kind.name} tab of {orgName}, not here. This list shows whether it is configured and turned on.
						</p>
					{:else}
					<div class="row-actions">
						{#if cur}
							<label class="check">
								<input type="checkbox" checked={cur.enabled} disabled={busy} onchange={(e) => toggle(kind, cur, e.currentTarget.checked)} />
								<span>Enabled<span class="sr-only"> {kind.name}</span></span>
							</label>
							<button type="button" class="button" disabled={busy} onclick={() => open(kind)}>Edit<span class="sr-only"> {kind.name}</span></button>
							<button type="button" class="button danger" disabled={busy} onclick={() => ((confirmRemove = kind.kind), (actionError = notice = null))}>
								Remove<span class="sr-only"> {kind.name}</span>
							</button>
						{:else}
							<button type="button" class="button primary" disabled={busy} onclick={() => open(kind)}>Add<span class="sr-only"> {kind.name}</span></button>
						{/if}
					</div>
					{/if}

					{#if editing === kind.kind}
						<SchemaForm
							schema={orgSchema(kind)}
							config={cur?.config ?? {}}
							secretsSet={cur?.secrets_set ?? []}
							idPrefix="int-{kind.kind}"
							label="{cur ? 'Edit' : 'Add'} {kind.name}"
							{busy}
							onsave={(form) => save(kind, form)}
							optionLoader={loadOptions}
							serverError={actionError}
							oncancel={close}
						>
							<label class="check"><input type="checkbox" bind:checked={enabled} /> <span>Agents and projects may use this integration</span></label>
						</SchemaForm>
					{/if}
				</li>
			{/each}
			{#each orphans as o (o.kind)}
				<li class="row" data-kind={o.kind}>
					<div class="row-head"><strong class="name">{o.kind}</strong><span class="chip chip-off">Not available on this server</span></div>
					<p class="meta">This integration is installed but this server no longer includes it. It can only be removed.</p>
					<div class="row-actions">
						<button type="button" class="button danger" disabled={busy} onclick={() => (confirmRemove = o.kind)}>Remove<span class="sr-only"> {o.kind}</span></button>
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	{#if confirmRemove}
		{@const kind = confirmRemove}
		<ConfirmDialog
			title="Remove {labelOf(kind)}?"
			confirmLabel="Remove"
			busyLabel="Removing…"
			{busy}
			oncancel={() => (confirmRemove = null)}
			onconfirm={() => remove(kind, labelOf(kind))}
		>
			<p>
				The integration and its stored keys are deleted, and every project's links to it are removed. A running session may keep
				what it started with.
			</p>
		</ConfirmDialog>
	{/if}
</section>

<style>
	.integrations {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.lede,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.notice {
		margin: 0;
		color: var(--tone-green, inherit);
	}

	.list,
	.fields {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.fields {
		gap: 0;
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

	.row-head,
	.row-actions {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.name,
	.description {
		overflow-wrap: anywhere;
		margin: 0;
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

	.chip-off,
	.unset-mark {
		color: var(--ink-dim);
	}

	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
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

	.integrations :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
</style>
