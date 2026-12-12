<script lang="ts">
	import type { ValueOption } from '$lib/workflowValues';
	import TemplateField from './TemplateField.svelte';
	import { MAX_INPUT_MAP, mappingRows, removeMapKey, setMapValue, type CalleeInput } from './inputMap';

	/**
	 * IMM-3227: a called workflow's inputs mapped to templates, in the new editor (it replaces "map inputs in the classic
	 * editor"). One line per input the callee declares, with its name, whether it is required and its value (chips, and
	 * the `{{` list of `values`); then each mapped key the callee no longer declares, which only a removal can fix (the
	 * server refuses to run it). The server's cap of 20 entries holds: a value for a new key past it is refused, saying why.
	 */
	let {
		idPrefix,
		map,
		inputs,
		values,
		readonly = false,
		onchange
	}: {
		idPrefix: string;
		map: Record<string, string>;
		/** The callee's declared inputs; null while they are not known (still loading, or a workflow not in the list). */
		inputs: CalleeInput[] | null;
		values: ValueOption[];
		readonly?: boolean;
		onchange: (map: Record<string, string>) => void;
	} = $props();

	// Inputs not known yet: the mapped keys as they are, none called a leftover.
	const rows = $derived(inputs === null ? Object.entries(map).map(([name, value]) => ({ name, label: name, required: false, declared: true, value })) : mappingRows(map, inputs));
	let full = $state('');

	function set(name: string, value: string) {
		const next = setMapValue(map, name, value);
		full = next === null ? `A workflow step maps at most ${MAX_INPUT_MAP} inputs. Remove one that is no longer an input first.` : '';
		if (next !== null && next !== map) onchange(next);
	}

	function remove(name: string) {
		full = '';
		onchange(removeMapKey(map, name));
	}
</script>

<section class="mapping" aria-label="Inputs" data-testid="input-mapping">
	{#if inputs !== null && inputs.length === 0 && rows.length === 0}
		<p class="dim">It takes no inputs.</p>
	{:else if inputs === null && rows.length === 0}
		<p class="dim">Its inputs show once it loads.</p>
	{/if}
	{#each rows as r (r.name)}
		<div class="map-row" class:leftover={!r.declared} data-testid="map-row" data-input={r.name}>
			<p class="map-head">
				<!-- Read only, the value is text, not a control: the label points at nothing. -->
				<label for={readonly ? undefined : `${idPrefix}-map-${r.name}`} class="map-name"><code>{r.name}</code>{#if r.label !== r.name}<span class="dim"> {r.label}</span>{/if}</label>
				{#if r.required}<span class="tag required">required</span>{/if}
				{#if !r.declared}
					<span class="tag gone">no longer an input</span>
					{#if !readonly}
						<button type="button" class="remove" aria-label="Remove the mapping of {r.name}, no longer an input" onclick={() => remove(r.name)}>Remove</button>
					{/if}
				{/if}
			</p>
			<TemplateField id="{idPrefix}-map-{r.name}" label="Value of {r.name}" value={r.value} {values} {readonly} placeholder={r.required ? 'Not mapped: required' : 'Not mapped'} onchange={(v) => set(r.name, v)} />
		</div>
	{/each}
	{#if full}<p class="full" role="alert">{full}</p>{/if}
</section>

<style>
	.mapping {
		display: grid;
		gap: 0.375rem;
	}

	.map-row {
		display: grid;
		gap: 0.125rem;
	}

	.map-head {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: var(--space-xxs);
		margin: 0;
	}

	.map-name {
		overflow-wrap: anywhere;
	}

	.tag {
		padding: 0 var(--space-xxs);
		border-radius: var(--radius-xs);
		font-size: 0.85em;
	}

	.tag.required {
		background: color-mix(in srgb, var(--tone-amber) 9%, transparent);
		color: var(--tone-amber);
	}

	.tag.gone {
		background: color-mix(in srgb, var(--red) 9%, transparent);
		color: var(--red);
	}

	.remove {
		padding: 0 var(--space-xxs);
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--red);
		font: inherit;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.remove:hover,
	.remove:focus-visible {
		background: var(--hover);
	}

	@media (pointer: coarse) {
		.remove {
			min-height: var(--touch, 44px);
		}
	}

	.dim {
		margin: 0;
		color: var(--ink-dim);
	}

	.full {
		margin: 0;
		color: var(--red);
	}
</style>
