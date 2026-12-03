<script lang="ts">
	import { PARTICIPANTS_ICON } from '$lib/routing';
	import { isShared, sharedLabel } from '$lib/participantsGlyph';

	/**
	 * The participants glyph beside a shared session's title (IMM-2713): the same icon as the Participants tab. Drawn
	 * only when more than one person is in the session. The text alternative is real text, hidden from sight, so a
	 * screen reader does not depend on the icon; the tooltip says the same.
	 */
	let { count, size = 14 }: { count?: number; size?: number } = $props();
</script>

{#if isShared(count)}
	<span class="shared" data-testid="shared-glyph" title={sharedLabel(count as number)}>
		<svg viewBox="0 0 24 24" width={size} height={size} aria-hidden="true" focusable="false"><path d={PARTICIPANTS_ICON} /></svg>
		<span class="visually-hidden">{sharedLabel(count as number)}</span>
	</span>
{/if}

<style>
	.shared {
		display: inline-flex;
		flex: none;
		align-items: center;
		color: var(--ink-dim);
	}

	svg {
		fill: none;
		stroke: currentColor;
		stroke-width: 2;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
</style>
