<script lang="ts">
	import type { Snippet } from 'svelte';
	import { fieldsOf, initialValues, SchemaFormError, toBody } from '$lib/integrationSchema';

	/**
	 * A settings form drawn from one integration level's JSON Schema (IMM-3025),
	 * shared by the organization's Integrations screen and the project's tab.
	 * Public values are prefilled from `config`; a secret input (a `writeOnly`
	 * property) is always empty, shows a "Stored" hint when `secretsSet` names it,
	 * and an empty one keeps the stored value; a `readOnly` property is shown, never
	 * an input. `onsave` gets the request body; the server validates it again.
	 */
	let {
		schema,
		config = {},
		secretsSet = [],
		idPrefix,
		label,
		busy = false,
		submitLabel = 'Save',
		onsave,
		oncancel,
		children
	}: {
		schema: Record<string, unknown>;
		config?: Record<string, unknown>;
		secretsSet?: string[];
		idPrefix: string;
		label: string;
		busy?: boolean;
		submitLabel?: string;
		onsave: (body: { config: Record<string, unknown>; secrets?: Record<string, string> }) => void;
		oncancel?: () => void;
		children?: Snippet;
	} = $props();

	const fields = $derived(fieldsOf(schema));
	// svelte-ignore state_referenced_locally
	let values = $state<Record<string, string | boolean>>(initialValues(fieldsOf(schema), config));
	let secrets = $state<Record<string, string>>({});
	let problem: string | null = $state(null);

	const isSet = (name: string) => secretsSet.includes(name);

	function submit(e: Event) {
		e.preventDefault();
		problem = null;
		try {
			onsave(toBody(fields, values, secrets));
		} catch (err) {
			if (err instanceof SchemaFormError) problem = err.message;
			else throw err;
		}
	}
</script>

<form class="schema-form" onsubmit={submit} aria-label={label}>
	{#each fields as f (f.name)}
		<div class="field">
			{#if f.serverSet}
				<span class="label">{f.label}</span>
				<p class="readonly">
					{#if config[f.name] !== undefined && config[f.name] !== null && config[f.name] !== ''}<code>{String(config[f.name])}</code>{:else}Set by Huddle when the account is connected.{/if}
				</p>
			{:else if f.secret}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<input
					id="{idPrefix}-{f.name}"
					type="password"
					autocomplete="new-password"
					bind:value={secrets[f.name]}
					placeholder={isSet(f.name) ? 'Stored. Leave empty to keep it.' : ''}
					required={f.required && !isSet(f.name)}
					maxlength={f.maxLength}
				/>
				{#if isSet(f.name)}<p class="field-note">A value is stored and is never shown.</p>{/if}
			{:else if f.kind === 'boolean'}
				<label class="check" for="{idPrefix}-{f.name}">
					<input id="{idPrefix}-{f.name}" type="checkbox" checked={values[f.name] === true} onchange={(e) => (values[f.name] = e.currentTarget.checked)} />
					<span>{f.label}</span>
				</label>
			{:else if f.kind === 'select'}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<select id="{idPrefix}-{f.name}" value={String(values[f.name] ?? '')} onchange={(e) => (values[f.name] = e.currentTarget.value)} required={f.required}>
					{#if !f.required}<option value="">Not set</option>{/if}
					{#each f.options as o (o)}<option value={o}>{o}</option>{/each}
				</select>
			{:else if f.kind === 'json'}
				<label for="{idPrefix}-{f.name}">{f.label} (JSON)</label>
				<textarea id="{idPrefix}-{f.name}" rows="4" autocomplete="off" bind:value={values[f.name] as string} required={f.required}></textarea>
			{:else}
				<label for="{idPrefix}-{f.name}">{f.label}</label>
				<input
					id="{idPrefix}-{f.name}"
					type={f.kind === 'text' ? 'text' : 'number'}
					step={f.kind === 'integer' ? '1' : 'any'}
					autocomplete="off"
					value={String(values[f.name] ?? '')}
					oninput={(e) => (values[f.name] = e.currentTarget.value)}
					required={f.required}
					maxlength={f.maxLength}
					min={f.minimum}
					max={f.maximum}
				/>
			{/if}
			{#if f.description}<p class="field-note">{f.description}</p>{/if}
		</div>
	{/each}
	{#if problem}<p class="error" role="alert">{problem}</p>{/if}
	{@render children?.()}
	<div class="form-actions">
		<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : submitLabel}</button>
		{#if oncancel}<button type="button" class="button" disabled={busy} onclick={oncancel}>Cancel</button>{/if}
	</div>
</form>

<style>
	.schema-form {
		display: grid;
		gap: var(--space-m, 1rem);
		max-width: 30rem;
		min-width: 0;
		margin-top: var(--space-s, 0.5rem);
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label,
	.field .label {
		font-weight: var(--font-semibold);
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
		flex: none;
	}

	.field-note,
	.readonly {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.form-actions {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
	}

	.schema-form :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}
</style>
