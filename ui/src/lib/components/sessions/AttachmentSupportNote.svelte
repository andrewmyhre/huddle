<script lang="ts">
	import type { AttachmentTray } from './attachmentTray.svelte';
	import { unsupportedNote, type InputSupport } from '$lib/modelInput';

	/**
	 * The one-line note under the thumbnails when the session's model cannot read an attached image or PDF
	 * (IMM-2718). It is separate from Composer so the composer's other work (drop, paste) merges around it: Composer
	 * only mounts this with its tray and the model's support. Delivery itself is the server's, on the same answer.
	 */
	let { tray, support }: { tray: AttachmentTray; support: InputSupport } = $props();
	const note = $derived(unsupportedNote(tray.items, support));
</script>

{#if note}<p class="support-note" role="status" data-testid="attach-support-note">{note}</p>{/if}

<style>
	.support-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}
</style>
