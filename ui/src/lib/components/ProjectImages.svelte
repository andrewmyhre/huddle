<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import {
		ApiError,
		allowProjectImage,
		listProjectImageCatalog,
		listProjectImages,
		problemText,
		removeProjectImage,
		setProjectDefaultImage,
		type ProjectCatalogImage,
		type ProjectImage
	} from '$lib/api';

	/**
	 * A project's agent images (IMM-2484, docs/harness-images.md): the catalog
	 * images its sessions may run, and the default a session gets
	 * when nobody chooses. Every member sees the list; only a caller holding
	 * ProjectImages Create, Patch and Delete (`canEdit`: Project Manager and
	 * above) sees Allow, Make default and Remove, and only they read the
	 * catalog. The default cannot be removed while it is the default. Changes
	 * apply to new sessions only; running ones keep their image.
	 */
	let { projectID, canEdit = false }: { projectID: string; canEdit?: boolean } = $props();

	let images = $state<ProjectImage[]>([]);
	let defaultID = $state('');
	let catalog = $state<ProjectCatalogImage[]>([]);
	let catalogError = $state<string | null>(null);
	let catalogReady = $state(false);
	let loading = $state(true);
	let listError = $state<string | null>(null);
	let actionError = $state<string | null>(null);
	let notice = $state<string | null>(null);
	let busy = $state(false);
	let choice = $state('');

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 403) return 'You do not have permission to change this project’s images.';
			const text = problemText(e.problem);
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function loadImages() {
		try {
			const got = await listProjectImages(undefined, projectID);
			images = got.images;
			defaultID = got.default_image_id;
			listError = null;
		} catch (e) {
			images = [];
			listError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this project’s images.'
					: 'Could not load the project’s images. Please try again.';
		}
	}

	// Only for a caller who manages the images: the $effect below and act() are its only callers.
	async function loadCatalog() {
		try {
			catalog = await listProjectImageCatalog(undefined, projectID);
			catalogError = null;
			catalogReady = true;
		} catch (e) {
			catalog = [];
			catalogError = e instanceof ApiError && e.status === 403 ? 'You do not have permission to browse the image catalog.' : 'Could not load the image catalog. Please try again.';
		}
	}

	onMount(async () => {
		await loadImages();
		loading = false;
	});

	// The catalog is read once the caller is known to manage the images: /me
	// can answer after the tab mounted, so this follows canEdit, not the mount.
	$effect(() => {
		if (canEdit) untrack(loadCatalog);
	});

	/** The catalog images the project does not allow yet: what Allow offers. */
	const allowable = $derived(catalog.filter((c) => !c.allowed));
	$effect(() => {
		if (!allowable.some((c) => c.id === choice)) choice = allowable[0]?.id ?? '';
	});

	// One change at a time: a second tap while one is in flight is dropped.
	async function act(run: () => Promise<unknown>, done: string) {
		if (busy) return;
		busy = true;
		actionError = null;
		notice = null;
		try {
			await run();
			notice = done;
			await Promise.all([loadImages(), loadCatalog()]);
		} catch (e) {
			actionError = describe(e);
			// A 404 or 409 means the list moved under us: show what is there now.
			if (e instanceof ApiError && (e.status === 404 || e.status === 409)) await Promise.all([loadImages(), loadCatalog()]);
		} finally {
			busy = false;
		}
	}

	function allow() {
		const img = allowable.find((c) => c.id === choice);
		if (!img) return;
		act(() => allowProjectImage(undefined, projectID, img.id), `${img.name} is allowed. New sessions can choose it.`);
	}

	const makeDefault = (img: ProjectImage) =>
		act(() => setProjectDefaultImage(undefined, projectID, img.id), `${img.name} is the default. New sessions run it unless they choose another.`);

	const remove = (img: ProjectImage) =>
		act(() => removeProjectImage(undefined, projectID, img.id), `${img.name} is removed. Running sessions finish on it; new ones cannot choose it.`);
</script>

<section class="project-images" aria-labelledby="images-heading">
	<h2 id="images-heading">Images</h2>
	<p class="lede">
		The agent images this project’s sessions may run. A new session runs the default unless it chooses another.
		Changes apply to new sessions; running ones keep their image.
	</p>

	{#if actionError}<p class="error" role="alert">{actionError}</p>{/if}
	{#if notice}<p class="notice" role="status">{notice}</p>{/if}

	{#if loading}
		<p role="status">Loading images…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else}
		{#if images.length === 0}
			<p class="empty">This project allows no image, so sessions cannot start until one is allowed.</p>
		{:else}
			<ul class="list" aria-label="Allowed images">
				{#each images as img (img.id)}
					{@const isDefault = img.id === defaultID}
					<li class="row">
						<div class="row-main">
							<span class="title">
								<span class="name">{img.name}</span>
								{#if img.builtin}<span class="badge">Stock</span>{/if}
								{#if isDefault}<span class="badge default">Default</span>{/if}
							</span>
							{#if img.description}<span class="meta">{img.description}</span>{/if}
							<code class="ref">{img.reference}</code>
						</div>
						{#if canEdit}
							<div class="actions">
								{#if !isDefault}
									<button type="button" class="button" onclick={() => makeDefault(img)} disabled={busy} aria-label={`Make ${img.name} the default`}>Make default</button>
									<button type="button" class="button danger" onclick={() => remove(img)} disabled={busy} aria-label={`Remove ${img.name}`}>Remove</button>
								{:else if images.length > 1}
									<span class="meta">To remove it, make another image the default first.</span>
								{/if}
							</div>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}

		{#if !canEdit}
			<p class="meta">Only a Project Manager or an organization’s managers can change these images.</p>
		{:else if catalogError}
			<p class="error" role="alert">{catalogError}</p>
		{:else if !catalogReady}
			<p role="status">Loading the catalog…</p>
		{:else if allowable.length === 0}
			<p class="meta">This project allows every image in the catalog. The instance Admin adds images to the catalog.</p>
		{:else}
			<div class="allow">
				<label class="field">
					<span>Allow an image from the catalog</span>
					<!-- value plus onchange, not bind:value: happy-dom does not implement :checked for <option>. -->
					<select value={choice} onchange={(e) => (choice = e.currentTarget.value)} disabled={busy}>
						{#each allowable as c (c.id)}
							<option value={c.id}>{c.name}{c.builtin ? ' (stock)' : ''}</option>
						{/each}
					</select>
				</label>
				<button type="button" class="button primary" onclick={allow} disabled={busy || choice === ''}>Allow</button>
			</div>
			{#if allowable.find((c) => c.id === choice)?.description}
				<p class="meta">{allowable.find((c) => c.id === choice)?.description}</p>
			{/if}
		{/if}
	{/if}
</section>

<style>
	.project-images {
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
		gap: var(--space-xs, 0.25rem);
	}

	.row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
		padding: var(--space-s, 0.5rem) 0;
		border-bottom: 1px solid var(--border);
		min-width: 0;
	}

	.row-main {
		display: grid;
		gap: 0.15rem;
		flex: 1 1 16rem;
		min-width: 0;
	}

	.title {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xs, 0.25rem);
	}

	.name {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	.badge {
		font-size: 0.8rem;
		padding: 0 var(--space-xs, 0.25rem);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s, 4px);
	}

	.badge.default {
		border-color: var(--tone-blue);
		color: var(--tone-blue);
	}

	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.ref {
		font-size: 0.8rem;
		color: var(--ink-dim);
		overflow-wrap: anywhere;
		word-break: break-all;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
	}

	.actions :global(.button),
	.allow :global(.button) {
		min-height: 44px;
	}

	.allow {
		display: flex;
		flex-wrap: wrap;
		align-items: flex-end;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		flex: 1 1 14rem;
		min-width: 0;
	}

	.field > span {
		font-weight: var(--font-semibold);
	}

	select {
		font: inherit;
		min-height: 44px;
		padding: 0 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		width: 100%;
		max-width: 30rem;
		box-sizing: border-box;
	}

	/* A phone: the select at 16px so iOS does not zoom; actions take the full row. */
	@media (max-width: 640px) {
		select {
			font-size: 1rem;
		}

		.actions {
			flex: 1 1 100%;
		}
	}
</style>
