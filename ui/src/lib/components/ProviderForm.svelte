<script lang="ts">
	import {
		PROVIDER_KINDS,
		PROVIDER_KIND_LABELS,
		type Provider,
		type ModelCapability,
		type CreateProviderInput,
		type PatchProviderInput
	} from '$lib/api';

	/**
	 * A form for one provider. In `add` mode it builds a CreateProviderInput; in
	 * `edit` mode a PatchProviderInput. It never calls the API itself: on submit
	 * it hands the shaped payload to `onSubmit`, which the page uses to create
	 * or patch.
	 *
	 * The credential is write-only. It is never pre-filled from the server (a
	 * provider's stored credential cannot be read back), so `edit` shows only
	 * whether one is "set" or "not set", with Replace (reveal an empty field to
	 * type a new value) and Clear (send null) actions.
	 */
	let {
		mode,
		existing,
		availableModels = [],
		capabilities = [],
		onSubmit,
		busy = false
	}: {
		mode: 'add' | 'edit';
		existing?: Provider;
		// The model ids the upstream lists, offered as suggestions. The page
		// fetches these with listProviderModels (only meaningful in edit mode);
		// this form never calls the API itself.
		availableModels?: string[];
		// What each model takes as input (IMM-2718), detected from the provider and
		// shown read-only. The page fetches it with detect on; empty in add mode.
		capabilities?: ModelCapability[];
		onSubmit: (payload: CreateProviderInput | PatchProviderInput) => void;
		busy?: boolean;
	} = $props();

	// The form is mounted fresh for each add/edit session. `existing` is present
	// only in edit mode and supplies the initial values; in add mode it is
	// undefined and the fields start empty (kind defaults to anthropic_api_key).
	// The kind is fixed on edit: the API does not accept changing it, so the form
	// shows it but never sends it, and hides the selector.
	// `existing` is present only in edit mode and supplies the initial values (in
	// add mode the fields start empty, kind defaulting to anthropic_api_key). The
	// seed functions are closures so the `existing` read isn't a captured initial
	// value; the writable state below tracks only user edits after that.
	const seedKind = () => existing?.kind ?? 'anthropic_api_key';
	const seedName = () => existing?.name ?? '';
	const seedBase = () => existing?.base_url ?? '';
	// The stored limit, null when the provider has none (unlimited). The
	// number-input binding hands back a number or null, so the state matches.
	const seedLimit = () => existing?.concurrency_limit ?? null;
	// The stored run cap (IMM-2201) in minutes, null when there is none (the
	// default). The API takes seconds.
	const seedRunCap = () => (existing?.run_cap_seconds != null ? existing.run_cap_seconds / 60 : null);
	// The stored allowed models (empty = none chosen, so every model allowed). A copy, so editing the
	// chips never aliases the provider's own array.
	const seedModels = () => (existing?.allowed_models ?? []).slice();

	let kind = $state(seedKind());

	let name = $state(seedName());
	let base_url = $state(seedBase());
	// A number, or null for an empty field (unlimited); shaped straight into
	// the payload.
	let limit = $state<number | null>(seedLimit());
	// Minutes, or null for an empty field (no cap).
	let runCapMinutes = $state<number | null>(seedRunCap());
	// The allowed models as a chip list; empty means every model is allowed.
	let models = $state<string[]>(seedModels());
	// The model id being typed, committed to a chip on Enter/comma or Add.
	let modelDraft = $state('');

	// The typed credential. Always starts empty, whether adding or editing: an
	// existing one is never shown here, only summarised as set / not set.
	let credential = $state('');
	// Edit-only: whether to reveal the Replace field or drop the stored value.
	let replaceOpen = $state(false);
	let cleared = $state(false);

	/**
	 * Edit-only: the base URL was changed while a credential is stored and no
	 * new one is being sent. The API then clears the stored credential
	 * (IMM-2242), so the form says so before Save rather than after.
	 */
	const clearsCredential = $derived(
		!!existing?.credential_set &&
			base_url.trim() !== '' &&
			base_url.trim() !== existing.base_url &&
			credential.trim() === '' &&
			!cleared
	);

	/** The set / not set line for edit. Never reads a stored value back. */
	const credentialStatus = $derived(
		cleared ? 'not set' : credential !== '' ? 'set' : clearsCredential ? 'not set' : existing?.credential_set ? 'set' : 'not set'
	);

	const submitLabel = $derived(existing ? 'Save' : 'Add provider');

	/** Replace the stored credential by revealing a fresh, empty field. */
	function openReplace() {
		replaceOpen = true;
		cleared = false;
		credential = '';
	}

	/** Drop the stored credential; the patch then sends a null for it. */
	function clearCredential() {
		replaceOpen = false;
		cleared = true;
		credential = '';
	}

	/** Commit the typed model id (Enter, comma, or Add) to a chip, deduped. */
	function commitModel() {
		const m = modelDraft.trim();
		if (m !== '' && !models.includes(m)) models = [...models, m];
		modelDraft = '';
	}

	/** Drop one chip. */
	function removeModel(m: string) {
		models = models.filter((x) => x !== m);
	}

	/** Enter or comma commits the drafted model id. */
	function onModelKeydown(e: KeyboardEvent) {
		if (e.key === 'Enter' || e.key === ',') {
			e.preventDefault();
			commitModel();
		}
	}

	/** The run cap field in seconds, null when blank (no cap). */
	function runCapSeconds(): number | null {
		return runCapMinutes != null && Number.isFinite(runCapMinutes) ? Math.round(runCapMinutes * 60) : null;
	}

	/** Shape the payload for this mode, including the credential rules. */
	function buildPayload(): CreateProviderInput | PatchProviderInput {
		if (mode === 'add') {
			const body: CreateProviderInput = { name: name.trim(), kind };
			if (base_url.trim() !== '') body.base_url = base_url.trim();
			// A credential is only sent when one was typed.
			if (credential.trim() !== '') body.credential = credential.trim();
			// Blank (null) means unlimited: omit the field, and the API stores
			// no limit.
			if (limit != null && Number.isFinite(limit)) body.concurrency_limit = limit;
			// Blank means no run cap, the default: omit it.
			const capSeconds = runCapSeconds();
			if (capSeconds != null) body.run_cap_seconds = capSeconds;
			// Only the listed models can be used. An empty list allows none, the
			// same as omitting the field, so it is omitted.
			if (models.length > 0) body.allowed_models = models;
			return body;
		}

		const body: PatchProviderInput = { name: name.trim() };
		// Omit base_url when empty so the stored value is kept (an empty string
		// is not a valid URL and the API would reject it).
		if (base_url.trim() !== '') body.base_url = base_url.trim();
		// Omit credential to keep it, null to clear it, a string to replace it.
		if (cleared) body.credential = null;
		else if (credential.trim() !== '') body.credential = credential.trim();
		// The field starts at the stored value (null when unlimited): a number
		// replaces it, and blank clears it back to unlimited (null).
		body.concurrency_limit = limit != null && Number.isFinite(limit) ? limit : null;
		// Likewise the run cap: minutes replace it, blank clears it (no cap).
		body.run_cap_seconds = runCapSeconds();
		// Starts at the stored list: a non-empty list replaces it, and an empty
		// one clears it (null), which allows every model.
		body.allowed_models = models.length > 0 ? models : null;
		return body;
	}

	function onKindChange(e: Event) {
		// Read select.value directly: the test DOM (happy-dom) does not implement
		// :checked for <option> elements, which bind:value on <select> relies on.
		// <select value> reads fine, so mirror it into kind here.
		kind = (e.currentTarget as HTMLSelectElement).value as Provider['kind'];
	}

	function handleSubmit(e: Event) {
		e.preventDefault();
		onSubmit(buildPayload());
	}
</script>

<form class="provider-form" onsubmit={handleSubmit}>
	<div class="field">
		<label for="pf-name">Name</label>
		<input id="pf-name" type="text" bind:value={name} placeholder="My provider" autocomplete="off" disabled={busy} required />
	</div>

	<div class="field">
		<label for="pf-kind">Kind</label>
		{#if mode === 'add'}
			<select id="pf-kind" disabled={busy} onchange={onKindChange}>
				{#each PROVIDER_KINDS as k (k)}
					<option value={k}>{PROVIDER_KIND_LABELS[k]}</option>
				{/each}
			</select>
		{:else}
			<p class="field-note">{PROVIDER_KIND_LABELS[kind]}</p>
		{/if}
	</div>

	<div class="field">
		<label for="pf-base">Base URL</label>
		<input
			id="pf-base"
			type="text"
			bind:value={base_url}
			placeholder="Required except for Anthropic and DeepSeek"
			autocomplete="off"
			aria-describedby={clearsCredential ? 'pf-base-warning' : undefined}
			disabled={busy}
		/>
		{#if clearsCredential}
			<p id="pf-base-warning" class="field-warning" role="status">
				Saving this base URL clears the stored credential, so a key is never sent to the new address. Enter a new credential below to keep one.
			</p>
		{/if}
	</div>

	<div class="field">
		<label for="pf-limit">Concurrency limit</label>
		<input
			id="pf-limit"
			type="number"
			min="1"
			step="1"
			inputmode="numeric"
			bind:value={limit}
			placeholder="Blank = unlimited"
			autocomplete="off"
			disabled={busy}
		/>
		<p class="field-note">Max requests in flight at once; leave blank for unlimited.</p>
	</div>

	<div class="field">
		<label for="pf-runcap">Run cap (minutes)</label>
		<input
			id="pf-runcap"
			type="number"
			min="1"
			step="any"
			inputmode="decimal"
			bind:value={runCapMinutes}
			placeholder="Blank = no cap"
			autocomplete="off"
			disabled={busy}
		/>
		<p class="field-note">The longest one session turn may run on this provider before it is stopped; leave blank for no cap. Applies from a session's next launch.</p>
	</div>

	{#if mode === 'edit'}
		<div class="field" data-testid="model-capabilities">
			<span class="label">Model input support</span>
			{#if capabilities.length > 0}
				<ul class="caps">
					{#each capabilities as c (c.model)}
						<li data-testid="cap-{c.model}">
							<span class="cap-model">{c.model}</span>
							<span class="cap-flag cap-{c.images}">Images: {c.images}</span>
							<span class="cap-flag cap-{c.pdfs}">PDFs: {c.pdfs}</span>
						</li>
					{/each}
				</ul>
			{/if}
			<p class="field-note">
				Detected from the provider, so there is nothing to set. Where a model takes no images or PDFs they reach it as files.
				Unknown means the provider does not say (or, on llama-swap, the model is not running and asking would load it); it is learned when the model is first used.
			</p>
		</div>
	{/if}

	<div class="field">
		<label for="pf-models">Allowed models</label>
		{#if models.length > 0}
			<ul class="chips">
				{#each models as m (m)}
					<li class="chip">
						{m}
						<button
							type="button"
							class="chip-remove"
							aria-label="Remove {m}"
							onclick={() => removeModel(m)}
							disabled={busy}
						>
							&times;
						</button>
					</li>
				{/each}
			</ul>
		{/if}
		<div class="model-input-row">
			<input
				id="pf-models"
				type="text"
				list="pf-model-list"
				bind:value={modelDraft}
				placeholder="Add a model id (e.g. gpt-4o)"
				autocomplete="off"
				disabled={busy}
				onkeydown={onModelKeydown}
			/>
			<button type="button" class="button" onclick={commitModel} disabled={busy}>
				Add model
			</button>
		</div>
		{#if availableModels.length > 0}
			<datalist id="pf-model-list">
				{#each availableModels as m (m)}
					<option value={m}></option>
				{/each}
			</datalist>
		{/if}
		<p class="field-note">Only the models you choose can be used. Leave it empty to allow every model.</p>
	</div>

	<div class="field">
		{#if mode === 'add'}
			<label for="pf-credential">Credential</label>
			<input
				id="pf-credential"
				type="password"
				bind:value={credential}
				placeholder="API key"
				autocomplete="new-password"
				disabled={busy}
			/>
		{:else}
			<span class="credential-head">
				<strong class="credential-label">Credential</strong>
				<span class="credential-status" role="status">{credentialStatus}</span>
			</span>
			<div class="credential-actions">
				<button type="button" class="button" onclick={openReplace} disabled={busy}>Replace</button>
				<button type="button" class="button" onclick={clearCredential} disabled={busy}>Clear</button>
			</div>
			<!-- Revealed only on Replace, and always starts empty. -->
			{#if replaceOpen}
				<label for="pf-credential">New credential</label>
				<input
					id="pf-credential"
					type="password"
					bind:value={credential}
					placeholder="Enter a new credential"
					autocomplete="new-password"
					disabled={busy}
				/>
			{/if}
		{/if}
	</div>

	{#if busy}
		<p class="form-busy" role="status">Saving…</p>
	{/if}

	<button type="submit" class="button primary" disabled={busy}>{submitLabel}</button>
</form>

<style>
	.provider-form {
		display: grid;
		gap: var(--space-m);
		max-width: 32rem;
	}

	.field {
		display: grid;
		gap: var(--space-xs);
	}

	.field label,
	.credential-label {
		font-size: var(--text-s);
		font-weight: var(--font-medium);
	}

	.field-warning {
		margin: 0;
		padding: var(--space-xs) var(--space-s);
		border: 1px solid var(--red);
		border-radius: var(--radius-m);
		color: var(--ink);
		font-size: var(--text-s);
	}

	.field-note {
		margin: 0;
		color: var(--ink-dim);
	}

	.credential-head {
		display: inline-flex;
		align-items: baseline;
		gap: var(--space-s);
	}

	.credential-status {
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.credential-actions {
		display: inline-flex;
		gap: var(--space-xs);
	}

	.label {
		font-weight: 600;
	}

	.caps {
		display: flex;
		flex-direction: column;
		gap: var(--space-xxs);
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.caps li {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xxs) var(--space-s);
	}

	.cap-model {
		overflow-wrap: anywhere;
		min-width: 0;
	}

	.cap-flag {
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	.cap-flag.cap-yes {
		color: var(--ink);
	}

	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xxs);
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.chip {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xxs);
		padding: var(--space-xxs) var(--space-s);
		border: var(--edge-control) solid var(--border);
		border-radius: 999px;
		background: var(--surface);
	}

	.chip-remove {
		all: unset;
		cursor: pointer;
		font-size: 1.1em;
		line-height: 1;
		color: var(--ink-dim);
		padding: 0 var(--space-xxs);
	}

	.chip-remove:hover {
		color: var(--ink);
	}

	.model-input-row {
		display: flex;
		gap: var(--space-xs);
	}

	.model-input-row input {
		flex: 1;
	}
</style>