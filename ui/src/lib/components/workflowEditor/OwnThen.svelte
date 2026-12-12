<script lang="ts">
	import { tick } from 'svelte';
	import { thenValue, UNTITLED, type Then, type ThenChoice } from './flow';

	/**
	 * IMM-3237: where a step's own (Any) output leads: its Any link, which the agent's Any answer, a missing or unknown
	 * answer, and the step with no named outcome all follow. Labelled "Then" with no named outcome, else "Any other
	 * answer". A target other than Next shows as a select; Next shows as a small "Then: Next" link that opens it, so an
	 * ordinary card stays quiet but End or a loop can always be picked (and picked again after Next). A minimal select
	 * until IMM-3238 draws branches.
	 */
	let {
		stepTitle,
		value,
		choices,
		named = false,
		readonly = false,
		onthen
	}: {
		stepTitle: string;
		/** The step's own target; unset is Next. */
		value?: Then;
		choices: ThenChoice[];
		/** Whether the step has a named outcome, so this is its "any other answer". */
		named?: boolean;
		readonly?: boolean;
		onthen?: (then: Then) => void;
	} = $props();

	const label = $derived(named ? 'Any other answer' : 'Then');
	const current = $derived(thenValue(value));
	/** Opened from the link: stays a select until the card goes, so Next can be changed straight back. */
	let open = $state(false);
	let select: HTMLSelectElement | undefined = $state();
	const shown = $derived(open || current !== 'next');
	const title = $derived(stepTitle || UNTITLED);

	async function openSelect() {
		open = true;
		await tick();
		select?.focus();
	}

	function pick(v: string) {
		const c = choices.find((x) => x.value === v);
		if (!c || !onthen) return;
		// Picked here: the select stays, so Next does not fold it away under the pointer.
		open = true;
		onthen(c.then);
	}
</script>

{#if shown}
	<label class="own-then">
		<span>{label}</span>
		<select bind:this={select} aria-label="{label}, after {title}" data-testid="step-then" value={current} disabled={readonly || !onthen} onchange={(e) => pick(e.currentTarget.value)}>
			{#each choices as c (c.value)}
				<option value={c.value}>{c.label}</option>
			{/each}
		</select>
	</label>
{:else if !readonly && onthen}
	<button type="button" class="own-then open" data-testid="step-then-open" aria-label="{label}, after {title}: Next. Change" onclick={openSelect}>{label}: Next</button>
{/if}

<style>
	.own-then {
		display: flex;
		gap: 0.375rem;
		align-items: center;
		padding: 0.125rem 0.5rem 0;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	.open {
		justify-self: start;
		align-self: flex-start;
		border: none;
		background: transparent;
		font-family: inherit;
		cursor: pointer;
		text-decoration: underline dotted;
		text-underline-offset: 0.2em;
	}

	.open:hover,
	.open:focus-visible {
		color: var(--ink);
	}
</style>
