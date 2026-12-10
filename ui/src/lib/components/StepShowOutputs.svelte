<script lang="ts">
	import type { ShownOutputOption } from '$lib/workflowKinds';

	/**
	 * The earlier outputs an approval gate shows beside its message (IMM-3179, ADR 0005 4.7): up to 10, picked from the
	 * outputs of the other steps, never typed. A path the gate already shows that no step offers any more (a step was
	 * renamed or deleted) is listed too, so it can be unticked.
	 */
	let {
		value = $bindable(),
		options,
		idPrefix,
		disabled = false
	}: { value: string[]; options: ShownOutputOption[]; idPrefix: string; disabled?: boolean } = $props();

	const MAX = 10;
	const all = $derived([...options, ...value.filter((p) => !options.some((o) => o.path === p)).map((p) => ({ path: p, label: `${p} (no longer offered)` }))]);
	function toggle(path: string, on: boolean) {
		value = on ? [...value, path] : value.filter((p) => p !== path);
	}
</script>

<fieldset class="shown" aria-describedby="{idPrefix}-shown-note">
	<legend>Outputs to show</legend>
	<p class="note" id="{idPrefix}-shown-note">Earlier results the person sees under the message, up to {MAX}.</p>
	{#if all.length === 0}
		<p class="note">No other step offers an output yet.</p>
	{:else}
		{#each all as o (o.path)}
			<label class="pick">
				<input type="checkbox" checked={value.includes(o.path)} disabled={disabled || (!value.includes(o.path) && value.length >= MAX)} onchange={(e) => toggle(o.path, e.currentTarget.checked)} />
				<span>{o.label}</span>
			</label>
		{/each}
	{/if}
</fieldset>

<style>
	.shown {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		border: 0;
		padding: 0;
		margin: 0;
	}
	.note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
	}
	.pick {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.5rem);
		min-height: 44px;
	}
	.pick input {
		min-width: 24px;
		min-height: 24px;
	}
</style>
