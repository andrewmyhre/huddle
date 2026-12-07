<script lang="ts">
	/**
	 * A name field that is a select (IMM-3095): a None option, the names the
	 * caller loaded, and Other... for a name that is not listed (a project's own
	 * skill or profile resolves when the workflow runs, so the list cannot hold
	 * it). A current value that is not listed stays selected as "<name> (missing)",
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
		disabled = false,
		describedby
	}: {
		id: string;
		label: string;
		value?: string;
		names: string[];
		status: 'loading' | 'ready' | 'error';
		disabled?: boolean;
		describedby?: string;
	} = $props();

	const OTHER = '__other__';
	let other = $state(false);
	const missing = $derived(status === 'ready' && value !== '' && !names.includes(value));
	const selected = $derived(other ? OTHER : value);

	function pick(e: Event) {
		const v = (e.currentTarget as HTMLSelectElement).value;
		if (v === OTHER) {
			other = true;
			return;
		}
		other = false;
		value = v;
	}
</script>

{#if status === 'error'}
	<input {id} type="text" bind:value {disabled} maxlength="64" autocomplete="off" autocapitalize="none" spellcheck="false" aria-describedby={describedby} />
	<p class="field-note">The list could not be loaded, so type the name.</p>
{:else}
	<select {id} value={selected} onchange={pick} {disabled} aria-describedby={describedby}>
		<option value="">None</option>
		{#each names as n (n)}<option value={n}>{n}</option>{/each}
		{#if status === 'loading' && value !== '' && !names.includes(value)}<option value={value}>{value}</option>{/if}
		{#if missing}<option value={value}>{value} (missing)</option>{/if}
		<option value={OTHER}>Other…</option>
	</select>
	{#if other}
		<input type="text" bind:value {disabled} maxlength="64" autocomplete="off" autocapitalize="none" spellcheck="false" aria-label="{label} name" />
	{/if}
{/if}
