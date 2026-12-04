<script lang="ts">
	import { CRITERIA_MAX, OBJECTIVE_MAX } from '$lib/api/goal';
	import { SUBSCRIPTION_PREFIX, type SessionController } from './sessionController.svelte';
	import Composer from './Composer.svelte';
	import { enterToSend } from './enterToSend';

	/** The new-session composer: first message, provider, model and image pickers, title (IMM-2399, IMM-2484). The image picker shows only when the project allows more than one. */
	let { ctrl, advanced = false }: { ctrl: SessionController; advanced?: boolean } = $props();

	// IMM-2594: with `advanced`, the provider, model, image, title and options sit in a collapsed Advanced options
	// section under the message, so the form is the message and Send. A bad option opens it, so its error is not hidden.
	const advancedID = $props.id();
	let advancedOpen = $state(false);
	const optionsBad = $derived(!!(ctrl.optionErrors.temperature || ctrl.optionErrors.output_schema || ctrl.goalErrors.objective || ctrl.goalErrors.criteria));
	$effect(() => {
		if (optionsBad) advancedOpen = true;
	});

	// Selects use value plus onchange rather than bind:value: happy-dom does not
	// implement :checked for <option>, which bind:value on <select> relies on.
</script>

<section class="compose" aria-label="New session composer">
	<h2>New session</h2>
	{#if ctrl.providers.length === 0 && ctrl.subscriptions.length === 0}
		<p class="dim">This project has no providers it may use. A Provider Manager of its organization can add one on the organization's Providers page.</p>
	{/if}
	{#if !advanced}
		{@render configFields()}
	{/if}
	<Composer
		label="First message"
		bind:value={ctrl.firstMessage}
		rows={3}
		onkeydown={(e) => enterToSend(e, ctrl.canStart, ctrl.start)}
		attachLocked={ctrl.starting}
		tray={ctrl.newTray}
		inputSupport={ctrl.newInputSupport}
		actionLabel={ctrl.starting ? 'Starting…' : 'Start'}
		actionName="Start session"
		onaction={ctrl.start}
		actionDisabled={!ctrl.canStart}
		showOptions={!advanced}
		optionsInvalid={optionsBad}
	>
		{#snippet options()}
			{@render optionFields()}
		{/snippet}
	</Composer>
	{#if advanced}
		<div class="advanced">
			<button type="button" class="advanced-toggle" aria-expanded={advancedOpen} aria-controls={advancedOpen ? `${advancedID}-advanced` : undefined} onclick={() => (advancedOpen = !advancedOpen)}>
				<span aria-hidden="true">{advancedOpen ? '▾' : '▸'}</span> Advanced options
			</button>
			{#if advancedOpen}
				<div id="{advancedID}-advanced" class="advanced-body">
					{@render configFields()}
					{@render optionFields()}
				</div>
			{/if}
		</div>
	{/if}
	{#if ctrl.runError}<p class="error" role="alert">{ctrl.runError}</p>{/if}
</section>

{#snippet configFields()}
<div class="config">
		<label class="field">
			<span>Provider</span>
			<select value={ctrl.providerChoice} onchange={(e) => ctrl.chooseProvider(e.currentTarget.value)} aria-label="Provider">
				{#each ctrl.providers as p (p.id)}
					<option value={p.id}>{p.name}</option>
				{/each}
				{#each ctrl.subscriptions as sub (sub.id)}
					<option value={`${SUBSCRIPTION_PREFIX}${sub.id}`}>{sub.name}</option>
				{/each}
			</select>
		</label>
		<label class="field">
			<span>Model</span>
			{#if ctrl.newModels.length > 0}
				<select value={ctrl.model} onchange={(e) => (ctrl.model = e.currentTarget.value)} aria-label="Model">
					{#each ctrl.newModels as m (m)}
						<option value={m}>{m}</option>
					{/each}
				</select>
			{:else}
				<input type="text" bind:value={ctrl.model} placeholder="Model id" aria-label="Model" />
			{/if}
		</label>
		{#if ctrl.choosesImage}
			{@const chosen = ctrl.imageOf(ctrl.imageID)}
			<label class="field">
				<span>Image</span>
				<select value={ctrl.imageID} onchange={(e) => (ctrl.imageID = e.currentTarget.value)} aria-label="Image">
					{#each ctrl.images as i (i.id)}
						<option value={i.id}>{i.name}{i.default ? ' (default)' : ''}</option>
					{/each}
				</select>
				{#if chosen?.description}<small class="dim">{chosen.description}</small>{/if}
			</label>
		{/if}
		<label class="field">
			<span>Title (optional)</span>
			<input type="text" bind:value={ctrl.title} aria-label="Title" />
		</label>
	</div>
{/snippet}

{#snippet optionFields()}
			<div class="optbody">
				<label class="field">
					<span>Goal objective (optional)</span>
					<input type="text" bind:value={ctrl.goalObjective} placeholder="What this session is to achieve" aria-label="Goal objective" aria-invalid={ctrl.goalErrors.objective ? 'true' : undefined} />
					{#if ctrl.goalErrors.objective}<small class="error" role="alert">{ctrl.goalErrors.objective}</small>{:else}<small class="dim">At most {OBJECTIVE_MAX} characters, on one line.</small>{/if}
				</label>
				<label class="field">
					<span>Goal criteria (optional)</span>
					<textarea bind:value={ctrl.goalCriteria} rows="3" placeholder="How the session knows it is done" aria-label="Goal criteria" aria-invalid={ctrl.goalErrors.criteria ? 'true' : undefined}></textarea>
					{#if ctrl.goalErrors.criteria}<small class="error" role="alert">{ctrl.goalErrors.criteria}</small>{:else}<small class="dim">At most {CRITERIA_MAX} characters.</small>{/if}
				</label>
			</div>
			<div class="optbody">
				<label class="field">
					<span>Temperature (optional)</span>
					<input type="text" inputmode="decimal" bind:value={ctrl.temperature} disabled={!!ctrl.temperatureRefusal} placeholder="Provider default" aria-label="Temperature" aria-invalid={ctrl.optionErrors.temperature ? 'true' : undefined} />
					{#if ctrl.optionErrors.temperature}<small class="error" role="alert">{ctrl.optionErrors.temperature}</small>{/if}
					{#if ctrl.temperatureRefusal}<small class="dim" data-testid="temperature-refusal">{ctrl.temperatureRefusal}</small>{:else}<small class="dim">0 to 2 on Ollama and OpenAI-compatible providers. Leave empty for the provider's default.</small>{/if}
				</label>
				<label class="field">
					<span>Output schema (optional)</span>
					<textarea bind:value={ctrl.outputSchema} rows="5" spellcheck="false" placeholder={'{"type": "object"}'} aria-label="Output schema" aria-invalid={ctrl.optionErrors.output_schema ? 'true' : undefined}></textarea>
					{#if ctrl.optionErrors.output_schema}<small class="error" role="alert">{ctrl.optionErrors.output_schema}</small>{/if}
					<small class="dim">A JSON Schema object the reply must match. Leave empty for an ordinary reply.</small>
				</label>
			</div>
{/snippet}

<style>
	section {
		min-width: 0;
		display: grid;
		gap: 0.75rem;
		border: var(--edge-width) solid var(--divider);
		box-shadow: var(--shadow-card);
		border-radius: 0.5rem;
		padding: 1rem;
	}

	h2 {
		font-size: 1.2rem;
	}

	.field {
		display: grid;
		gap: 0.25rem;
		font-size: 0.9rem;
	}

	.field > span {
		font-weight: 600;
	}

	input,
	select,
	textarea {
		font: inherit;
		color: inherit;
		width: 100%;
	}

	textarea {
		resize: vertical;
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.error {
		color: var(--red);
	}

	.config {
		display: grid;
		grid-template-columns: repeat(auto-fit, minmax(min(220px, 100%), 1fr));
		gap: 0.75rem;
	}
	.advanced {
		display: grid;
		gap: 0.75rem;
	}

	.advanced-toggle {
		justify-self: start;
		font: inherit;
		font-size: 0.9rem;
		padding: 0.4rem 0.5rem;
		min-height: var(--touch, 44px);
		border: none;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.advanced-body {
		display: grid;
		gap: 0.75rem;
	}

	.optbody {
		display: grid;
		gap: 0.75rem;
	}

	small {
		font-size: var(--text-s, 0.85rem);
	}

	input[inputmode="decimal"] {
		max-width: 12rem;
	}

	/* A phone: fields are 16px (no iOS zoom on focus) and touch-sized, the box is tighter, the message field and Start are Composer's. */
	@media (max-width: 640px) {
		section {
			padding: var(--space-s, 0.5rem);
		}

		input,
		select,
		textarea {
			font-size: 1rem;
		}

		input,
		select {
			min-height: var(--touch, 44px);
		}

		input[inputmode='decimal'] {
			max-width: none;
		}
	}
</style>
