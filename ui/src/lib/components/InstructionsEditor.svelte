<script lang="ts">
	import { onMount } from 'svelte';
	import { problemText, ApiError, PROJECT_INSTRUCTIONS_MAX_BYTES } from '$lib/api';

	/**
	 * The editor behind the Instructions section of a project's settings
	 * (IMM-2566) and of an organization's (IMM-2567): the text every new
	 * session's agent gets in its system prompt, the role an AGENTS.md or
	 * a CLAUDE.md plays. The two differ only in where the text is loaded and
	 * saved and in what the lede says. The API is the authority, so a refusal
	 * is shown as it explains it. A change applies from a session's next
	 * launch, not to a running harness.
	 */
	let {
		load: fetchText,
		save: storeText,
		lede
	}: {
		load: () => Promise<{ body: string; organization_instructions?: string }>;
		save: (body: string) => Promise<{ body: string }>;
		lede: string;
	} = $props();

	// The organization's text, shown read-only above the editor on a project's page.
	let inherited = $state('');
	let stored = $state('');
	let text = $state('');
	let loading = $state(true);
	let loadError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let saved = $state(false);
	let busy = $state(false);

	// The server counts bytes of UTF-8, not characters.
	const bytes = $derived(new TextEncoder().encode(text).length);
	const tooLong = $derived(bytes > PROJECT_INSTRUCTIONS_MAX_BYTES);
	const dirty = $derived(text !== stored);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const detail = problemText(e.problem);
			if (e.status === 403) return detail !== '' ? `You do not have permission to do that: ${detail}` : 'You do not have permission to do that.';
			if (detail !== '') return detail;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function load() {
		loading = true;
		loadError = null;
		try {
			const got = await fetchText();
			stored = got.body;
			text = got.body;
			inherited = got.organization_instructions ?? '';
		} catch (e) {
			loadError = describe(e);
		} finally {
			loading = false;
		}
	}

	onMount(load);

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (busy || tooLong || !dirty) return;
		busy = true;
		actionError = null;
		saved = false;
		try {
			const got = await storeText(text);
			stored = got.body;
			text = got.body;
			saved = true;
		} catch (err) {
			actionError = describe(err);
		} finally {
			busy = false;
		}
	}
</script>

<section class="instructions" aria-labelledby="instructions-heading">
	<h2 id="instructions-heading">Agent instructions</h2>
	<p class="lede">{lede}</p>

	{#if loading}
		<p role="status">Loading…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else}
		{#if inherited !== ''}
			<section class="inherited" aria-labelledby="inherited-heading">
				<h3 id="inherited-heading">From the organization (read-only)</h3>
				<p class="count">Every agent in this project gets this first, then the text below. Only an organization admin can change it.</p>
				<pre data-testid="inherited-text">{inherited}</pre>
			</section>
		{/if}
		<form onsubmit={save} aria-label="Agent instructions">
			<label for="instructions-text">Instructions</label>
			<textarea id="instructions-text" bind:value={text} rows="14" spellcheck="true" disabled={busy}></textarea>
			<p class="count" class:over={tooLong} data-testid="instructions-count">
				{bytes.toLocaleString('en-US')} of {PROJECT_INSTRUCTIONS_MAX_BYTES.toLocaleString('en-US')} bytes{tooLong ? ': too long to save' : ''}
			</p>
			{#if actionError}
				<p class="error" role="alert">{actionError}</p>
			{:else if saved && !dirty}
				<p role="status">Saved. It applies from each session's next start or resume.</p>
			{/if}
			<div class="actions">
				<button type="submit" class="button primary" disabled={busy || tooLong || !dirty}>{busy ? 'Saving…' : 'Save instructions'}</button>
				<button type="button" class="button" disabled={busy || !dirty} onclick={() => (text = stored)}>Discard changes</button>
			</div>
		</form>
	{/if}
</section>

<style>
	.instructions {
		display: grid;
		gap: var(--space-m);
		max-width: 44rem;
		min-width: 0;
	}

	h2 {
		margin: 0;
	}

	.lede,
	.count {
		margin: 0;
		color: var(--ink-dim);
	}

	.count {
		font-size: var(--text-s);
	}

	.count.over,
	.error {
		color: var(--tone-red);
	}

	.error {
		margin: 0;
	}

	h3 {
		margin: 0;
		font-size: var(--text-m);
	}

	.inherited {
		display: grid;
		gap: var(--space-xs);
	}

	pre {
		margin: 0;
		padding: 8px 10px;
		max-height: 14rem;
		overflow: auto;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink-dim);
		font: inherit;
	}

	form {
		display: grid;
		gap: var(--space-s);
	}

	label {
		font-weight: var(--font-semibold);
	}

	textarea {
		font: inherit;
		width: 100%;
		box-sizing: border-box;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		resize: vertical;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}
</style>
