<script lang="ts">
	import type { ProjectFormModel } from './projectFormModel.svelte';

	/**
	 * The General tab of the project form (IMM-2459): name, organization and slug.
	 */
	let { model }: { model: ProjectFormModel } = $props();
</script>

	<div class="field">
		<label for="pf-name">Name</label>
		<input id="pf-name" type="text" bind:value={model.name} placeholder="e.g. Research" required autocomplete="off" disabled={model.busy} />
	</div>

	{#if model.mode === 'edit'}
		{#if model.existing?.organization_slug}
			<div class="field">
				<span class="providers-label">Organization</span>
				<span class="slug-fixed">{model.existing?.organization_slug}</span>
			</div>
		{/if}
	{:else if model.organizations.length > 1}
		<div class="field">
			<label for="pf-org">Organization</label>
			<select id="pf-org" value={model.organization || model.organizations[0].id} onchange={(e) => model.changeOrganization(e.currentTarget.value)} disabled={model.busy}>
				{#each model.organizations as o (o.id)}
					<option value={o.id}>{o.name} ({o.slug})</option>
				{/each}
			</select>
		</div>
	{:else if model.organizations.length === 1}
		<div class="field">
			<span class="providers-label">Organization</span>
			<span class="slug-fixed">{model.organizations[0].name} ({model.organizations[0].slug})</span>
		</div>
	{/if}

	{#if model.mode === 'edit'}
		<div class="field">
			<span class="slug-fixed">{model.existing?.slug}</span>
			<p class="field-note">Slugs are fixed once created.</p>
		</div>
	{:else}
		<div class="field">
			<label for="pf-slug">Slug</label>
			<input
				id="pf-slug"
				type="text"
				bind:value={model.slug}
				placeholder="e.g. research"
				required
				pattern="^[a-z]([a-z0-9-]*[a-z0-9])?$"
				autocomplete="off"
				disabled={model.busy}
			/>
			<p class="field-note">Lowercase letters, digits and hyphens; fixed once created.</p>
		</div>
	{/if}

<style>
	.field {
		display: flex;
		flex-direction: column;
		gap: 8px;
		min-width: 0;
	}

	.field label,
	.providers-label {
		font-weight: 600;
	}

	.field input[type='text'],
	.field select {
		font: inherit;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: inherit;
		max-width: min(30rem, 100%);
	}

/* A select sizes to its longest option: keep it inside the screen. */
	.field select {
		box-sizing: border-box;
	}

	.field input[type='text']:focus,
	.field select:focus {
		outline: 2px solid var(--focus-ring);
		outline-offset: 1px;
	}

	.slug-fixed {
		overflow-wrap: anywhere;
		font-weight: 600;
		font-family: var(--font-mono);
	}

	.field-note {
		margin: 0;
		font-size: 0.85rem;
		color: var(--ink-dim);
	}
</style>
