<script lang="ts">
	/** The side-menu glyph (IMM-3065): a window with a panel divider on the left. It replaces the hamburger on the phone's
	 *  open and close controls. It takes its colour from the button (`currentColor`). */
	let { size = 22 }: { size?: number } = $props();
</script>

<svg data-testid="side-menu-icon" viewBox="0 0 24 24" width={size} height={size} fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><rect x="3" y="4" width="18" height="16" rx="2" /><path d="M9 4v16" /></svg>
