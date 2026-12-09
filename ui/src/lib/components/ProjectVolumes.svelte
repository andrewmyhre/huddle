<script lang="ts">
	import { onMount } from 'svelte';
	import { ApiError } from '$lib/api';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import StorageTable from '$lib/components/StorageTable.svelte';
	import { getProjectStorage, storageErrorText, type StorageClaim } from '$lib/api/storage';
	import {
		integrationErrorText,
		listProjectIntegrations,
		listVolumeClasses,
		setProjectIntegrationConfig,
		type ProjectConfigurableIntegration,
		type ProjectVolumeClass
	} from '$lib/api/integrations';

	/**
	 * A project's volumes (IMM-3031, epic IMM-3023): a thin view over the
	 * `volumes` kind's project config (`{volumes, retained}`), kept apart from the
	 * generic SchemaForm because that form cannot draw a list whose rows pick from
	 * a server-supplied set and become read-only once made.
	 *
	 * Every member reads the volumes mounted now and the kept ones. A Project
	 * Manager adds one (name, size, and a class from the classes the cluster has
	 * and the operator allows, the cluster default preselected) or removes one.
	 * The class and size of a volume cannot change after creation (no resize in
	 * v1), so they are plain text from then on. Removing keeps the data until the
	 * project is deleted, and adding the same name again reattaches it.
	 *
	 * Every rule (limits, the organization cap, the count, resize, a class that is
	 * not offered) lives on the server; its words are shown as they come.
	 */
	let {
		projectID,
		integration,
		canManage = false,
		onchange
	}: {
		projectID: string;
		integration: ProjectConfigurableIntegration;
		canManage?: boolean;
		/** Called with the saved answer, so the page's own copy of the config stays current. */
		onchange?: (saved: ProjectConfigurableIntegration) => void;
	} = $props();

	type Vol = { name: string; size: string; class?: string };
	const volsOf = (config: Record<string, unknown> | undefined, key: string): Vol[] => {
		const raw = config?.[key];
		return Array.isArray(raw) ? (raw as Vol[]).filter((v) => v && typeof v.name === 'string') : [];
	};

	// The saved answer stands in for the prop until the parent hands a new one,
	// which always wins (a refetch is never ignored).
	let saved = $state<ProjectConfigurableIntegration | null>(null);
	$effect.pre(() => {
		void integration;
		saved = null;
	});
	const current = $derived(saved ?? integration);
	const active = $derived(volsOf(current.config, 'volumes'));
	const kept = $derived(volsOf(current.config, 'retained'));

	let classes = $state<ProjectVolumeClass[]>([]);
	let classesError: string | null = $state(null);
	let name = $state('');
	let size = $state('');
	let chosenClass = $state('');
	let busy = $state(false);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let confirmRemove = $state<Vol | null>(null);

	const selected = $derived(classes.find((c) => c.name === chosenClass));
	const reattaching = $derived(kept.find((v) => v.name === name.trim()));

	function loadClasses() {
		classesError = null;
		listVolumeClasses(undefined, projectID).then(
			(got) => {
				classes = got;
				chosenClass = (got.find((c) => c.default) ?? got[0])?.name ?? '';
			},
			(e) => {
				classesError = integrationErrorText(e, 'list storage classes for');
			}
		);
	}

	// The read-only storage view (IMM-3153): every claim of the project, built-in and extra, as the cluster reports it.
	let storage = $state<StorageClaim[] | null>(null);
	let storageError: string | null = $state(null);
	function loadStorage() {
		storageError = null;
		getProjectStorage(undefined, projectID).then(
			(got) => (storage = got),
			(e) => (storageError = storageErrorText(e))
		);
	}

	onMount(() => {
		if (canManage) loadClasses();
		loadStorage();
	});

	/** The version this view last read; the zero time says nothing was saved. */
	const NONE_SAVED = '0001-01-01T00:00:00Z';

	async function save(volumes: Vol[], done: string): Promise<boolean> {
		busy = true;
		actionError = notice = null;
		try {
			const answer = await setProjectIntegrationConfig(undefined, projectID, current.kind, {
				config: { volumes },
				expected_updated_at: current.updated_at ?? NONE_SAVED
			});
			saved = { ...current, ...answer };
			onchange?.(saved);
			notice = done;
			return true;
		} catch (err) {
			if (err instanceof ApiError && err.status === 409) {
				// A stale read: another tab or person changed the list. Reload it and let the person decide again.
				try {
					const fresh = (await listProjectIntegrations(undefined, projectID)).configurable.find((x) => x.kind === current.kind);
					if (fresh) {
						saved = fresh;
						onchange?.(fresh);
					}
				} catch {
					// The message below still tells them to reload.
				}
				actionError = 'Volumes changed elsewhere; the list was reloaded. Try again.';
			} else {
				actionError = integrationErrorText(err, 'change');
			}
			return false;
		} finally {
			busy = false;
		}
	}

	async function add(e: Event) {
		e.preventDefault();
		const v: Vol = { name: name.trim(), size: size.trim(), class: chosenClass };
		if (v.name === '' || v.size === '') return;
		// The server keeps every volume it was not sent in "retained"; a kept one the
		// form re-adds is sent with the size and class it was made with unless the
		// person typed others, which the server refuses with its own words.
		if (await save([...active, v], `${v.name} added.`)) {
			name = '';
			size = '';
		}
	}

	async function readd(v: Vol) {
		await save([...active, { name: v.name, size: v.size, class: v.class }], `${v.name} reattached with its data.`);
	}

	async function remove(v: Vol) {
		await save(
			active.filter((x) => x.name !== v.name),
			`${v.name} removed. Its data is kept until the project is deleted.`
		);
		// The dialog closes either way; a refusal shows in the page's alert.
		confirmRemove = null;
	}
</script>

<div class="volumes" data-kind={current.kind}>
	<h4 id="pvol-heading">Volumes</h4>
	<p class="lede">
		Named storage mounted in this project's sessions at <code>/mnt/&lt;name&gt;</code>.
		{#if canManage}Size and class cannot be changed once a volume is made.{:else}Only a Project Manager can change them.{/if}
	</p>

	{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}

	{#if active.length === 0}
		<p class="empty">This project has no volumes.</p>
	{:else}
		<ul class="list" aria-label="Volumes">
			{#each active as v (v.name)}
				<li class="row">
					<strong class="label">{v.name}</strong>
					<span class="meta">Size {v.size}</span>
					<span class="meta">Class {v.class ?? 'default'}</span>
					{#if canManage}
						<button type="button" class="button danger" disabled={busy} onclick={() => (confirmRemove = v)}>
							Remove<span class="sr-only"> {v.name}</span>
						</button>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}

	{#if kept.length > 0}
		<h5>Removed, data kept</h5>
		<ul class="list" aria-label="Removed volumes">
			{#each kept as v (v.name)}
				<li class="row">
					<strong class="label">{v.name}</strong>
					<span class="meta">Size {v.size}</span>
					<span class="meta">Class {v.class ?? 'default'}</span>
					{#if canManage}
						<button type="button" class="button" disabled={busy} onclick={() => readd(v)}>
							Re-add<span class="sr-only"> {v.name}</span>
						</button>
					{/if}
				</li>
			{/each}
		</ul>
		<p class="meta">Removed volumes keep their data until the project is deleted, and still count toward the organization's storage cap.</p>
	{/if}

	<section class="storage" aria-labelledby="pvol-storage-heading">
		<h5 id="pvol-storage-heading">Storage</h5>
		<p class="lede">What the cluster holds for this project, read-only: the built-in volumes and the ones above.</p>
		{#if storageError}
			<p class="error" role="alert">{storageError}</p>
			<button type="button" class="button" onclick={loadStorage}>Retry<span class="sr-only"> reading storage</span></button>
		{:else if storage === null}
			<p role="status">Reading storage…</p>
		{:else if storage.length === 0}
			<p class="empty">No volumes exist for this project yet.</p>
		{:else}
			<StorageTable claims={storage} caption="Storage of this project" />
		{/if}
	</section>

	{#if canManage}
		<form class="set" onsubmit={add} aria-label="Add a volume">
			<h5>Add a volume</h5>
			{#if classesError}
				<p class="error" role="alert">{classesError}</p>
				<button type="button" class="button" onclick={loadClasses}>Retry<span class="sr-only"> loading storage classes</span></button>
			{/if}
			<div class="field">
				<label for="pvol-name">Name</label>
				<input id="pvol-name" bind:value={name} maxlength="14" autocomplete="off" required />
			</div>
			<div class="field">
				<label for="pvol-size">Size</label>
				<input id="pvol-size" bind:value={size} placeholder="10Gi" autocomplete="off" required />
				{#if selected}<span class="meta">{selected.smallest} to {selected.largest} for {selected.name}</span>{/if}
			</div>
			<div class="field">
				<label for="pvol-class">Storage class</label>
				<select id="pvol-class" bind:value={chosenClass} required>
					{#each classes as c (c.name)}
						<option value={c.name}>{c.name} ({c.provisioner}){c.default ? ' - cluster default' : ''}</option>
					{/each}
				</select>
			</div>
			{#if reattaching}
				<p class="meta">A removed volume has this name. Adding it reattaches its data, and the size and class must match ({reattaching.size}, {reattaching.class ?? 'default'}).</p>
			{/if}
			<div class="form-actions">
				<button type="submit" class="button primary" disabled={busy || classes.length === 0}>{busy ? 'Saving…' : 'Add volume'}</button>
			</div>
		</form>
	{/if}

	{#if confirmRemove}
		{@const v = confirmRemove}
		<ConfirmDialog
			title="Remove {v.name}?"
			confirmLabel="Remove"
			busyLabel="Removing…"
			{busy}
			oncancel={() => (confirmRemove = null)}
			onconfirm={() => remove(v)}
		>
			<p>
				The volume is unmounted from new sessions, but its data is kept until the project is deleted. Adding {v.name} again
				reattaches it. It still counts toward the organization's storage cap.
			</p>
		</ConfirmDialog>
	{/if}
</div>

<style>
	.volumes {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	h4,
	h5 {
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

	.meta {
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.row .button {
		margin-left: auto;
	}

	.storage {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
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

	.volumes :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
</style>
