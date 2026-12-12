<script lang="ts">
	import { YIELD_HINT } from './flow';

	/**
	 * IMM-3228 (ADR 0006 3.5): the small mark on a card that yields: each finished execution adds its output to its
	 * for-each's `yields`. The tooltip says so; `hint` adds a line of its own (a call form's, say).
	 */
	let { hint = '' }: { hint?: string } = $props();
</script>

<span class="yield-mark" title={hint ? `${YIELD_HINT}. ${hint}` : YIELD_HINT} data-testid="yield-mark">
	<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M8 2.5v7M5 6.5l3 3 3-3M3 11v2.5h10V11" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" /></svg>
	Yields
</span>

<style>
	.yield-mark {
		display: inline-flex;
		align-items: center;
		gap: 0.2rem;
		padding: 0 var(--space-xxs);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 14%, transparent);
		color: var(--wf-output, var(--tone-amber));
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		letter-spacing: normal;
		text-transform: none;
		white-space: nowrap;
	}
</style>
