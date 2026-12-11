<script lang="ts">
	import { tick } from 'svelte';
	import { createApiClient, projectFileUrl } from '$lib/api';
	import { attachmentKind, thumbnailable } from '$lib/attachmentFiles';
	import { formatSize } from '$lib/files';
	import AttachmentChip from './AttachmentChip.svelte';
	import { attachmentFiles as shared, shownName, type AttachmentFiles, type Resolved } from '$lib/attachmentFiles.svelte';
	import type { ProjectAttachment } from '$lib/attachmentFiles';
	import AttachmentMenu from './AttachmentMenu.svelte';
	import ImageLightbox from './ImageLightbox.svelte';

	/**
	 * One project-file attachment of a message in the log (IMM-2434): its name,
	 * what the file is now (checked against the project's files, so a move or
	 * delete made anywhere shows), and the menu. A file that is not there has no
	 * menu: it can neither be opened nor changed, and the row says it is moved or
	 * deleted. A file the log cannot read (no access, files not set up) keeps
	 * Open and Open folder, which need no answer from it.
	 *
	 * IMM-2848: an image is drawn inline, fitted to the row's width, and a tap opens it full size (the content route,
	 * which answers inline for an image); any other file is a chip with an icon, its name and size, and a tap opens
	 * or downloads it. An image that will not load falls back to the chip.
	 *
	 * IMM-2852: the <img> is the bounded thumbnail (the thumb route, same authorization as content) and falls back to the
	 * original when the thumbnail fails (a type or size it will not make); a plain tap opens the original in an overlay
	 * (a modified click or a middle click keeps the link's new tab). The box is reserved from the recorded width and
	 * height (aspect-ratio, fitted to the column with a maximum height), else the fixed box of IMM-2851.
	 */
	let {
		projectID,
		organization,
		slug,
		attachment,
		files = shared,
		readonly = false
	}: {
		projectID: string;
		organization?: string;
		/** The project's slug: the menu's links go to its Files tab (IMM-2779). */
		slug: string;
		attachment: ProjectAttachment;
		files?: AttachmentFiles;
		/** IMM-3214: the menu has only Open and Open folder, no Move or Delete. */
		readonly?: boolean;
	} = $props();

	// The URL the browser failed to load (IMM-2850): the image is only given up on for that URL, so a move to a
	// readable path, or the file coming back, draws the <img> again.
	let failedUrl = $state('');
	// The thumbnail URL that failed: the original is then drawn instead (IMM-2852).
	let thumbFailedUrl = $state('');
	let zoomed = $state(false);
	let resolved = $state<Resolved>({ state: 'checking', path: '' });
	let run = 0;
	let note: HTMLElement | undefined = $state();
	let was: Resolved['state'] = 'checking';

	// When the file goes (a delete from the menu), the menu that had focus goes with it: focus moves to the row's
	// status text, not to the page. Only when focus was lost (it fell to the body), never stolen.
	$effect(() => {
		const now = resolved.state;
		if (was === 'present' && now === 'missing') {
			void tick().then(() => {
				const a = document.activeElement;
				if (note && (!a || a === document.body)) note.focus();
			});
		}
		was = now;
	});

	$effect(() => {
		files.version; // read, so a move or delete anywhere in the log checks again
		const path = attachment.path;
		const mine = ++run;
		files.resolve(organization ? createApiClient({ organization }) : undefined, projectID, path).then((r) => {
			if (mine !== run) return;
			resolved = r;
			// Gone: whatever comes back at this path is a new file to try.
			if (r.state === 'missing') failedUrl = '';
		});
	});

	const at = $derived(resolved.path === '' ? attachment.path : resolved.path);
	const label = $derived(shownName(attachment.name, attachment.path, at));
	const sizeText = $derived(attachment.size === undefined ? '' : formatSize(attachment.size));
	const kind = $derived(attachmentKind(attachment.name, attachment.mediaType));
	const readable = $derived(resolved.state === 'checking' || resolved.state === 'present');
	const url = $derived(projectFileUrl(projectID, at, 'content'));
	const thumbUrl = $derived(projectFileUrl(projectID, at, 'thumb'));
	const useThumb = $derived(thumbnailable(attachment.name, attachment.mediaType) && thumbFailedUrl !== thumbUrl);
	const imgSrc = $derived(useThumb ? thumbUrl : url);
	const showImage = $derived(kind === 'image' && readable && failedUrl !== url);
	// The recorded size, when both sides are there: the box takes its shape from it.
	const sized = $derived(attachment.width !== undefined && attachment.height !== undefined);

	function onerror() {
		if (useThumb) thumbFailedUrl = thumbUrl;
		else failedUrl = url;
	}

	// A plain tap opens the overlay; a modified click or a middle click is the browser's (the link opens a new tab).
	function open(e: MouseEvent) {
		if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
		e.preventDefault();
		zoomed = true;
	}
	// A chip that opens the file only while the file is known to be there; a file the log cannot read keeps the link (the route says).
	const chipHref = $derived(resolved.state === 'present' || resolved.state === 'unknown' ? url : undefined);
</script>

<li class="att" class:shot={showImage} data-state={resolved.state} data-how={resolved.how} data-kind={kind}>
	{#if showImage}
		<a
			class="pic"
			class:sized
			style={sized ? `--w: ${attachment.width}; --h: ${attachment.height}` : undefined}
			href={url}
			target="_blank"
			rel="noopener"
			aria-label={`Open ${label} full size`}
			onclick={open}
		>
			<img src={imgSrc} alt={label} loading="lazy" {onerror} />
		</a>
		<span class="cap"><span class="name">{label}</span>{#if sizeText}<span class="sz">{sizeText}</span>{/if}</span>
	{:else if resolved.state === 'missing' || resolved.state === 'folder'}
		<span class="name">{label}</span>
	{:else}
		<AttachmentChip name={label} size={attachment.size} mediaType={attachment.mediaType} href={chipHref} />
	{/if}
	{#if zoomed && showImage}
		<ImageLightbox src={url} alt={label} onclose={() => (zoomed = false)} />
	{/if}
	{#if resolved.state === 'checking'}
		<span class="note" role="status">Checking…</span>
	{:else if resolved.state === 'missing'}
		<span class="note gone" role="status" tabindex="-1" bind:this={note}>{resolved.how === 'deleted' ? 'Deleted' : 'Moved or deleted'}</span>
	{:else}
		{#if resolved.how === 'moved'}<span class="note">Moved to {at}</span>{/if}
		<AttachmentMenu {projectID} {slug} {organization} name={label} {resolved} {files} {readonly} />
	{/if}
</li>

<style>
	.att {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		list-style: none;
		min-height: var(--touch, 44px);
		color: var(--ink);
	}

	.name {
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.att.shot {
		display: grid;
		justify-items: start;
		/* A definite column (20rem, or the row if narrower), so the box's width does not depend on the image. */
		grid-template-columns: minmax(0, 20rem);
		gap: 0.25rem;
	}

	.pic {
		display: block;
		max-width: 100%;
		line-height: 0;
		border: var(--edge-width) solid var(--border);
		border-radius: 0.35rem;
		overflow: hidden;
	}

	/*
	 * A box of one fixed size, drawn before the image loads and kept after it (IMM-2851): the message has no image
	 * dimensions, so the box cannot match them, but a box that never changes cannot shift the thread, and the
	 * scroll-to-bottom on open lands on the true bottom. The image is fitted inside it, whole.
	 */
	.pic {
		box-sizing: border-box;
		width: 100%;
		height: min(15rem, 45vh);
		background: var(--surface);
	}

	/*
	 * IMM-2852: the message recorded the image's size, so the box has the picture's shape: as wide as the column but
	 * no wider than the width at which the picture is 24rem (or 70vh) tall, its height from aspect-ratio. Both come
	 * from the recorded numbers alone, so the box is the same before and after the bytes arrive and a portrait
	 * screenshot is not letterboxed into the fixed 4:3 box.
	 */
	.pic.sized {
		width: min(100%, calc(min(24rem, 70vh) * var(--w) / var(--h)));
		height: auto;
		aspect-ratio: var(--w) / var(--h);
	}

	.pic img {
		display: block;
		width: 100%;
		height: 100%;
		object-fit: contain;
	}

	.cap {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem;
		min-width: 0;
	}

	.sz {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.note {
		color: var(--ink);
		font-size: var(--text-s, 0.85rem);
	}

	.gone {
		text-decoration: none;
		font-style: italic;
	}
</style>
