<script lang="ts">
	import { onMount, tick } from 'svelte';
	import {
		ApiError,
		createHarnessImage,
		deleteHarnessImage,
		getResourceCeiling,
		listHarnessImageAudit,
		listHarnessCatalog,
		patchHarnessImage,
		problemText,
		setResourceCeiling,
		type HarnessImage,
		type InstanceAuditEvent,
		type PatchHarnessImageInput,
		updateHarnessImageToLatest
	} from '$lib/api';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';

	/**
	 * The Admin's image catalog (IMM-2484, docs/harness-images.md): list, add
	 * (registry, name and tag, IMM-3113; description; an optional digest-pinned
	 * reference), edit, delete, and the
	 * catalog's audit. The stock image is listed first and labelled; its
	 * reference is the deploy's, so it cannot be changed here and it cannot be
	 * deleted. The API decides every rule: a 409 or 422 shows the server's
	 * reason (a delete refused because projects allow the image says how many).
	 */

	let images = $state<HarnessImage[]>([]);
	let audit = $state<InstanceAuditEvent[]>([]);
	let loading = $state(true);
	let listError = $state<string | null>(null);
	let auditError = $state<string | null>(null);
	let notice = $state<string | null>(null);
	let actionError = $state<string | null>(null);
	let busy = $state(false);

	// The registry a new image takes, and what its name starts with: the server's allowed prefix (IMM-3113).
	let defaultRegistry = $state('');
	let namePrefix = $state('');

	// The add form.
	let adding = $state(false);
	let registry = $state('');
	let name = $state('');
	let imageTag = $state('main');
	let description = $state('');
	let reference = $state('');
	// Optional pod resources (IMM-2619): empty is the driver's default.
	let memoryLimit = $state('');
	let memoryRequest = $state('');
	let cpuLimit = $state('');

	// The row being edited, and its fields.
	let editing = $state<HarnessImage | null>(null);
	let editRegistry = $state('');
	let editName = $state('');
	let editTag = $state('');
	let editDescription = $state('');
	let editReference = $state('');
	let editMemoryLimit = $state('');
	let editMemoryRequest = $state('');
	let editCpuLimit = $state('');

	// The ceiling on what a profile or a step may raise a pod's resources to (IMM-3094). Empty: no ceiling, and then an
	// override may not go above the image's own.
	let ceilingLimit = $state('');
	let ceilingRequest = $state('');
	let ceilingCpu = $state('');
	let ceilingError = $state<string | null>(null);

	let toDelete = $state<HarnessImage | null>(null);
	let alertBox: HTMLElement | undefined = $state();
	let noticeBox: HTMLElement | undefined = $state();

	function reason(e: unknown, what: string): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 403) return `${what} You do not have permission.`;
			return text ? `${what} ${text}` : `${what} The server refused that (${e.status}).`;
		}
		return `${what} Something went wrong. Please try again.`;
	}

	async function fail(msg: string) {
		actionError = msg;
		await tick();
		alertBox?.focus();
	}

	async function loadAudit() {
		try {
			audit = await listHarnessImageAudit();
			auditError = null;
		} catch (e) {
			auditError = reason(e, 'Could not load the audit.');
		}
	}

	async function load() {
		try {
			const catalog = await listHarnessCatalog();
			images = catalog.images;
			defaultRegistry = catalog.default_registry ?? '';
			namePrefix = catalog.name_prefix ?? '';
			listError = null;
		} catch (e) {
			images = [];
			listError = reason(e, 'Could not load the image catalog.');
		}
		await loadAudit();
		loading = false;
	}

	async function loadCeiling() {
		try {
			const c = await getResourceCeiling();
			ceilingLimit = c.memory_limit;
			ceilingRequest = c.memory_request;
			ceilingCpu = c.cpu_limit;
			ceilingError = null;
		} catch (e) {
			ceilingError = reason(e, 'Could not load the resource ceiling.');
		}
	}

	async function saveCeiling(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		busy = true;
		actionError = null;
		notice = null;
		try {
			const c = await setResourceCeiling(undefined, { memory_limit: ceilingLimit.trim(), memory_request: ceilingRequest.trim(), cpu_limit: ceilingCpu.trim() });
			ceilingLimit = c.memory_limit;
			ceilingRequest = c.memory_request;
			ceilingCpu = c.cpu_limit;
			notice = 'Saved the profile and step resource ceiling. It applies to every launch from now on.';
		} catch (err) {
			await fail(reason(err, 'The ceiling was not saved.'));
		} finally {
			busy = false;
		}
	}

	// The ceiling loads on its own, so a slow or failed read never delays or hides the catalog forms.
	onMount(() => {
		void loadCeiling();
		void load();
	});

	/** How an image is named in a notice or a button: its name and tag (one repository can be in the catalog at several tags). */
	function title(img: HarnessImage): string {
		return img.builtin || img.tag === '' ? img.name : `${img.name}:${img.tag}`;
	}

	/** Open the add form with the registry prefilled and the tag at main. */
	function startAdd() {
		registry = defaultRegistry;
		imageTag = 'main';
		adding = true;
	}

	const canAdd = $derived(name.trim() !== '' && imageTag.trim() !== '' && !busy);

	async function add(e: SubmitEvent) {
		e.preventDefault();
		if (!canAdd) return;
		busy = true;
		actionError = null;
		notice = null;
		try {
			const img = await createHarnessImage(undefined, {
				...(registry.trim() !== '' ? { registry: registry.trim() } : {}),
				name: name.trim(),
				tag: imageTag.trim(),
				...(reference.trim() !== '' ? { reference: reference.trim() } : {}),
				...(description.trim() !== '' ? { description: description.trim() } : {}),
				...(memoryLimit.trim() !== '' ? { memory_limit: memoryLimit.trim() } : {}),
				...(memoryRequest.trim() !== '' ? { memory_request: memoryRequest.trim() } : {}),
				...(cpuLimit.trim() !== '' ? { cpu_limit: cpuLimit.trim() } : {})
			});
			notice = `Added ${title(img)}. Project managers can now allow it on their projects.`;
			registry = '';
			name = '';
			imageTag = 'main';
			description = '';
			reference = '';
			memoryLimit = '';
			memoryRequest = '';
			cpuLimit = '';
			adding = false;
			await load();
		} catch (err) {
			await fail(reason(err, 'The image was not added.'));
		} finally {
			busy = false;
		}
	}

	function startEdit(img: HarnessImage) {
		editing = img;
		editRegistry = img.registry;
		editName = img.name;
		editTag = img.tag;
		editDescription = img.description;
		editReference = img.reference;
		editMemoryLimit = img.memory_limit;
		editMemoryRequest = img.memory_request;
		editCpuLimit = img.cpu_limit;
		actionError = null;
		notice = null;
	}

	/** Only the fields that changed are sent; the stock image's reference never is. */
	const patch = $derived.by<PatchHarnessImageInput>(() => {
		const p: PatchHarnessImageInput = {};
		if (!editing) return p;
		if (!editing.builtin && editRegistry.trim() !== editing.registry) p.registry = editRegistry.trim();
		if (editName.trim() !== editing.name) p.name = editName.trim();
		if (!editing.builtin && editTag.trim() !== editing.tag) p.tag = editTag.trim();
		if (editDescription.trim() !== editing.description) p.description = editDescription.trim();
		if (!editing.builtin && editReference.trim() !== editing.reference) p.reference = editReference.trim();
		// An empty field returns to the default, which the API reads from an empty string.
		if (editMemoryLimit.trim() !== editing.memory_limit) p.memory_limit = editMemoryLimit.trim();
		if (editMemoryRequest.trim() !== editing.memory_request) p.memory_request = editMemoryRequest.trim();
		if (editCpuLimit.trim() !== editing.cpu_limit) p.cpu_limit = editCpuLimit.trim();
		return p;
	});

	/** The resources an image overrides, for its row; null when it keeps every default. */
	function resourcesOf(img: HarnessImage): string | null {
		const parts = [
			img.memory_limit && `memory ${img.memory_limit}`,
			img.memory_request && `memory request ${img.memory_request}`,
			img.cpu_limit && `cpu ${img.cpu_limit}`
		].filter(Boolean);
		return parts.length > 0 ? parts.join(', ') : null;
	}

	async function saveEdit(e: SubmitEvent) {
		e.preventDefault();
		const target = editing;
		if (!target || busy || Object.keys(patch).length === 0) return;
		busy = true;
		actionError = null;
		notice = null;
		try {
			const img = await patchHarnessImage(undefined, target.id, patch);
			notice = `Saved ${title(img)}.${patch.reference ? ' Each project’s next launch with it runs the new reference; running sessions keep theirs.' : ''}${patch.memory_limit !== undefined || patch.memory_request !== undefined || patch.cpu_limit !== undefined ? ' New resources apply from each session’s next launch.' : ''}`;
			editing = null;
			await load();
		} catch (err) {
			await fail(reason(err, `${title(target)} was not saved.`));
		} finally {
			busy = false;
		}
	}

	/** Move the image to its tag's current digest (IMM-3109). Nothing else follows a tag. */
	async function updateToLatest(img: HarnessImage) {
		if (busy) return;
		busy = true;
		actionError = null;
		notice = null;
		try {
			const next = await updateHarnessImageToLatest(undefined, img.id);
			notice = `Updated ${title(next)} to its latest build. Each project’s next launch with it runs the new reference; running sessions keep theirs.`;
			await load();
		} catch (err) {
			await fail(reason(err, `${title(img)} was not updated.`));
		} finally {
			busy = false;
		}
	}

	function askDelete(img: HarnessImage) {
		toDelete = img;
		actionError = null;
		notice = null;
	}

	/** Close without deleting; the dialog returns focus to the row's Delete button. */
	function cancelDelete() {
		if (busy) return;
		toDelete = null;
	}

	async function confirmDelete() {
		const target = toDelete;
		if (!target || busy) return;
		busy = true;
		actionError = null;
		try {
			await deleteHarnessImage(undefined, target.id);
			toDelete = null;
			notice = `Deleted ${title(target)}. Sessions that ran it can no longer be resumed.`;
			await load();
			// Its row is gone: the confirmation takes focus, so the keyboard is not left on nothing.
			await tick();
			noticeBox?.focus();
		} catch (err) {
			toDelete = null;
			await fail(reason(err, `${title(target)} was not deleted.`));
		} finally {
			busy = false;
		}
	}

	const when = (iso: string) => iso.slice(0, 16).replace('T', ' ');
</script>

<div class="images">
	<p class="lede">
		The agent images projects may choose from. An image is a registry, a name (its repository) and a tag, under the
		registry prefix this server allows; its reference is a digest (<code>@sha256:</code>) that only Update to latest or an edit moves. Each project’s managers choose which of these it allows.
	</p>

	{#if notice}<p class="notice" role="status" tabindex="-1" bind:this={noticeBox}>{notice}</p>{/if}
	{#if actionError}<p class="error" role="alert" tabindex="-1" bind:this={alertBox}>{actionError}</p>{/if}

	{#if loading}
		<p role="status">Loading images…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else}
		<ul class="rows" aria-label="Images">
			{#each images as img (img.id)}
				<li class="row">
					{#if editing?.id === img.id}
						<form class="form" onsubmit={saveEdit} aria-label="Edit {title(img)}">
							{#if img.builtin}
								<label class="field">
									<span>Name</span>
									<input type="text" bind:value={editName} maxlength="64" disabled={busy} autocomplete="off" />
								</label>
							{:else}
								<div class="field tagparts">
									<label class="sub">Registry<input type="text" bind:value={editRegistry} maxlength="128" disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
									<label class="sub">Name<input type="text" bind:value={editName} maxlength="64" disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
									<label class="sub">Tag<input type="text" bind:value={editTag} maxlength="128" disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
								</div>
							{/if}
							<label class="field">
								<span>Description</span>
								<textarea bind:value={editDescription} maxlength="500" rows="2" disabled={busy}></textarea>
							</label>
							<div class="field">
								<label for="image-edit-reference">Reference</label>
								<input id="image-edit-reference" type="text" bind:value={editReference} disabled={busy || img.builtin} autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby={img.builtin ? 'image-edit-reference-hint' : undefined} />
								{#if img.builtin}<small class="meta" id="image-edit-reference-hint">The stock image runs the deploy’s harness; its reference cannot be changed here.</small>{/if}
							</div>
							<div class="field resources">
								<span>Pod resources (optional; empty is the default)</span>
								<label class="sub">Memory limit<input type="text" bind:value={editMemoryLimit} disabled={busy} placeholder="2Gi" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
								<label class="sub">Memory request<input type="text" bind:value={editMemoryRequest} disabled={busy} placeholder="512Mi" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
								<label class="sub">CPU limit<input type="text" bind:value={editCpuLimit} disabled={busy} placeholder="2" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
								<small class="meta">At most 8Gi memory and 4 CPU.</small>
							</div>
							<div class="actions">
								<button type="button" class="button" onclick={() => (editing = null)} disabled={busy}>Cancel</button>
								<button type="submit" class="button primary" disabled={busy || Object.keys(patch).length === 0 || editName.trim() === '' || (!img.builtin && img.tag !== '' && editTag.trim() === '')}>
									{busy ? 'Saving…' : 'Save'}
								</button>
							</div>
						</form>
					{:else}
						<div class="main">
							<span class="name">{img.name}</span>
							{#if img.builtin}<span class="badge">Stock</span>{:else if img.tag}<span class="badge" title="Tag">{img.tag}</span>{/if}
							{#if img.registry}<span class="meta wide">Registry <code>{img.registry}</code></span>{/if}
							{#if img.description}<span class="meta wide">{img.description}</span>{/if}
							<code class="ref">{img.reference}</code>
							{#if img.update_available}
								<span class="meta wide update">Newer build available: <code class="ref">{img.latest_reference}</code></span>
							{/if}
							{#if resourcesOf(img)}<span class="meta wide">Pod resources: {resourcesOf(img)}</span>{/if}
						</div>
						<div class="actions">
							{#if img.update_available}
								<button type="button" class="button primary" onclick={() => updateToLatest(img)} disabled={busy} aria-label="Update {title(img)} to latest">Update to latest</button>
							{/if}
							<button type="button" class="button" onclick={() => startEdit(img)} disabled={busy} aria-label="Edit {title(img)}">Edit</button>
							{#if !img.builtin}
								<button type="button" class="button danger" onclick={() => askDelete(img)} disabled={busy} aria-label="Delete {title(img)}">Delete</button>
							{/if}
						</div>
					{/if}
				</li>
			{/each}
		</ul>

		{#if toDelete}
			<ConfirmDialog
				title="Delete “{title(toDelete)}”?"
				confirmLabel="Delete image"
				busyLabel="Deleting…"
				{busy}
				restoreFocus={() => noticeBox}
				oncancel={cancelDelete}
				onconfirm={confirmDelete}
			>
				<p>Sessions that ran it cannot be resumed afterwards. An image a project still allows cannot be deleted: its managers remove it first.</p>
			</ConfirmDialog>
		{/if}

		{#if adding}
			<form class="form box" onsubmit={add} aria-label="Add an image">
				<h3>Add an image</h3>
				<div class="field tagparts">
					<label class="sub" for="image-add-registry">Registry</label>
					<input id="image-add-registry" type="text" bind:value={registry} maxlength="128" disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" placeholder={defaultRegistry || 'registry host'} />
					<label class="sub" for="image-add-name">Name</label>
					<input id="image-add-name" type="text" bind:value={name} maxlength="64" disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" placeholder={`${namePrefix || 'huddle-go-harness-'}ops`} aria-describedby="image-add-name-hint" />
					<label class="sub" for="image-add-tag">Tag</label>
					<input id="image-add-tag" type="text" bind:value={imageTag} maxlength="128" disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="main" />
					<small class="meta" id="image-add-name-hint">The name is the repository in the registry, such as <code>{namePrefix || 'huddle-go-harness-'}ops</code>; the tag, such as <code>main</code>, must exist there. Launches always use the reference below, so the image stays on its digest until you press Update to latest.</small>
				</div>
				<label class="field">
					<span>Description (optional)</span>
					<textarea bind:value={description} maxlength="500" rows="2" disabled={busy}></textarea>
				</label>
				<div class="field">
					<label for="image-add-reference">Reference (optional)</label>
					<input id="image-add-reference" type="text" bind:value={reference} disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" placeholder="empty: the tag’s current digest" aria-describedby="image-add-reference-hint" />
					<small class="meta" id="image-add-reference-hint">Digest-pinned, in the repository registry/name. Leave it empty to start at the tag’s current digest.</small>
				</div>
				<div class="field resources">
					<span>Pod resources (optional; empty is the default)</span>
					<label class="sub">Memory limit<input type="text" bind:value={memoryLimit} disabled={busy} placeholder="2Gi" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
					<label class="sub">Memory request<input type="text" bind:value={memoryRequest} disabled={busy} placeholder="512Mi" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
					<label class="sub">CPU limit<input type="text" bind:value={cpuLimit} disabled={busy} placeholder="2" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
					<small class="meta">At most 8Gi memory and 4 CPU.</small>
				</div>
				<div class="actions">
					<button type="button" class="button" onclick={() => (adding = false)} disabled={busy}>Cancel</button>
					<button type="submit" class="button primary" disabled={!canAdd}>{busy ? 'Adding…' : 'Add image'}</button>
				</div>
			</form>
		{:else}
			<div><button type="button" class="button" onclick={startAdd} disabled={busy}>Add an image</button></div>
		{/if}

		<h3>Profile and step resource ceiling</h3>
		{#if ceilingError}
			<p class="error" role="alert">{ceilingError}</p>
		{:else}
			<form class="form" onsubmit={saveCeiling} aria-label="Profile and step resource ceiling">
				<p class="meta">
					The most a profile or a workflow step may raise a pod’s resources to. Project Managers, Org Admins and Workflow Managers set profiles and steps, and anyone who can dispatch or run a workflow launches them, so this keeps one tenant from taking the shared quota. Empty means no ceiling: a profile or step may lower a field but not go above the image’s own. A launch clamps anything above it.
				</p>
				<div class="field resources">
					<label class="sub">Memory limit<input type="text" bind:value={ceilingLimit} disabled={busy} placeholder="no ceiling" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
					<label class="sub">Memory request<input type="text" bind:value={ceilingRequest} disabled={busy} placeholder="no ceiling" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
					<label class="sub">CPU limit<input type="text" bind:value={ceilingCpu} disabled={busy} placeholder="no ceiling" autocomplete="off" autocapitalize="off" spellcheck="false" /></label>
					<small class="meta">At most 8Gi memory and 4 CPU.</small>
				</div>
				<div class="actions">
					<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : 'Save ceiling'}</button>
				</div>
			</form>
		{/if}

		<h3>Changes</h3>
		{#if auditError}
			<p class="error" role="alert">{auditError}</p>
		{:else if audit.length === 0}
			<p class="meta">No changes yet.</p>
		{:else}
			<ul class="audit" aria-label="Catalog changes">
				{#each audit as ev (ev.id)}
					<li>
						<span class="meta"><time datetime={ev.at}>{when(ev.at)}</time> {ev.actor}</span>
						<span><strong>{ev.action}</strong> {ev.subject}</span>
						{#if ev.detail}<code class="ref">{ev.detail}</code>{/if}
					</li>
				{/each}
			</ul>
		{/if}
	{/if}
</div>

<style>
	.images {
		display: grid;
		gap: var(--space-m);
		min-width: 0;
		max-width: 52rem;
	}

	.lede,
	.meta {
		margin: 0;
		color: var(--ink-dim);
	}

	.meta {
		font-size: var(--text-s);
	}

	.error {
		margin: 0;
		color: var(--red);
	}

	.notice {
		margin: 0;
		color: var(--tone-green);
	}

	h3 {
		margin: var(--space-s) 0 0;
		font-size: 1rem;
	}

	.rows,
	.audit {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
		min-width: 0;
	}

	.row,
	.box {
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		background: var(--surface);
		min-width: 0;
	}

	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s);
	}

	.main {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xs) var(--space-s);
		flex: 1 1 16rem;
		min-width: 0;
	}

	.main > *,
	.audit li > * {
		min-width: 0;
		max-width: 100%;
		overflow-wrap: anywhere;
	}

	.wide,
	.ref {
		flex-basis: 100%;
	}

	.name {
		font-weight: var(--font-semibold);
	}

	.ref {
		font-family: var(--font-mono);
		font-size: var(--text-s);
		overflow-wrap: anywhere;
		word-break: break-all;
	}

	.badge {
		font-size: var(--text-s);
		padding: 0 var(--space-xs);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s);
	}

	.audit li {
		display: grid;
		gap: 0.1rem;
		padding: var(--space-xs) 0;
		border-bottom: 1px solid var(--border);
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		gap: var(--space-xs);
	}

	.actions :global(.button) {
		min-height: 44px;
	}

	.form {
		display: grid;
		gap: var(--space-s);
		flex: 1 1 100%;
		min-width: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs);
		min-width: 0;
	}

	.sub {
		display: grid;
		gap: var(--space-xs);
		font-weight: normal;
	}

	.field > span,
	.field > label {
		font-weight: var(--font-semibold);
	}

	input[type='text'],
	textarea {
		font: inherit;
		color: inherit;
		box-sizing: border-box;
		width: 100%;
		min-height: 44px;
	}

	input:focus-visible,
	textarea:focus-visible,
	[tabindex='-1']:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 2px;
	}

	/* A phone: fields at 16px so iOS does not zoom on focus; rows stack. */
	@media (max-width: 640px) {
		input[type='text'],
		textarea {
			font-size: 1rem;
		}

		.row {
			flex-direction: column;
			align-items: stretch;
		}

		.main {
			flex: 0 0 auto;
		}
	}
</style>
