<script lang="ts">
	import { groupValues, hasValue, typeWords, type ValueOption } from '$lib/workflowValues';

	/**
	 * The one picker for wiring a value (IMM-3178): a menu of what is available at a step, grouped by where it comes
	 * from, each entry with its type in words. A native select, so it works with the keyboard, a screen reader and a
	 * phone's own menu at 390px. It never shows a path to type.
	 *
	 * `choose` mode shows the current value (a chosen list, an output's source) and a pick replaces it. A value that
	 * is set but no longer offered (renamed, removed, or a step that cannot run before this one) stays as a "no longer
	 * available" entry so it is seen and can be replaced. `insert` mode is an action menu: a pick calls `onpick` and
	 * the menu goes back to its title, for "Insert value".
	 */
	let {
		id,
		options,
		value = '',
		onpick,
		mode = 'choose',
		placeholder = 'Choose a value…',
		label,
		describedby,
		disabled = false,
		onfocus
	}: {
		id?: string;
		options: ValueOption[];
		value?: string;
		onpick: (option: ValueOption) => void;
		mode?: 'choose' | 'insert';
		placeholder?: string;
		/** An accessible name, when no `<label>` wraps or points at the menu. */
		label?: string;
		describedby?: string;
		disabled?: boolean;
		onfocus?: () => void;
	} = $props();

	const groups = $derived(groupValues(options));
	const stale = $derived(mode === 'choose' && value !== '' && !hasValue(options, value));
	const text = (o: ValueOption) => `${o.label} (${typeWords(o.type)})`;
	function change(e: Event & { currentTarget: HTMLSelectElement }) {
		const sel = e.currentTarget;
		const picked = options.find((o) => o.path === sel.value);
		if (mode === 'insert') sel.value = '';
		if (picked) onpick(picked);
	}
</script>

<select {id} class="value-picker" aria-label={label} aria-describedby={describedby} value={mode === 'insert' ? '' : value} onchange={change} {onfocus} disabled={disabled || (mode === 'insert' && options.length === 0)}>
	<option value="">{options.length === 0 && mode === 'insert' ? 'No values yet' : placeholder}</option>
	{#if stale}<option value={value}>(no longer available) {value}</option>{/if}
	{#each groups as g (g.group)}
		<optgroup label={g.group}>
			{#each g.items as o (o.path)}<option value={o.path}>{text(o)}</option>{/each}
		</optgroup>
	{/each}
</select>

<style>
	.value-picker {
		font: inherit;
		min-height: 44px;
		min-width: 0;
		width: 100%;
		max-width: 40rem;
		box-sizing: border-box;
	}
</style>
