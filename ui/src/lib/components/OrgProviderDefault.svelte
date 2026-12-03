<script lang="ts">
	import { onMount } from 'svelte';
	import {
		getOrganizationDefault,
		listOrganizationProviderModels,
		setOrganizationDefault,
		problemText,
		ApiError,
		type OrganizationDefault,
		type Provider,
		type InheritedProvider
	} from '$lib/api';

	/**
	 * An organization's default provider and model (IMM-2731, over the routes
	 * of IMM-2730): what a session in one of its projects uses when neither the
	 * session nor the project names one, ahead of the install's. It is a pair,
	 * and the provider is one of the organization's own or one it inherits from
	 * the install; each choice says which. A default whose provider was deleted
	 * is shown as that and cleared the way the Admin's install default is: it
	 * is not replaced by the install's, a session is refused until a new one is
	 * set. The API is the authority, so a refusal is shown as it explains it.
	 *
	 * With none of its own, the organization inherits the install's default
	 * (IMM-2789): that choice is shown selected and marked inherited. An
	 * organization default of its own offers "Reset to default",
	 * which clears the organization's own (it does not copy the install's), whenever it has one stored, whatever its value, so
	 * a later change of the install default still flows through.
	 */
	let {
		orgID,
		own,
		inherited,
		canWrite
	}: { orgID: string; own: Provider[]; inherited: InheritedProvider[]; canWrite: boolean } = $props();

	type Choice = { id: string; name: string; tier: 'organization' | 'install'; models: string[] };
	const choices: Choice[] = $derived([
		...own.map((p) => ({ id: p.id, name: p.name, tier: 'organization' as const, models: p.allowed_models })),
		...inherited.map((p) => ({ id: p.id, name: p.name, tier: 'install' as const, models: p.allowed_models }))
	]);

	let current = $state<OrganizationDefault | null>(null);
	let loading = $state(true);
	let loadError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let busy = $state(false);
	let providerID = $state('');
	let model = $state('');

	// What an own provider that allows any model offers upstream, fetched when it is picked (an install provider's list cannot be read here, so it stays typed).
	let upstream: Record<string, string[]> = $state({});
	const chosen = $derived.by(() => {
		const c = choices.find((x) => x.id === providerID);
		if (!c) return null;
		return c.models.length === 0 && (upstream[c.id]?.length ?? 0) > 0 ? { ...c, models: upstream[c.id] } : c;
	});
	const tierLabel = (t: Choice['tier']) => (t === 'install' ? 'install' : 'this organization');

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 403) return text !== '' ? `You do not have permission to do that: ${text}` : 'You do not have permission to do that.';
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	// The install default this organization inherits, and whether it has a default of its own.
	const hasOwn = $derived(current !== null && current.model !== null);
	/** What the form shows selected: the organization's own, else the install's it inherits. */
	function reset(d: OrganizationDefault | null) {
		const shown = d !== null && d.model === null ? d.install_default : d;
		const c = shown?.provider_id ? choices.find((x) => x.id === shown.provider_id) : undefined;
		providerID = c?.id ?? '';
		model = c && shown?.model ? shown.model : '';
	}

	onMount(async () => {
		try {
			current = await getOrganizationDefault(undefined, orgID);
			reset(current);
		} catch (e) {
			loadError = describe(e);
		} finally {
			loading = false;
		}
	});

	async function pickProvider(id: string) {
		providerID = id;
		const c = choices.find((x) => x.id === id);
		model = c && c.models.length > 0 ? (c.models.includes(model) ? model : c.models[0]) : '';
		if (c && c.tier === 'organization' && c.models.length === 0 && upstream[id] === undefined) {
			try {
				const listed = await listOrganizationProviderModels(undefined, orgID, id);
				upstream[id] = listed;
				if (providerID === id && listed.length > 0 && !listed.includes(model)) model = listed[0];
			} catch {
				// Suggestion only: an upstream that cannot be listed leaves the typed field.
				upstream[id] = [];
			}
		}
	}

	async function save(next: { provider_id: string; model: string } | null) {
		busy = true;
		actionError = null;
		try {
			current = await setOrganizationDefault(undefined, orgID, next);
			reset(current);
		} catch (e) {
			actionError = describe(e);
		} finally {
			busy = false;
		}
	}

	function submit(e: SubmitEvent) {
		e.preventDefault();
		if (providerID === '' || model.trim() === '') return;
		save({ provider_id: providerID, model: model.trim() });
	}

	const summary = $derived.by(() => {
		const d = current;
		if (d !== null && d.model === null && d.install_default.model !== null) {
			const i = d.install_default;
			const c = i.provider_id ? choices.find((x) => x.id === i.provider_id) : undefined;
			return `Inherited from the install: ${c ? `${c.name} (install), ` : ''}${i.model}`;
		}
		if (d === null || d.model === null) return 'No organization default. Projects without their own fall back to the install default, if the Admin set one.';
		if (d.provider_id === null) {
			return `The organization default's provider was deleted (its model was ${d.model}). Sessions that rely on it are refused until you choose a new default or clear it.`;
		}
		const c = choices.find((x) => x.id === d.provider_id);
		return c ? `${c.name} (${tierLabel(c.tier)}), ${d.model}` : `An unknown provider, ${d.model}`;
	});
</script>

<section class="default" aria-labelledby="org-default-heading">
	<h3 id="org-default-heading">Organization default</h3>
	<p class="lede">
		The provider and model a session uses when it and its project name none. A project can set its own, and the install default applies only when neither does.
	</p>
	{#if loading}
		<p role="status">Loading the default…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else}
		<p class="current" data-testid="org-default-summary">{summary}</p>
		{#if actionError}
			<p class="error" role="alert">{actionError}</p>
		{/if}
		{#if canWrite}
			{#if choices.length === 0}
				<p class="empty">Add a provider, or ask the Admin to register an install one, before choosing a default.</p>
			{:else}
				<form class="pick" onsubmit={submit} aria-label="Set the organization default">
					<div class="field">
						<label for="org-default-provider">Provider</label>
						<select id="org-default-provider" value={providerID} onchange={(e) => pickProvider((e.currentTarget as HTMLSelectElement).value)}>
							<option value="" disabled>Choose a provider</option>
							{#if own.length > 0}
								<optgroup label="This organization">
									{#each own as p (p.id)}<option value={p.id}>{p.name} (this organization)</option>{/each}
								</optgroup>
							{/if}
							{#if inherited.length > 0}
								<optgroup label="Install (inherited)">
									{#each inherited as p (p.id)}<option value={p.id}>{p.name} (install)</option>{/each}
								</optgroup>
							{/if}
						</select>
					</div>
					{#if chosen}
						<div class="field">
							<label for="org-default-model">Model</label>
							{#if chosen.models.length > 0}
								<select id="org-default-model" value={model} onchange={(e) => (model = (e.currentTarget as HTMLSelectElement).value)}>
									{#each chosen.models as m (m)}<option value={m}>{m}</option>{/each}
								</select>
							{:else}
								<input id="org-default-model" type="text" bind:value={model} autocomplete="off" autocapitalize="off" spellcheck="false" />
								<p class="field-note">This provider allows any model it offers, so type the model id.</p>
							{/if}
						</div>
					{/if}
					<div class="actions">
						<button type="submit" class="button primary" disabled={busy || providerID === '' || model.trim() === ''}>
							{busy ? 'Saving…' : 'Save default'}
						</button>
					</div>
					{#if hasOwn}
						<button type="button" class="link reset" onclick={() => save(null)} disabled={busy}>Reset to default</button>
					{/if}
				</form>
			{/if}
		{/if}
	{/if}
</section>

<style>
	.default {
		display: grid;
		gap: var(--space-m);
		max-width: 44rem;
		min-width: 0;
	}
	h3 {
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
		color: var(--red);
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
	.field select,
	.field input {
		font: inherit;
		min-height: 44px;
		padding: 8px 10px;
		box-sizing: border-box;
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
	.reset {
		justify-self: start;
		min-height: 44px;
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		color: var(--accent, currentColor);
		text-decoration: underline;
		cursor: pointer;
	}
	.reset:disabled {
		opacity: 0.6;
		cursor: default;
	}
	.actions :global(.button) {
		min-height: 44px;
	}
</style>
