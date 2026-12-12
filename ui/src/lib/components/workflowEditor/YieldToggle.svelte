<script lang="ts">
	import { YIELD_HINT } from './flow';

	/**
	 * IMM-3228 (ADR 0006 3.5): the Yield toggle of something in a for-each body (a step card's hover actions, a nested
	 * for-each's or a parallel group's frame). Pressed while it yields. Shown only in a body: the caller leaves it out at
	 * the top level, where nothing may yield.
	 */
	let {
		on,
		name,
		what = 'step',
		blocked = '',
		ontoggle
	}: {
		on: boolean;
		/** What yields, for the label: a step's title, a for-each's name or "the join of …". */
		name: string;
		/** Whose output it is, for the tooltip: a step, a for-each or a join. */
		what?: 'step' | 'for-each' | 'join';
		/** IMM-3234: why it can't yield now (a step promoting a variable), or '': the toggle is disabled, saying why. */
		blocked?: string;
		ontoggle: (on: boolean) => void;
	} = $props();

	const hint = $derived(what === 'step' ? YIELD_HINT : `Adds this ${what}’s output to the outer for-each’s yields`);
	const keepFocus = (e: PointerEvent) => e.preventDefault();
</script>

<button type="button" class="yield-toggle" class:on aria-pressed={on} aria-label="Yield {name}" aria-disabled={blocked !== '' || undefined} title={blocked || (on ? `Yields. ${hint}` : `Yield: ${hint.charAt(0).toLowerCase()}${hint.slice(1)}`)} onpointerdown={keepFocus} onclick={() => blocked === '' && ontoggle(!on)}>
	<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M8 2.5v7M5 6.5l3 3 3-3M3 11v2.5h10V11" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" /></svg>
</button>

<style>
	.yield-toggle {
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.yield-toggle:hover:not([aria-disabled='true']),
	.yield-toggle:focus-visible {
		background: var(--hover);
	}

	/* IMM-3234: blocked (the step promotes a variable): dimmed, still focusable, the reason in its tooltip. */
	.yield-toggle[aria-disabled='true'] {
		cursor: not-allowed;
		opacity: 0.45;
	}

	.yield-toggle.on {
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 14%, transparent);
		color: var(--wf-output, var(--tone-amber));
	}

	@media (pointer: coarse) {
		.yield-toggle {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}
	}
</style>
