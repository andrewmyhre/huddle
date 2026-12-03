<script lang="ts">
	import { onMount } from 'svelte';
	import {
		listProjectProviders,
		patchProject,
		problemText,
		ApiError,
		type Project,
		type ProjectDefault,
		type ProjectProviderChoices
	} from '$lib/api';

	/**
	 * The Default section of a project's settings (IMM-2180): the provider and
	 * model a session started without naming them uses. The choices come
	 * from GET .../providers, the same list a client sees, so only what the
	 * project may use can be picked. Saving and resetting (clearing, so the project inherits again) are PATCHes of the
	 * project (Projects: Patch); the API is the authority, so a refusal is
	 * shown as it explains it.
	 */
	let {
		projectID,
		current: initial,
		onSaved
	}: { projectID: string; current: ProjectDefault | null; onSaved?: (p: Project) => void } = $props();

	// The stored default, kept here so a save shows at once.
	// svelte-ignore state_referenced_locally
	let current = $state<ProjectDefault | null>(initial);
	let choices = $state<ProjectProviderChoices | null>(null);
	let loading = $state(true);
	let loadError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);

	let providerID = $state('');
	let model = $state('');

	const chosen = $derived(choices?.providers.find((p) => p.id === providerID) ?? null);
	// The chosen provider's models are exactly what may be used. The stored
	// default's model is added should the list not name it, so the form shows
	// the default as it is, marked as one that cannot be saved.
	const offered = $derived(chosen !== null && chosen.models.includes(model));
	const modelOptions = $derived(
		chosen === null
			? []
			: model !== '' && !chosen.models.includes(model)
				? [model, ...chosen.models]
				: chosen.models
	);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 403) return text !== '' ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	// The form starts on the stored default when it is still a choice. With
	// none of its own (IMM-2789) it starts on the one inherited from the
	// organization or the install, as the server names it.
	function resetForm() {
		const inherited = current === null && choices?.default_source !== 'project' ? (choices?.default ?? null) : null;
		const d = current ?? inherited;
		const p = d?.provider_id ? choices?.providers.find((c) => c.id === d.provider_id) : undefined;
		providerID = p?.id ?? '';
		model = p && d ? d.model : '';
	}

	async function load() {
		loading = true;
		loadError = null;
		try {
			choices = await listProjectProviders(undefined, projectID);
			resetForm();
		} catch (e) {
			choices = null;
			loadError =
				e instanceof ApiError && e.status === 403
					? 'Choosing a default needs permission to start sessions in this project.'
					: 'Could not load the providers this project may use. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	// A new provider's models replace the old one's; keep the model only if
	// the new provider offers it, and choose none when it offers none.
	function pickProvider(id: string) {
		providerID = id;
		const p = choices?.providers.find((c) => c.id === id);
		if (p && !p.models.includes(model)) model = p.models[0] ?? '';
	}

	async function save(next: { provider_id: string; model: string } | null) {
		busy = true;
		actionError = null;
		try {
			const project = await patchProject(undefined, projectID, { default: next });
			current = project.default;
			onSaved?.(project);
			await load();
		} catch (e) {
			actionError = describe(e);
		} finally {
			busy = false;
		}
	}

	function submit(e: SubmitEvent) {
		e.preventDefault();
		if (providerID === '' || !offered) return;
		save({ provider_id: providerID, model: model.trim() });
	}

	/** One line about the stored default, naming the provider when it is a choice. */
	function summary(d: ProjectDefault | null): string {
		if (d === null) {
			return choices?.default_source === 'organization' || choices?.default_source === 'install'
				? 'No default of its own: this project inherits the one below.'
				: 'No default. A session must name its provider and model.';
		}
		if (d.provider_id === null) return `The default provider was deleted (its model was ${d.model}). Choose a new default or clear it.`;
		const name = choices?.providers.find((p) => p.id === d.provider_id)?.name ?? d.provider_id;
		return `${name}, ${d.model}`;
	}

	// Where the default a session uses comes from (IMM-2731): the server's
	// answer, from the same order a create reads, never worked out here.
	const SOURCE_LABELS = { project: 'this project', organization: "the organization's default", install: "the install's default" } as const;
	const effective = $derived.by(() => {
		const source = choices?.default_source ?? null;
		if (choices === null) return null;
		if (source === null) return 'No tier has a default: not this project, its organization or the install.';
		const d = choices.default;
		if (source === 'subscription') {
			// IMM-2959: the viewer's own setting, not the project's. default is what a launch on a provider falls back to.
			const name = d ? (choices.providers.find((p) => p.id === d.provider_id)?.name ?? d.provider_id) : null;
			return `A session you start uses your own Claude subscription, by your personal setting (Account, Subscriptions). ${name ? `Without it: ${name}, ${d?.model}.` : 'Without it, no tier has a usable default.'}`;
		}
		if (d === null) {
			return source === 'project'
				? null
				: `A session uses ${SOURCE_LABELS[source]}, but its provider was deleted or this project may not use it, so a session that relies on it is refused.`;
		}
		const name = choices.providers.find((p) => p.id === d.provider_id)?.name ?? d.provider_id;
		return source === 'project'
			? `A session uses this project's own default: ${name}, ${d.model}.`
			: `A session uses ${SOURCE_LABELS[source]}: ${name}, ${d.model}. A default set here overrides it.`;
	});

	// The stored default is set but the list does not mark it: the project
	// may no longer use it.
	const stale = $derived(
		current !== null && current.provider_id !== null && choices !== null && choices.default === null
	);
	// Stale only because its provider's models could not be listed right
	// now (an empty list): that may pass, so it is said so.
	const unlistedNow = $derived(
		stale && (choices?.providers.find((p) => p.id === current?.provider_id)?.models.length ?? -1) === 0
	);
</script>

<section class="default" aria-labelledby="default-heading">
	<h2 id="default-heading">Default provider and model</h2>
	<p class="lede">
		A session started without naming a provider and model uses these, so a client does not have to know them.
	</p>

	<p class="current" data-testid="default-summary">{summary(current)}</p>
	{#if effective}
		<p class="current" data-testid="default-source">{effective}</p>
	{/if}
	{#if unlistedNow}
		<p class="error" role="alert">
			Huddle could not list the default provider's models right now, so a session that relies on the default is refused until it can. Try again later, or choose another default.
		</p>
	{:else if stale}
		<p class="error" role="alert">
			This project may no longer use its default, so a session that relies on it is refused. Choose another or clear it.
		</p>
	{/if}

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}

	{#if loading}
		<p role="status">Loading providers…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else if choices && choices.providers.length === 0}
		<p class="empty">This project may use no provider, so it cannot have a default.</p>
	{:else if choices}
		<form class="pick" onsubmit={submit} aria-label="Set the default">
			<div class="field">
				<label for="default-provider">Provider</label>
				<select id="default-provider" value={providerID} onchange={(e) => pickProvider((e.currentTarget as HTMLSelectElement).value)}>
					<option value="" disabled>Choose a provider</option>
					{#each choices.providers as p (p.id)}
						<option value={p.id}>{p.name}{p.tier === 'install' ? ' (install)' : ''}</option>
					{/each}
				</select>
			</div>
			{#if chosen}
				<div class="field">
					<label for="default-model">Model</label>
					{#if modelOptions.length > 0}
						<select id="default-model" value={model} onchange={(e) => (model = (e.currentTarget as HTMLSelectElement).value)}>
							{#each modelOptions as m (m)}
								<option value={m}>{chosen.models.includes(m) ? m : `${m} (not available)`}</option>
							{/each}
						</select>
					{/if}
					{#if chosen.models.length === 0}
						<p class="field-note">Huddle could not list this provider's models right now, so none can be chosen. Try again later.</p>
					{:else if model !== '' && !offered}
						<p class="field-note stale-model">{model} is not one of this provider's models now. Choose another.</p>
					{/if}
				</div>
			{/if}
			<div class="actions">
				<button type="submit" class="button primary" disabled={busy || providerID === '' || !offered}>
					{busy ? 'Saving…' : 'Save default'}
				</button>
				{#if current !== null}
					<button type="button" class="button" onclick={() => save(null)} disabled={busy}>Reset to default</button>
				{/if}
			</div>
		</form>
	{/if}
</section>

<style>
	.default {
		display: grid;
		gap: var(--space-m);
		max-width: 44rem;
		min-width: 0;
	}

	h2 {
		margin: 0;
	}

	.lede,
	.empty,
	.field-note {
		margin: 0;
		color: var(--ink-dim);
	}

	.field-note {
		font-size: var(--text-s);
	}

	.current {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.pick {
		display: grid;
		gap: var(--space-m);
	}

	.field {
		display: grid;
		gap: var(--space-xs);
		min-width: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.field select {
		font: inherit;
		min-height: 44px;
		box-sizing: border-box;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}
</style>
