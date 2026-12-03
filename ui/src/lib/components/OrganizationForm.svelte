<script lang="ts">
	import { goto } from '$app/navigation';
	import { createOrganization, problemText, ApiError } from '$lib/api';
	import { organizationHref } from '$lib/routing';
	import { slugFromName, slugProblem, SLUG_MAX } from '$lib/orgSlug';

	/**
	 * Create an organization (IMM-2249, design 2.8): a name, then a slug
	 * derived from it until the user edits the slug. Whoever creates one
	 * becomes its Owner, and lands on its page. The API decides who may:
	 * 403 here means invite-only sign-up with no binding, 409 a taken slug,
	 * 422 a reserved slug or one shaped like an id.
	 */
	let { id = 'org', oncancel, label = 'Create an organization' }: { id?: string; oncancel?: () => void; label?: string } = $props();

	let name = $state('');
	let slug = $state('');
	// Once the user types in the slug field it stops following the name.
	let slugEdited = $state(false);
	let touched = $state(false);
	let busy = $state(false);
	let error: string | null = $state(null);

	const problem = $derived(slugProblem(slug));
	const showProblem = $derived((touched || slugEdited) && slug !== '' && problem !== null);

	function onName() {
		if (!slugEdited) slug = slugFromName(name);
	}

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 409) return 'An organization with that slug already exists. Choose another slug.';
			if (e.status === 422) return text ? `That slug cannot be used: ${text}` : 'That slug cannot be used. Choose another.';
			if (e.status === 403)
				return 'You cannot create an organization here. On this instance an organization owner must add you first.';
			return text || `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function submit(e: SubmitEvent) {
		e.preventDefault();
		touched = true;
		error = null;
		if (name.trim() === '' || problem !== null) return;
		busy = true;
		try {
			const org = await createOrganization(undefined, { name: name.trim(), slug });
			await goto(organizationHref(org));
		} catch (err) {
			error = describe(err);
			busy = false;
		}
	}
</script>

<form class="org-form" onsubmit={submit} aria-label={label} novalidate>
	<div class="field">
		<label for="{id}-name">Name</label>
		<input id="{id}-name" type="text" bind:value={name} oninput={onName} required maxlength="100" autocomplete="off" disabled={busy} />
	</div>
	<div class="field">
		<label for="{id}-slug">Slug</label>
		<input
			id="{id}-slug"
			type="text"
			value={slug}
			oninput={(e) => {
				slug = e.currentTarget.value;
				slugEdited = true;
			}}
			onblur={() => (touched = true)}
			required
			maxlength={SLUG_MAX}
			autocapitalize="none"
			spellcheck="false"
			autocomplete="off"
			aria-invalid={showProblem}
			aria-describedby="{id}-slug-note"
			disabled={busy}
		/>
		<p class="field-note" id="{id}-slug-note">
			Lowercase letters, digits and hyphens, starting with a letter; fixed once created. It is the organization's address:
			/orgs/{slug || 'your-slug'}.
		</p>
		{#if showProblem}
			<p class="field-error" role="alert">{problem}</p>
		{/if}
	</div>
	{#if error}
		<p class="field-error" role="alert">{error}</p>
	{/if}
	<div class="row">
		<button type="submit" class="button primary" disabled={busy}>{busy ? 'Creating…' : 'Create organization'}</button>
		{#if oncancel}
			<button type="button" class="button" onclick={oncancel} disabled={busy}>Cancel</button>
		{/if}
	</div>
</form>

<style>
	.org-form {
		display: grid;
		gap: var(--space-s);
		max-width: 26rem;
		min-width: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xxs);
		min-width: 0;
	}

	.field-note,
	.field-error {
		margin: 0;
		font-size: var(--text-s);
		overflow-wrap: anywhere;
	}

	.field-note {
		color: var(--ink-dim);
	}

	.field-error {
		color: var(--red);
	}

	.row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	input[type='text'] {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: inherit;
		box-sizing: border-box;
		width: 100%;
		min-width: 0;
	}

	input[type='text'][aria-invalid='true'] {
		border-color: var(--red);
	}

	input[type='text']:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: 1px;
	}

	/* 44px targets on a phone. */
	@media (max-width: 520px) {
		input[type='text'],
		.row :global(.button) {
			min-height: 44px;
		}
	}
</style>
