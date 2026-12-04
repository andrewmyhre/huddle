<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		integrationErrorText,
		listIntegrationKinds,
		listOrgIntegrations,
		removeOrgIntegration,
		setOrgIntegration,
		type IntegrationKind,
		type OrgIntegration,
		type SetIntegrationInput
	} from '$lib/api/integrations';

	/**
	 * An organization's integrations (IMM-2999, epic IMM-2989, ADR 0004): the
	 * kinds this server can install, each with the fields an admin sets, and the
	 * ones installed. For whoever holds OrganizationIntegrations (an Organization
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
	let loadError: string | null = $state(null);
	let kinds = $state<IntegrationKind[]>([]);
	let installed = $state<OrgIntegration[]>([]);

	/** The kind being added or edited, with the form's values; one at a time. */
	let editing = $state<string | null>(null);
	let config = $state<Record<string, string>>({});
	let secrets = $state<Record<string, string>>({});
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
		load();
	});

	function open(kind: IntegrationKind) {
		const cur = byKind.get(kind.kind);
		editing = kind.kind;
		config = {};
		for (const f of fieldsOf(kind)) {
			if (f.secret) continue;
			const v = cur?.config?.[f.name];
			config[f.name] = v === undefined || v === null ? '' : String(v);
		}
		// A secret is never filled in.
		secrets = {};
		enabled = cur?.enabled ?? true;
		actionError = notice = null;
	}

	function close() {
		editing = null;
		config = {};
		secrets = {};
	}

	const isSet = (cur: OrgIntegration | undefined, name: string) => !!cur?.secrets_set?.includes(name);

	function body(kind: IntegrationKind): SetIntegrationInput {
		const cfg: Record<string, string> = {};
		const sec: Record<string, string> = {};
		for (const f of fieldsOf(kind)) {
			if (f.server_set) continue;
			if (f.secret) {
				if (secrets[f.name]) sec[f.name] = secrets[f.name];
			} else if ((config[f.name] ?? '').trim() !== '') {
				cfg[f.name] = config[f.name].trim();
			}
		}
		return { enabled, config: cfg, ...(Object.keys(sec).length > 0 ? { secrets: sec } : {}) };
	}

	function replace(next: OrgIntegration) {
		installed = [...installed.filter((i) => i.kind !== next.kind), next].sort((a, b) => a.kind.localeCompare(b.kind));
	}

	async function save(e: Event, kind: IntegrationKind) {
		e.preventDefault();
		busy = true;
		actionError = notice = null;
		try {
			replace(await setOrgIntegration(undefined, orgID, kind.kind, body(kind)));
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
			const cfg: Record<string, string> = {};
			for (const f of fieldsOf(kind)) {
				const v = cur.config?.[f.name];
				if (!f.secret && !f.server_set && v !== undefined && v !== null) cfg[f.name] = String(v);
			}
			replace(await setOrgIntegration(undefined, orgID, kind.kind, { enabled: on, config: cfg }));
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

	const fieldsOf = (k: IntegrationKind) => k.fields ?? [];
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
					{#if kind.docs_url}<p class="meta"><a href={kind.docs_url} rel="noreferrer noopener" target="_blank">Documentation</a></p>{/if}
					{#if cur}
						<ul class="meta fields" aria-label="{kind.name} settings">
							{#each fieldsOf(kind) as f (f.name)}
								<li>
									{f.label || f.name}:
									{#if f.secret}
										{#if isSet(cur, f.name)}<span class="set-mark">Set</span>{:else}<span class="unset-mark">Not set</span>{/if}
									{:else if cur.config?.[f.name] !== undefined && cur.config?.[f.name] !== null && cur.config?.[f.name] !== ''}
										<code>{String(cur.config[f.name])}</code>
									{:else}
										<span class="unset-mark">{f.server_set ? 'Set by Huddle when connected' : 'Not set'}</span>
									{/if}
								</li>
							{/each}
						</ul>
					{/if}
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

					{#if editing === kind.kind}
						<form class="set" onsubmit={(e) => save(e, kind)} aria-label="{cur ? 'Edit' : 'Add'} {kind.name}">
							{#each fieldsOf(kind) as f (f.name)}
								<div class="field">
									{#if f.server_set}
										<span class="label">{f.label || f.name}</span>
										<p class="readonly">
											{#if cur?.config?.[f.name]}<code>{String(cur.config[f.name])}</code>{:else}Set by Huddle when the account is connected.{/if}
										</p>
									{:else if f.secret}
										<label for="int-{kind.kind}-{f.name}">{f.label || f.name}</label>
										<input
											id="int-{kind.kind}-{f.name}"
											type="password"
											autocomplete="new-password"
											bind:value={secrets[f.name]}
											placeholder={isSet(cur, f.name) ? 'Stored. Leave empty to keep it.' : ''}
											required={f.required && !isSet(cur, f.name)}
										/>
										{#if isSet(cur, f.name)}<p class="field-note">A value is stored and is never shown.</p>{/if}
									{:else}
										<label for="int-{kind.kind}-{f.name}">{f.label || f.name}</label>
										<input id="int-{kind.kind}-{f.name}" type="text" autocomplete="off" bind:value={config[f.name]} required={f.required} />
									{/if}
								</div>
							{/each}
							<label class="check"><input type="checkbox" bind:checked={enabled} /> <span>Agents and projects may use this integration</span></label>
							<div class="form-actions">
								<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : 'Save'}</button>
								<button type="button" class="button" disabled={busy} onclick={close}>Cancel</button>
							</div>
						</form>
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
	.row-actions,
	.form-actions {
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

	.meta,
	.field-note,
	.readonly {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.set {
		display: grid;
		gap: var(--space-m, 1rem);
		max-width: 30rem;
		min-width: 0;
		margin-top: var(--space-s, 0.5rem);
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label,
	.field .label {
		font-weight: var(--font-semibold);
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
