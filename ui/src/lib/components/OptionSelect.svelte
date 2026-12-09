<script lang="ts">
	import { onMount } from 'svelte';
	import { integrationErrorText, type OptionItem } from '$lib/api/integrations';

	/**
	 * A select fed by a server-side option source (a schema property with
	 * `x-options`, IMM-3147), such as the cluster's storage classes. Each choice
	 * shows its hint (provisioner, reclaim policy, "cluster default"); a choice the
	 * platform would refuse is listed disabled with its reason. When the source is
	 * missing, fails or is empty the control is a plain text input, so the form
	 * still works (the server validates the value on save either way).
	 */
	let {
		id,
		value,
		load,
		required = false,
		placeholder = '',
		describedby,
		invalid = false,
		onchange
	}: {
		id: string;
		value: string;
		/** Loads the choices; absent means there is no source, so a text input. */
		load?: (force?: boolean) => Promise<OptionItem[]>;
		required?: boolean;
		placeholder?: string;
		describedby?: string;
		invalid?: boolean;
		onchange: (value: string) => void;
	} = $props();

	let status = $state<'loading' | 'ready' | 'text'>('text');
	let options = $state<OptionItem[]>([]);
	let note: string | null = $state(null);

	function fetchOptions(force = false) {
		if (!load) return;
		status = 'loading';
		note = null;
		load(force).then(
			(got) => {
				options = got;
				if (got.length === 0) {
					status = 'text';
					note = 'The list is empty, so type the value instead.';
				} else status = 'ready';
			},
			(e) => {
				status = 'text';
				note = `Could not load the list (${integrationErrorText(e, 'list options for')}) Type the value instead.`;
			}
		);
	}

	onMount(() => fetchOptions());

	const selected = $derived(options.find((o) => o.value === value));
	// A stored value the list does not carry stays selectable, so opening the form never changes it.
	const extra = $derived(value !== '' && !selected);
	const label = (o: OptionItem) => `${o.value}${o.hint ? ` (${o.hint})` : ''}${o.isDefault ? ' - cluster default' : ''}${o.disabled ? ` - unavailable: ${o.reason}` : ''}`;
</script>

{#if status === 'ready' || status === 'loading'}
	<select {id} {required} disabled={status === 'loading'} aria-invalid={invalid || undefined} aria-describedby={describedby} value={value} onchange={(e) => onchange(e.currentTarget.value)}>
		{#if status === 'loading'}
			<option value="">Loading…</option>
		{:else}
			{#if !required || value === ''}<option value="">{required ? 'Choose one' : 'Not set'}</option>{/if}
			{#if extra}<option value={value}>{value} (not in the list)</option>{/if}
			{#each options as o (o.value)}
				<option value={o.value} disabled={o.disabled && o.value !== value}>{label(o)}</option>
			{/each}
		{/if}
	</select>
	{#if selected?.disabled}<p class="option-note" role="status">{selected.value} is not available: {selected.reason}</p>{/if}
{:else}
	<input {id} type="text" autocomplete="off" {value} {required} {placeholder} aria-invalid={invalid || undefined} aria-describedby={describedby} oninput={(e) => onchange(e.currentTarget.value)} />
	{#if note}
		<p class="option-note">{note}</p>
		{#if load}<button type="button" class="button" onclick={() => fetchOptions(true)}>Retry<span class="sr-only"> loading the list</span></button>{/if}
	{/if}
{/if}

<style>
	.option-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}
</style>
