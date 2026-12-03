<script lang="ts">
	import { onMount } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import {
		listProjectSecrets,
		setProjectSecret,
		deleteProjectSecret,
		listProjectSecretAudit,
		problemText,
		ApiError,
		type ProjectSecret,
		type ProjectAuditEvent
	} from '$lib/api';

	/**
	 * A project's secrets (IMM-2461, ADR 0002): environment variables every
	 * session launched in the project receives. Self-contained, so the
	 * edit page's Secrets tab (IMM-2459) mounts it as it is.
	 *
	 * Values are write-only. One is typed into a password field, sent once,
	 * and cleared from this component's state as soon as the server has it;
	 * nothing here shows, keeps or logs one, and the list and the audit show
	 * names only. The API is the authority on who may do what (Secrets: Create,
	 * Patch, Delete), so a 403 is shown like any refusal.
	 */
	let { projectID }: { projectID: string } = $props();

	// The same rule the API checks (secretNamePattern in server/projectsecrets.go).
	const NAME_PATTERN = '[A-Z_][A-Z0-9_]{0,63}';
	const MAX_VALUE = 8192;

	let secrets: ProjectSecret[] = $state([]);
	let events: ProjectAuditEvent[] = $state([]);
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);

	let name = $state('');
	let value = $state('');
	// Set when the form replaces an existing secret's value.
	let replacing: string | null = $state(null);
	let confirmReplace = $state(false);
	let toDelete: ProjectSecret | null = $state(null);
	// The value is masked unless the owner presses Show. Off again after every save.
	let revealed = $state(false);
	const chars = $derived([...value].length);
	const lines = $derived(value === '' ? 0 : value.split(/\r\n|\r|\n/).length);
	const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;

	const exists = (n: string) => secrets.some((s) => s.name === n);

	function describe(e: unknown, what: string): string {
		if (e instanceof ApiError) {
			if (e.status === 403) return `You do not have permission to ${what} this project’s secrets.`;
			if (e.status === 404) return 'That secret is already gone.';
			const text = problemText(e.problem);
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load() {
		loading = true;
		listError = null;
		try {
			const [s, a] = await Promise.all([listProjectSecrets(undefined, projectID), listProjectSecretAudit(undefined, projectID)]);
			secrets = s;
			events = a;
		} catch (e) {
			secrets = [];
			events = [];
			listError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this project’s secrets.'
					: 'Could not load the secrets. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	function startReplace(s: ProjectSecret) {
		replacing = s.name;
		name = s.name;
		value = '';
		actionError = null;
		notice = null;
	}

	function resetForm() {
		revealed = false;
		replacing = null;
		confirmReplace = false;
		name = '';
		value = '';
	}

	function submit(event: SubmitEvent) {
		event.preventDefault();
		actionError = null;
		notice = null;
		const n = name.trim();
		if (!new RegExp(`^${NAME_PATTERN}$`).test(n)) {
			actionError = 'A name is upper-case letters, digits and underscores, not starting with a digit.';
			return;
		}
		if (value === '') {
			actionError = 'Enter a value.';
			return;
		}
		if (new TextEncoder().encode(value).length > MAX_VALUE) {
			actionError = `The value is longer than ${MAX_VALUE} bytes.`;
			return;
		}
		name = n;
		// Replacing a value destroys the old one, so it asks first.
		if (exists(n)) {
			confirmReplace = true;
			return;
		}
		void send();
	}

	async function send() {
		const n = name;
		busy = true;
		try {
			const { created } = await setProjectSecret(undefined, projectID, n, value);
			resetForm();
			notice = `${n} ${created ? 'saved' : 'replaced'}. Sessions started from now on get it; running ones keep what they started with.`;
			await load();
		} catch (e) {
			confirmReplace = false;
			actionError = describe(e, 'change');
		} finally {
			busy = false;
		}
	}

	async function confirmDelete() {
		const target = toDelete;
		if (!target) return;
		busy = true;
		actionError = null;
		notice = null;
		try {
			await deleteProjectSecret(undefined, projectID, target.name);
			toDelete = null;
			if (replacing === target.name) resetForm();
			notice = `${target.name} deleted. Running sessions keep the value they started with.`;
			await load();
		} catch (e) {
			actionError = describe(e, 'delete');
			toDelete = null;
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	function when(s: string): string {
		return new Date(s).toLocaleString(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
	}

	const verbs: Record<string, string> = { set: 'set', replace: 'replaced', delete: 'deleted' };
</script>

<section class="secrets" aria-labelledby="secrets-heading">
	<h2 id="secrets-heading">Secrets</h2>
	<p class="lede">
		Each secret is an environment variable every session started in this project receives, such as a service’s
		URL or API key. Values are write-only: once saved they cannot be read back, only replaced or deleted.
	</p>
	<p class="disclosure" role="note">
		<strong>A secret given to this project’s agent is disclosed to everyone in the project and to its model provider.</strong>
		The agent can print it, write it to the project’s files or send it anywhere it can reach. Huddle hides the exact value
		in transcripts and logs, but not an encoded copy. Only add keys the project’s members may hold.
	</p>

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading secrets…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if secrets.length === 0}
		<p class="empty">No secrets yet.</p>
	{:else}
		<ul class="list" aria-label="Secrets">
			{#each secrets as s (s.name)}
				<li class="row">
					<div class="row-main">
						<code class="name">{s.name}</code>
						<span class="meta">Set {when(s.updated_at)}</span>
					</div>
					<div class="row-actions">
						<button type="button" class="button" onclick={() => startReplace(s)} disabled={busy}>Replace</button>
						<button type="button" class="button danger" onclick={() => (toDelete = s)} disabled={busy}>Delete</button>
					</div>
				</li>
			{/each}
		</ul>
	{/if}

	{#if toDelete}
		<ConfirmDialog
			title="Delete {toDelete.name}?"
			confirmLabel="Delete"
			busyLabel="Deleting…"
			{busy}
			oncancel={() => (toDelete = null)}
			onconfirm={confirmDelete}
		>
			<p>Sessions started from now on do not get it. Running ones keep the value they started with.</p>
		</ConfirmDialog>
	{/if}

	{#if confirmReplace}
		<ConfirmDialog
			title="Replace the value of {name}?"
			confirmLabel="Replace"
			busyLabel="Replacing…"
			{busy}
			oncancel={() => (confirmReplace = false)}
			onconfirm={send}
		>
			<p>The old value is gone for good. Sessions started from now on get the new one.</p>
		</ConfirmDialog>
	{/if}

	<form class="set" onsubmit={submit} aria-label={replacing ? `Replace ${replacing}` : 'Add a secret'}>
		<div class="field">
			<label for="secret-name">Secret name</label>
			<input
				id="secret-name"
				type="text"
				bind:value={name}
				required
				maxlength="64"
				pattern={NAME_PATTERN}
				readonly={replacing !== null}
				autocomplete="off"
				autocapitalize="characters"
				spellcheck="false"
			/>
			<p class="field-note">
				Upper-case letters, digits and underscores, such as TV_API_KEY. Names starting HUDDLE_, ANTHROPIC_, CLAUDE_ or
				LD_ are reserved, as are names that change how the harness runs, such as HOME, PATH, NODE_OPTIONS, the proxy and TLS settings and BASH_ENV.
			</p>
		</div>
		<div class="field">
			<label for="secret-value">Secret value</label>
			<!--
				A textarea, not an input: an <input> drops line breaks on paste, which
				would save a PEM key as one line. It is masked with CSS, not type=password
				(which a textarea cannot take), so the value is never shown in clear in
				browsers that support -webkit-text-security (Chromium, Safari).
			-->
			<textarea
				id="secret-value"
				class="secret-value"
				class:revealed
				bind:value
				required
				rows="4"
				autocomplete="off"
				autocapitalize="off"
				spellcheck="false"
				wrap="off"
				data-1p-ignore
				data-lpignore="true"
				aria-describedby="secret-value-count"
			></textarea>
			<div class="value-tools">
				<button type="button" class="button" aria-pressed={revealed} onclick={() => (revealed = !revealed)}>Show</button>
				<p class="field-note" id="secret-value-count" aria-live="polite">{plural(chars, 'character')}, {plural(lines, 'line')}</p>
			</div>
			<p class="field-note">
				Up to 8192 bytes. Line breaks are kept, so a multi-line value such as a PEM key can be pasted whole. A value shorter than
				8 characters is not hidden in transcripts.
			</p>
		</div>
		<div class="form-actions">
			<button type="submit" class="button primary" disabled={busy}>
				{busy && !toDelete ? 'Saving…' : replacing ? 'Replace value' : 'Add secret'}
			</button>
			{#if replacing}
				<button type="button" class="button" onclick={resetForm} disabled={busy}>Cancel</button>
			{/if}
		</div>
	</form>

	{#if !loading && !listError && events.length > 0}
		<h3 class="audit-heading" id="secrets-audit-heading">Recent changes</h3>
		<ul class="list audit" aria-labelledby="secrets-audit-heading">
			{#each events as e (e.id)}
				<li class="meta"><code>{e.subject}</code> {verbs[e.action] ?? e.action} by {e.actor}, {when(e.at)}</li>
			{/each}
		</ul>
	{/if}
</section>

<style>
	.secrets {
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

	.disclosure {
		margin: 0;
		padding: var(--space-s, 0.5rem) var(--space-m, 1rem);
		border-left: 3px solid var(--tone-amber);
		background: var(--surface);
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
		min-width: 0;
	}

	.row-main {
		display: grid;
		gap: 0.15rem;
		min-width: 0;
	}

	.row-actions,
	.form-actions {
		display: flex;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}

	.name {
		overflow-wrap: anywhere;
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

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.field input,
	.field textarea {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
		box-sizing: border-box;
	}

	.field input[readonly] {
		color: var(--ink-dim);
	}

	.field textarea.secret-value {
		font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
		resize: vertical;
		min-height: 6rem;
	}

	/* Masked in every browser unless Show is pressed. Chromium and Safari mask with
	   text-security; a browser without it (Firefox) draws the text transparent, so
	   the caret and selection still show and the paste is visible as a count. */
	.field textarea.secret-value:not(.revealed) {
		-webkit-text-security: disc;
	}

	@supports not (-webkit-text-security: disc) {
		.field textarea.secret-value:not(.revealed) {
			color: transparent;
			caret-color: var(--ink);
		}
	}

	.value-tools {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-s, 0.5rem);
	}

	.value-tools .field-note {
		margin: 0;
	}

	.audit-heading {
		margin: var(--space-s, 0.5rem) 0 0;
		font-size: 1rem;
	}
</style>
