<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import SchemaForm from '$lib/components/SchemaForm.svelte';
	import {
		GITHUB_MANIFEST_MESSAGES,
		integrationErrorText,
		listInstallIntegrations,
		postForm,
		removeInstallIntegration,
		setInstallIntegration,
		startGitHubManifest,
		type InstallIntegration,
		type SetInstallIntegrationInput,
		optionLoader
	} from '$lib/api/integrations';
	import { fieldsOf } from '$lib/integrationSchema';

	/**
	 * The install tier of an integration's config (IMM-3040, epic IMM-2989): the global Admin sets each kind's
	 * deployment-wide values here instead of in the environment and the cluster's secrets. A save takes effect at
	 * once, with no restart. The stored value wins (IMM-3150): the deployment's environment only seeds the first
	 * value, and the page says when the deployment also supplies a different one that is ignored. Secrets are write-only: the screen never receives one, only which have a stored value, and an
	 * empty secret input keeps the stored value.
	 *
	 * For GitHub, "Create GitHub App" posts a manifest built from this deployment's own address to GitHub, which
	 * asks for one confirmation and sends the browser back; the server then stores the App's id, keys and secrets.
	 * Nothing is typed or copied by hand.
	 */
	let loading = $state(true);
	// The storage class list for a form's x-options pickers: the admin route here; a text input when it fails.
	const loadOptions = $derived(optionLoader({}));
	let loadError: string | null = $state(null);
	let kinds = $state<InstallIntegration[]>([]);
	let editing = $state<string | null>(null);
	let busy = $state(false);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let confirmRemove = $state<string | null>(null);
	/** Set while the Admin is asked to confirm replacing the stored GitHub App. */
	let confirmReplace = $state<InstallIntegration | null>(null);
	/** The GitHub organization that should own a new App; empty for the Admin's own account. */
	let appOwner = $state('');

	const labelOf = (kind: string) => kinds.find((k) => k.kind === kind)?.name ?? kind;

	async function load() {
		loading = true;
		loadError = null;
		try {
			kinds = await listInstallIntegrations();
		} catch (e) {
			loadError = integrationErrorText(e, 'see');
		} finally {
			loading = false;
		}
	}

	onMount(() => {
		// The manifest callback sends the browser back with ?github=<code>.
		const url = new URL(window.location.href);
		const code = url.searchParams.get('github');
		if (code) {
			const m = GITHUB_MANIFEST_MESSAGES[code] ?? { ok: false, text: 'GitHub could not be set up. Start again from here.' };
			if (m.ok) notice = m.text;
			else actionError = m.text;
			url.searchParams.delete('github');
			window.history.replaceState(window.history.state, '', url.pathname + url.search + url.hash);
		}
		load();
	});

	function replace(next: InstallIntegration) {
		kinds = kinds.map((k) => (k.kind === next.kind ? next : k));
	}

	async function save(kind: InstallIntegration, form: SetInstallIntegrationInput) {
		busy = true;
		actionError = notice = null;
		try {
			replace(await setInstallIntegration(undefined, kind.kind, form));
			notice = `${kind.name} saved. It is in use now.`;
			editing = null;
		} catch (err) {
			actionError = integrationErrorText(err);
		} finally {
			busy = false;
		}
	}

	async function remove(kind: string) {
		busy = true;
		actionError = notice = null;
		try {
			replace(await removeInstallIntegration(undefined, kind));
			notice = `${labelOf(kind)} removed.`;
			if (editing === kind) editing = null;
		} catch (err) {
			actionError = integrationErrorText(err, 'remove');
		} finally {
			confirmRemove = null;
			busy = false;
		}
	}

	/** Asks the server for the manifest form, then posts it to GitHub as the page navigation GitHub's flow needs. */
	async function createGitHubApp(replace = false) {
		busy = true;
		actionError = notice = null;
		confirmReplace = null;
		try {
			const body: { organization?: string; replace?: boolean } = appOwner.trim() ? { organization: appOwner.trim() } : {};
			if (replace) body.replace = true;
			const form = await startGitHubManifest(undefined, body);
			postForm(document, form.url, form.fields);
		} catch (err) {
			actionError = integrationErrorText(err, 'create the GitHub App for');
			busy = false;
		}
	}

	/** "slug (id N)" of the App a stored GitHub config names. */
	const appName = (k: InstallIntegration) => `${shown(k.config?.app_slug ?? '')} (id ${shown(k.config?.app_id ?? '')})`;

	const STATE_LABEL: Record<string, string> = {
		not_configured: 'Not configured',
		configured: 'Configured',
		invalid: 'Invalid'
	};

	const isSet = (k: InstallIntegration, name: string) => !!k.secrets_set?.includes(name);
	const shown = (v: unknown) => (typeof v === 'object' ? JSON.stringify(v) : String(v));
</script>

<section class="integrations" aria-labelledby="install-integrations-heading">
	<h2 id="install-integrations-heading">Integrations</h2>
	<p class="lede">
		The deployment-wide settings each integration needs, such as the GitHub App's keys. Set them here and they apply at
		once. Keys and secrets are write-only: once saved they are never shown again, and leaving one empty keeps the stored
		one. The deployment's environment only supplies the first value; after that what is stored here is used.
	</p>

	{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}

	{#if loading}
		<p role="status">Loading integrations…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else if kinds.length === 0}
		<p class="empty">No integration on this server needs install-level settings.</p>
	{:else}
		<ul class="list" aria-label="Integrations">
			{#each kinds as kind (kind.kind)}
				<li class="row" data-kind={kind.kind}>
					<div class="row-head">
						<strong class="name">{kind.name}</strong>
						<span class="chip" class:chip-off={kind.status.state === 'not_configured'} class:chip-bad={kind.status.state === 'invalid'} data-testid="state-{kind.kind}">
							{STATE_LABEL[kind.status.state] ?? kind.status.state}
						</span>
					</div>
					{#if kind.description}<p class="description">{kind.description}</p>{/if}
					{#if kind.status.state === 'invalid'}
						<p class="error" role="alert" data-testid="reason-{kind.kind}">
							{kind.status.source === 'seed' ? "The settings the deployment supplied were refused" : 'The stored settings were refused'}: {kind.status.reason ||
								'they do not match what this integration needs.'}
						</p>
					{/if}
					{#if kind.status.source === 'seed' && kind.status.state !== 'not_configured'}
						<p class="meta" data-testid="seed-{kind.kind}">Set from the deployment's environment at first start. Edit it here to change it.</p>
					{/if}
					{#if kind.status.env_ignored}
						<p class="meta" data-testid="env-ignored-{kind.kind}">
							The deployment also supplies a value for this and it is not used. Removing the stored settings returns to the deployment's.
						</p>
					{/if}
					<ul class="meta fields" aria-label="{kind.name} settings">
							{#each fieldsOf(kind.schema) as f (f.name)}
								<li>
									{f.label}:
									{#if f.secret}
										{#if isSet(kind, f.name)}<span class="set-mark">Set</span>{:else}<span class="unset-mark">Not set</span>{/if}
									{:else if kind.config?.[f.name] !== undefined && kind.config?.[f.name] !== null && kind.config?.[f.name] !== ''}
										<code>{shown(kind.config[f.name])}</code>
									{:else}
										<span class="unset-mark">Not set</span>
									{/if}
								</li>
							{/each}
						</ul>
					{#if kind.docs_url}<p class="meta"><a href={kind.docs_url} rel="noreferrer noopener" target="_blank">Documentation</a></p>{/if}

					{#if kind.can_create_app}
							<div class="create-app">
								<label for="gh-app-owner">GitHub organization that should own the App (optional)</label>
								<input id="gh-app-owner" type="text" autocomplete="off" maxlength="39" placeholder="Your own account" bind:value={appOwner} />
								<p class="meta">
									Opens GitHub with the App already filled in from this deployment's address. Confirm there and you are brought
									back with everything stored.{kind.status.state === 'configured' ? ' This replaces the current App.' : ''}
								</p>
								<button type="button" class="button primary" disabled={busy} onclick={() => (kind.status.state === 'configured' ? (confirmReplace = kind) : createGitHubApp())}>Create GitHub App</button>
							</div>
						{/if}
						<div class="row-actions">
							<button type="button" class="button" disabled={busy} onclick={() => ((editing = kind.kind), (actionError = notice = null))}>
								{kind.status.state === 'not_configured' ? 'Set up' : 'Edit'}<span class="sr-only"> {kind.name}</span>
							</button>
							{#if kind.status.state !== 'not_configured' && kind.updated_at}
								<button type="button" class="button danger" disabled={busy} onclick={() => ((confirmRemove = kind.kind), (actionError = notice = null))}>
									Remove<span class="sr-only"> {kind.name}</span>
								</button>
							{/if}
						</div>
						{#if editing === kind.kind}
							<SchemaForm
								schema={kind.schema}
								config={kind.config ?? {}}
								secretsSet={kind.secrets_set ?? []}
								idPrefix="install-{kind.kind}"
								label="Edit {kind.name}"
								{busy}
								onsave={(form) => save(kind, form)}
								optionLoader={loadOptions}
								serverError={actionError}
								oncancel={() => (editing = null)}
							/>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if confirmReplace}
		{@const kind = confirmReplace}
		<ConfirmDialog
			title="Replace the GitHub App?"
			confirmLabel="Create a new App"
			busyLabel="Opening GitHub…"
			{busy}
			oncancel={() => (confirmReplace = null)}
			onconfirm={() => createGitHubApp(true)}
		>
			<p>
				GitHub is already set up with the App <strong>{appName(kind)}</strong>. Creating a new App replaces it here, and every
				organization's installation of the old App stops working until it installs the new one.
			</p>
		</ConfirmDialog>
	{/if}

	{#if confirmRemove}
		{@const kind = confirmRemove}
		<ConfirmDialog
			title="Remove {labelOf(kind)}'s settings?"
			confirmLabel="Remove"
			busyLabel="Removing…"
			{busy}
			oncancel={() => (confirmRemove = null)}
			onconfirm={() => remove(kind)}
		>
			<p>The stored settings and keys are deleted and take effect at once: organizations that use {labelOf(kind)} stop working with it until it is set up again. If the deployment supplies a value for it, that value is used again.</p>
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

	.chip-bad {
		color: var(--tone-red);
	}

	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.create-app {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		max-width: 30rem;
		min-width: 0;
	}

	.create-app label {
		font-weight: var(--font-semibold);
	}

	.create-app input {
		min-height: 44px;
	}

	.integrations :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
</style>
