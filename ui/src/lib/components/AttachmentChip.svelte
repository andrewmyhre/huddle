<script lang="ts">
	import { attachmentKind } from '$lib/attachmentFiles';
	import { formatSize } from '$lib/files';
	import FileTypeIcon from './FileTypeIcon.svelte';

	/**
	 * A file attachment drawn as a chip (IMM-2848): a file-type icon, the name and the size. With `href` the chip is
	 * a link that opens the file (the files route shows a PDF inline and downloads every other type); without, it is
	 * plain text (an attachment fetched by URL keeps no bytes to open).
	 */
	let {
		name,
		size,
		mediaType,
		href
	}: { name: string; size?: number; mediaType?: string; href?: string } = $props();

	const kind = $derived(attachmentKind(name, mediaType));
	const sizeText = $derived(size === undefined ? '' : formatSize(size));
</script>

{#if href}
	<a class="chip" {href} target="_blank" rel="noopener" data-testid="attachment-chip" data-kind={kind} aria-label={`Open ${name}${sizeText ? `, ${sizeText}` : ''}`}>
		<FileTypeIcon {kind} />
		<span class="nm">{name}</span>
		{#if sizeText}<span class="sz">{sizeText}</span>{/if}
	</a>
{:else}
	<span class="chip" data-testid="attachment-chip" data-kind={kind}>
		<FileTypeIcon {kind} />
		<span class="nm">{name}</span>
		{#if sizeText}<span class="sz">{sizeText}</span>{/if}
	</span>
{/if}

<style>
	.chip {
		display: inline-flex;
		align-items: center;
		gap: 0.45rem;
		min-width: 0;
		max-width: 100%;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		box-sizing: border-box;
		border: var(--edge-width) solid var(--border);
		border-radius: 0.35rem;
		color: var(--ink);
		text-decoration: none;
	}

	a.chip:hover {
		background: color-mix(in srgb, currentColor 8%, transparent);
	}

	.nm {
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.sz {
		flex: none;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}
</style>
