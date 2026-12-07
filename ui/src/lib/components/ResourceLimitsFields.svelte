<script lang="ts">
	import type { ResourceLimits } from '$lib/api/resourceLimits';

	/**
	 * A collapsed "Advanced" disclosure with the optional memory limit, memory request and cpu limit of a pod (IMM-3094).
	 * Empty means inherit. `idPrefix` keeps the ids of two uses on one page apart.
	 */
	let {
		idPrefix,
		value = $bindable(),
		disabled = false,
		inheritsFrom = 'the profile, then the image'
	}: { idPrefix: string; value: ResourceLimits; disabled?: boolean; inheritsFrom?: string } = $props();

	let open = $state(false);
</script>

<div class="advanced">
	<button type="button" class="toggle" aria-expanded={open} aria-controls="{idPrefix}-advanced" onclick={() => (open = !open)}>
		<span aria-hidden="true">{open ? '▾' : '▸'}</span> Advanced
	</button>
	<div id="{idPrefix}-advanced" hidden={!open}>
		<div class="field">
			<label for="{idPrefix}-memory-limit">Memory limit (optional)</label>
			<input id="{idPrefix}-memory-limit" type="text" bind:value={value.memory_limit} {disabled} placeholder="e.g. 4Gi" autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby="{idPrefix}-limits-note" />
		</div>
		<div class="field">
			<label for="{idPrefix}-memory-request">Memory request (optional)</label>
			<input id="{idPrefix}-memory-request" type="text" bind:value={value.memory_request} {disabled} placeholder="e.g. 1Gi" autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby="{idPrefix}-limits-note" />
		</div>
		<div class="field">
			<label for="{idPrefix}-cpu-limit">CPU limit (optional)</label>
			<input id="{idPrefix}-cpu-limit" type="text" bind:value={value.cpu_limit} {disabled} placeholder="e.g. 2 or 1500m" autocomplete="off" autocapitalize="off" spellcheck="false" aria-describedby="{idPrefix}-limits-note" />
		</div>
		<p class="field-note" id="{idPrefix}-limits-note">
			Empty inherits from {inheritsFrom}. At most 8Gi memory and 4 CPU, and the request may not be over the limit. Applies to runs started afterwards.
		</p>
	</div>
</div>

<style>
	.advanced {
		display: grid;
		gap: var(--space-xs, 0.35rem);
	}

	.toggle {
		justify-self: start;
		background: none;
		border: 0;
		padding: 0;
		color: inherit;
		font: inherit;
		cursor: pointer;
		text-decoration: underline;
	}

	.field {
		display: grid;
		gap: 0.25rem;
		margin-top: var(--space-xs, 0.35rem);
	}

	.field-note {
		margin: 0;
		font-size: 0.85rem;
		color: var(--ink-dim);
	}
</style>
