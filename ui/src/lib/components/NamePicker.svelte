<script module lang="ts">
	/** The names a loader found, and whether every tier that applies answered. */
	export type NameList = { names: string[]; complete: boolean };
</script>

<script lang="ts">
	import { tick } from 'svelte';

	/**
	 * A name field that is a select (IMM-3095): a None option, the names the
	 * caller loaded, and Other... for a name that is not listed (a project's own
	 * skill or profile resolves when the workflow runs, so the list cannot hold
	 * it). A current value that is not listed stays selected as "<name> (not in this organization)",
	 * so saving without touching the field never changes it. While the list loads
	 * the current value is shown as it is. If the list could not be loaded the
	 * field is the plain text input, with a note. The label is the caller's: `id`
	 * is on whichever control is the field.
	 */
	let {
		id,
		label,
		value = $bindable(''),
		names,
		status,
		complete = false,
		disabled = false,
		describedby,
		resetKey
	}: {
		id: string;
		label: string;
		value?: string;
		names: string[];
		status: 'loading' | 'ready' | 'unknown' | 'error';
		/** True only when the list holds every tier that applies; else an unlisted value is not marked. */
		complete?: boolean;
		disabled?: boolean;
		describedby?: string;
		resetKey?: string | null;
	} = $props();

	const OTHER = '__other__';
	let other = $state(false);
	let otherEl: HTMLInputElement | undefined = $state();
	let lastKey: string | null | undefined;
	let seen = false;
	$effect(() => {
		const k = resetKey;
		if (seen && k !== lastKey) other = false;
		seen = true;
		lastKey = k;
	});
	const missing = $derived(!other && status === 'ready' && complete && value !== '' && !names.includes(value));
	const selected = $derived(other ? OTHER : value);

	function pick(e: Event) {
		const v = (e.currentTarget as HTMLSelectElement).value;
		if (v === OTHER) {
			other = true;
			void tick().then(() => otherEl?.focus());
			return;
		}
		other = false;
		value = v;
	}
</script>

{#if status === 'error'}
	<input {id} type="text" bind:value {disabled} maxlength="64" autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby={describedby ? `${describedby} ${id}-note` : `${id}-note`} />
	<p class="field-note" id="{id}-note">The list could not be loaded, so type the name.</p>
{:else}
	<select {id} value={selected} onchange={pick} {disabled} aria-describedby={describedby}>
		<option value="">None</option>
		{#each names as n (n)}<option value={n}>{n}</option>{/each}
		{#if !other && (status === 'loading' || status === 'unknown' || (status === 'ready' && !complete)) && value !== '' && !names.includes(value)}<option value={value}>{value}</option>{/if}
		{#if missing}<option value={value}>{value} (not in this organization)</option>{/if}
		<option value={OTHER}>Other…</option>
	</select>
	{#if other}
		<input bind:this={otherEl} type="text" bind:value {disabled} maxlength="64" autocomplete="off" autocapitalize="none" spellcheck="false" aria-label="{label} name" />
	{/if}
{/if}
