<script lang="ts">
	import type { AttachmentKind } from '$lib/attachmentFiles';

	/**
	 * The icon of a file chip (IMM-2848): one inline SVG per kind, drawn in the current colour. The UI has no icon
	 * set, and four small glyphs do not earn a dependency. Decorative: the chip's text carries the name and type.
	 */
	let { kind, size = 22 }: { kind: AttachmentKind; size?: number } = $props();
</script>

<svg class="ficon" data-kind={kind} viewBox="0 0 24 24" width={size} height={size} aria-hidden="true" focusable="false">
	<path fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" d="M6 3h8l4 4v14H6zM14 3v4h4" />
	{#if kind === 'pdf'}
		<path fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" d="M8.5 16.5c1.5-1 3-3.5 3.5-6 .5 2.5 2 4.5 3.5 5-2-.3-4.5.2-7 1z" />
	{:else if kind === 'archive'}
		<path fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" d="M10 7v1.5M12 9v1.5M10 11v1.5M12 13v1.5M10 15h2v2h-2z" />
	{:else if kind === 'text'}
		<path fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" d="M9 12h6M9 15h6M9 18h4" />
	{:else if kind === 'image'}
		<path fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round" d="M8 17l3-4 2 2.5 1.5-2 2 3.5z" />
	{/if}
</svg>

<style>
	.ficon {
		flex: none;
	}
</style>
