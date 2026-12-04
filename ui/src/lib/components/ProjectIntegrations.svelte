<script lang="ts">
	import { onMount } from 'svelte';
	import {
		integrationErrorText,
		linkIntegrationResource,
		listIntegrationCandidates,
		listProjectIntegrations,
		unlinkIntegrationResource,
		type ProjectIntegrationLink,
		type ProjectIntegrationResource,
		type ProjectLinkableIntegration
	} from '$lib/api/integrations';

	/**
	 * A project's integration links (IMM-2999, epic IMM-2989, ADR 0004): the
	 * repositories or channels the project has linked from what its organization's
	 * admin installed. Every member reads the links; linking and unlinking is a
	 * Project Manager's (`canManage`). The resources offered to link are asked
	 * of the provider as the signed-in person when a kind is chosen, never listed
	 * to a reader, and the server accepts only a pair the integration offers and
	 * stores its own label.
	 *
	 * Until the organization installs an integration there is nothing to link;
	 * the tab says so and who can change that.
	 */
	let { projectID, canManage = false }: { projectID: string; canManage?: boolean } = $props();

	let loading = $state(true);
	let loadError: string | null = $state(null);
	let links = $state<ProjectIntegrationLink[]>([]);
	let linkable = $state<ProjectLinkableIntegration[]>([]);

	let kind = $state('');
	let candidates = $state<ProjectIntegrationResource[] | null>(null);
	let loadingCandidates = $state(false);
	let candidatesError: string | null = $state(null);
	let pick = $state('');

	let busy = $state(false);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);

	// An option's value is its index in `available`, so no id needs escaping.
	const available = $derived((candidates ?? []).filter((c) => !c.linked));
	const nameOf = (k: string) => linkable.find((l) => l.kind === k)?.name ?? k;

	async function load() {
		loading = true;
		loadError = null;
		try {
			const r = await listProjectIntegrations(undefined, projectID);
			links = r.links;
			linkable = r.linkable;
		} catch (e) {
			loadError = integrationErrorText(e, 'see');
		} finally {
			loading = false;
		}
	}

	onMount(() => {
		load();
	});

	async function chooseKind(k: string) {
		kind = k;
		candidates = null;
		candidatesError = null;
		pick = '';
		if (k === '') return;
		loadingCandidates = true;
		try {
			const rs = await listIntegrationCandidates(undefined, projectID, k);
			// A late answer for a kind no longer chosen is dropped.
			if (kind === k) candidates = rs;
		} catch (e) {
			if (kind === k) candidatesError = integrationErrorText(e, 'list');
		} finally {
			if (kind === k) loadingCandidates = false;
		}
	}

	async function link(e: Event) {
		e.preventDefault();
		const chosen = pick === '' ? undefined : available[Number(pick)];
		if (!kind || !chosen) return;
		const { resource_kind, resource_id } = chosen;
		busy = true;
		actionError = notice = null;
		try {
			const made = await linkIntegrationResource(undefined, projectID, { kind, resource_kind, resource_id });
			links = [...links, made];
			notice = `${made.resource_label} linked.`;
			if (candidates) candidates = candidates.map((c) => (c.resource_kind === made.resource_kind && c.resource_id === made.resource_id ? { ...c, linked: true } : c));
			pick = '';
		} catch (err) {
			actionError = integrationErrorText(err, 'link');
		} finally {
			busy = false;
		}
	}

	async function unlink(l: ProjectIntegrationLink) {
		busy = true;
		actionError = notice = null;
		try {
			await unlinkIntegrationResource(undefined, projectID, l.id);
			links = links.filter((x) => x.id !== l.id);
			if (candidates) candidates = candidates.map((c) => (c.resource_kind === l.resource_kind && c.resource_id === l.resource_id ? { ...c, linked: false } : c));
			notice = `${l.resource_label} unlinked.`;
		} catch (err) {
			actionError = integrationErrorText(err, 'unlink');
		} finally {
			busy = false;
		}
	}
</script>

<section class="integrations" aria-labelledby="pint-heading">
	<h3 id="pint-heading">Integrations</h3>
	<p class="lede">
		The repositories, channels and other resources this project uses from its organization's integrations.
		{#if canManage}Link one to let this project's agents use it; unlinking stops them on their next call.{:else}Only a Project Manager can change them.{/if}
	</p>

	{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}

	{#if loading}
		<p role="status">Loading integrations…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else}
		{#if linkable.length === 0 && links.length === 0}
			<p class="empty">
				Nothing to link yet. This project's organization has not installed an integration that offers resources. An
				Organization Admin or Owner installs them under the organization's Integrations tab.
			</p>
		{:else if links.length === 0}
			<p class="empty">No resources are linked to this project yet.</p>
		{/if}

		{#if links.length > 0}
			<ul class="list" aria-label="Linked resources">
				{#each links as l (l.id)}
					<li class="row">
						<span class="chip">{nameOf(l.kind)}</span>
						<span class="label">{l.resource_label}</span>
						<span class="meta">{l.resource_kind}</span>
						{#if canManage}
							<button type="button" class="button danger" disabled={busy} onclick={() => unlink(l)}>
								Unlink<span class="sr-only"> {l.resource_label}</span>
							</button>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}

		{#if canManage && linkable.length > 0}
			<form class="set" onsubmit={link} aria-label="Link a resource">
				<h4>Link a resource</h4>
				<div class="field">
					<label for="pint-kind">Integration</label>
					<select id="pint-kind" value={kind} onchange={(e) => chooseKind(e.currentTarget.value)}>
						<option value="">Choose one</option>
						{#each linkable as l (l.kind)}<option value={l.kind}>{l.name}</option>{/each}
					</select>
				</div>
				{#if kind}
					{#if loadingCandidates}
						<p role="status">Asking {nameOf(kind)} what you can link…</p>
					{:else if candidatesError}
						<p class="error" role="alert">{candidatesError}</p>
					{:else if candidates}
						{#if available.length === 0}
							<p class="empty">{candidates.length === 0 ? `${nameOf(kind)} offers nothing you can link.` : 'Everything it offers is already linked.'}</p>
						{:else}
							<div class="field">
								<label for="pint-resource">Resource</label>
								<select id="pint-resource" value={pick} onchange={(e) => (pick = e.currentTarget.value)} required>
									<option value="">Choose one</option>
									{#each available as c, i (c.resource_kind + '/' + c.resource_id)}
										<option value={String(i)}>{c.resource_label} ({c.resource_kind})</option>
									{/each}
								</select>
							</div>
							<div class="form-actions">
								<button type="submit" class="button primary" disabled={busy || pick === ''}>{busy ? 'Linking…' : 'Link'}</button>
							</div>
						{/if}
					{/if}
				{/if}
			</form>
		{/if}
	{/if}
</section>

<style>
	.integrations {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	h3,
	h4 {
		margin: 0;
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

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.row {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-xs);
	}

	.label {
		overflow-wrap: anywhere;
		font-weight: var(--font-semibold);
	}

	.chip {
		display: inline-flex;
		align-items: center;
		padding: 0.1rem 0.5rem;
		border: 1px solid var(--border, currentColor);
		border-radius: 999px;
		font-size: 0.85rem;
		white-space: nowrap;
	}

	.meta {
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.row .button {
		margin-left: auto;
	}

	.set {
		display: grid;
		gap: var(--space-s, 0.5rem);
		max-width: 30rem;
		min-width: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.integrations :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
</style>
