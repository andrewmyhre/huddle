<script lang="ts">
	import type { ProjectFormModel } from './projectFormModel.svelte';

	/**
	 * The Providers tab of the project form (IMM-2459): which providers, and which of their models, the project may use. Rules as in ProjectFormModel.
	 */
	let { model }: { model: ProjectFormModel } = $props();
</script>

	<div class="field">
		<span class="providers-label">Providers</span>
		{#if !model.editable}
			{#if model.everyProvider}
				<p class="providers-readonly">Every provider</p>
			{:else if model.picked.length === 0}
				<p class="providers-readonly">No providers</p>
			{:else}
				<ul class="providers-readonly">
					{#each model.picked as pp (pp.provider_id)}
						<li>
							{model.providerName(pp.provider_id)}: {pp.models.length > 0 ? pp.models.join(', ') : 'every model it allows'}
						</li>
					{/each}
				</ul>
			{/if}
			<p class="field-note" role="note">{model.lockedNote}</p>
		{:else}
			<label class="radio">
				<input type="radio" name="pf-providers" checked={model.everyProvider} onclick={() => model.chooseEvery()} disabled={model.busy} />
				Every provider
			</label>
			<label class="radio">
				<input
					type="radio"
					name="pf-providers"
					checked={!model.everyProvider}
					onclick={() => model.startChoosing()}
					disabled={model.busy || model.providersStatus !== 'ready'}
				/>
				Choose providers
			</label>
			{#if model.providersStatus === 'loading'}
				<p class="field-note" role="status">Loading providers…</p>
			{/if}
			{#if !model.everyProvider && model.providersStatus === 'ready'}
				<ul class="provider-choices">
					{#each model.providers as p (p.id)}
						<li class="provider-choice">
							<label class="provider-line">
								<input
									type="checkbox"
									checked={model.picked.some((x) => x.provider_id === p.id)}
									onclick={() => model.toggleProvider(p.id)}
									disabled={model.busy}
								/>
								{p.name}
							</label>
							{#if model.picked.some((x) => x.provider_id === p.id)}
								{@const choices = model.offered(p)}
								<div class="provider-models">
									{#if model.pickedModels(p.id).length > 0}
										<ul class="chips">
											{#each model.pickedModels(p.id) as m (m)}
												<li class="chip">
													{m}
													<button
														type="button"
														class="chip-remove"
														aria-label="Remove {m}"
														onclick={() => model.removeModel(p.id, m)}
														disabled={model.busy}
													>
														&times;
													</button>
												</li>
											{/each}
										</ul>
									{/if}
									<div class="model-input-row">
										{#if choices}
											<select
												aria-label="Model for {p.name}"
												value={model.drafts[p.id] ?? ''}
												onchange={(e) => (model.drafts[p.id] = e.currentTarget.value)}
												disabled={model.busy}
											>
												<option value="">Choose a model…</option>
												{#each choices.filter((m) => !model.pickedModels(p.id).includes(m)) as m (m)}
													<option value={m}>{m}</option>
												{/each}
											</select>
										{:else if model.upstream[p.id]?.status === 'loading'}
											<span class="field-note" role="status">Loading models…</span>
										{:else}
											<input
												type="text"
												aria-label="Model for {p.name}"
												bind:value={model.drafts[p.id]}
												placeholder="Add a model id…"
												autocomplete="off"
												disabled={model.busy}
											/>
										{/if}
										{#if model.upstream[p.id]?.status !== 'loading' || choices}
											<button type="button" class="button" onclick={() => model.commitModel(p.id)} disabled={model.busy}>Add model</button>
										{/if}
									</div>
									{#if !choices && model.upstream[p.id]?.status === 'failed'}
										<p class="field-note">Could not load this provider's models; type a model id.</p>
									{/if}
									<p class="field-note">
										Only the models you choose can be used through this provider. Leave it empty to allow every model {p.allowed_models.length > 0 ? 'it allows.' : 'it offers.'}
									</p>
								</div>
							{/if}
						</li>
					{/each}
				</ul>
				{#if model.providers.length === 0}
					<p class="field-note">No providers available yet.</p>
				{/if}
			{/if}
			<p class="field-note">Leave this at "Every provider" to allow all of them.</p>
		{/if}
	</div>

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

	.field-note {
		margin: 0;
		font-size: 0.85rem;
		color: var(--ink-dim);
	}

	.radio {
		display: flex;
		align-items: center;
		gap: 8px;
		font-weight: 500;
	}

	.provider-choices {
		list-style: none;
		margin: 8px 0 0;
		padding: 0;
		display: flex;
		flex-direction: column;
		gap: 12px;
	}

	.provider-choice {
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-s);
		padding: 10px 12px;
		display: flex;
		flex-direction: column;
		gap: 8px;
	}

	.provider-line {
		display: flex;
		align-items: center;
		gap: 8px;
		font-weight: 500;
	}

	.provider-models {
		display: flex;
		flex-direction: column;
		gap: 8px;
		padding-left: 12px;
		border-left: 2px solid var(--border);
	}

	.model-input-row {
		display: flex;
		gap: 8px;
		align-items: center;
		flex-wrap: wrap;
	}

	.model-input-row input[type='text'],
	.model-input-row select {
		font: inherit;
		padding: 6px 8px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		min-width: 12rem;
		background: var(--surface);
		color: inherit;
	}

	.providers-readonly {
		margin: 0;
		padding-left: 0;
		list-style: none;
	}

	.chips {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
	}

	.chip {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		padding: 3px 6px 3px 10px;
		background: var(--surface);
		border: var(--edge-control) solid var(--border);
		border-radius: 999px;
		font-size: 0.85rem;
	}

	.chip-remove {
		font: inherit;
		font-size: 1rem;
		line-height: 1;
		border: 0;
		background: transparent;
		cursor: pointer;
		padding: 0 2px;
		color: var(--ink-dim);
	}

	.chip-remove:hover {
		color: var(--ink);
	}

	.button {
		font: inherit;
		padding: 8px 14px;
		border-radius: var(--radius-xs);
		border: var(--edge-control) solid var(--border);
		background: var(--surface);
		color: inherit;
		cursor: pointer;
	}

	.button:hover {
		background: var(--border);
	}
</style>
