<script lang="ts">
	import type { Announcer } from './liveAnnouncements.svelte';

	/** The polite live region of the thread (IMM-2402); what it says is decided by the Announcer. */
	let { announcer }: { announcer: Announcer } = $props();
</script>

<div class="live" role="status" aria-live="polite" aria-atomic="true" data-testid="thread-live">{announcer.message}</div>

<style>
	.live {
		position: absolute;
		width: 1px;
		height: 1px;
		margin: -1px;
		padding: 0;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
