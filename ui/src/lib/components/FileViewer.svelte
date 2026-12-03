<script lang="ts">
	import { ApiError, problemText, projectFileUrl, projectFileViewPath, readProjectFileHead } from '$lib/api';
	import { FRAME_SANDBOX, FRAME_SLOW_MS, VIEW_CAP_BYTES, decodeText, formatSize, isFramed, viewKind } from '$lib/files';

	/**
	 * The viewer for one project file (IMM-2430, IMM-2687). File content is
	 * untrusted (agents and users write it), so it never reaches this page's DOM
	 * as HTML:
	 *
	 *  - Markdown, HTML and text are shown in an <iframe sandbox="allow-scripts
	 *    allow-popups"> whose src is the file's `?view=1` link. The API answers
	 *    that with a 302 to `/view/{token}/{path}`, a page served with a CSP
	 *    `sandbox` and no `allow-same-origin`, so it has an opaque origin and
	 *    cannot act as the viewer. This frame never gets `allow-same-origin`;
	 *  - the SOURCE of those files, and SVG, is fetched as bytes, decoded and
	 *    shown as a text node inside <pre> (`{text}`, never `{@html}`);
	 *  - an image is an <img> on the content route, which the API answers inline
	 *    only for png, jpeg, gif, webp and avif (SVG is never one);
	 *  - a file over the cap, a binary file and a PDF are offered as a download.
	 */
	let {
		projectID,
		path,
		name,
		link
	}: {
		projectID: string;
		/** The file's path in the project. */
		path: string;
		name: string;
		/** The file's link to share: the project's Files tab at this file (projectFilesHref, IMM-2779). */
		link: string;
	} = $props();

	type State =
		| { kind: 'loading' }
		| { kind: 'frame' }
		| { kind: 'text'; text: string }
		| { kind: 'image' }
		| { kind: 'download'; why: 'pdf' | 'large' | 'binary' | 'broken-image'; size?: number }
		| { kind: 'missing' }
		| { kind: 'forbidden' }
		| { kind: 'unavailable' }
		| { kind: 'error'; message: string };

	const type = $derived(viewKind(name));
	let view = $state<State>({ kind: 'loading' });
	let showSource = $state(false);
	/** The decoded source of a framed file: null until it is fetched (a text file has it already). */
	let source = $state<string | null>(null);
	/** Why the source cannot be shown, when it cannot ('' while loading or when fine). */
	let sourceNote = $state('');
	let sourceBusy = $state(false);
	/** The frame has fired `load`. An opaque frame cannot report an error, so a slow one is all there is to see. */
	let frameLoaded = $state(false);
	let frameSlow = $state(false);
	let retry = $state(0);
	let run = 0;
	let aborter: AbortController | undefined;
	let slowTimer: ReturnType<typeof setTimeout> | undefined;
	let copied = $state<'' | 'done' | 'failed'>('');

	const contentUrl = $derived(projectFileUrl(projectID, path, 'content'));
	const downloadUrl = $derived(projectFileUrl(projectID, path, 'download'));
	/** The stable chromeless link: the frame's src and "Open full page" (Copy link copies the project Files link, `link`). */
	const viewHref = $derived(projectFileViewPath(projectID, path));

	function clearSlow() {
		if (slowTimer !== undefined) clearTimeout(slowTimer);
		slowTimer = undefined;
	}

	function startFrame() {
		clearSlow();
		frameLoaded = false;
		frameSlow = false;
		slowTimer = setTimeout(() => {
			if (!frameLoaded) frameSlow = true;
		}, FRAME_SLOW_MS);
	}

	function failure(e: unknown): State {
		if (e instanceof ApiError && e.status === 503) return { kind: 'unavailable' };
		if (e instanceof ApiError && e.status === 404) return { kind: 'missing' };
		if (e instanceof ApiError && e.status === 403) return { kind: 'forbidden' };
		return { kind: 'error', message: (e instanceof ApiError && problemText(e.problem)) || 'Could not load the file. Please try again.' };
	}

	async function load() {
		const mine = ++run;
		aborter?.abort();
		aborter = undefined;
		clearSlow();
		showSource = false;
		source = null;
		sourceNote = '';
		sourceBusy = false;
		frameLoaded = false;
		frameSlow = false;
		if (type === 'image') {
			view = { kind: 'image' };
			return;
		}
		if (type === 'pdf') {
			view = { kind: 'download', why: 'pdf' };
			return;
		}
		// Markdown and HTML go straight to the frame; the server renders them and
		// its own limits apply. Their source is read only if asked for.
		if (type === 'markdown' || type === 'html') {
			view = { kind: 'frame' };
			startFrame();
			return;
		}
		// Text (and SVG, whose source is all it shows) is read first, so a binary
		// file or one over the cap is a download rather than a frame the server refuses.
		view = { kind: 'loading' };
		const ctl = (aborter = new AbortController());
		try {
			const head = await readProjectFileHead(projectID, path, VIEW_CAP_BYTES, { signal: ctl.signal });
			if (mine !== run) return;
			if (head.tooLarge) {
				view = { kind: 'download', why: 'large', size: head.size };
				return;
			}
			const text = decodeText(head.bytes);
			if (text === null) {
				view = { kind: 'download', why: 'binary', size: head.size };
			} else if (text !== '' && isFramed(type)) {
				source = text;
				view = { kind: 'frame' };
				startFrame();
			} else {
				view = { kind: 'text', text };
			}
		} catch (e) {
			if (mine !== run) return;
			view = failure(e);
		}
	}

	/** Reads the source of a framed file the first time "Show source" is pressed. */
	async function loadSource() {
		if (source !== null || sourceBusy) return;
		const mine = run;
		sourceBusy = true;
		sourceNote = '';
		const ctl = (aborter = new AbortController());
		try {
			const head = await readProjectFileHead(projectID, path, VIEW_CAP_BYTES, { signal: ctl.signal });
			if (mine !== run) return;
			const text = head.tooLarge ? null : decodeText(head.bytes);
			if (head.tooLarge) sourceNote = `The source is too large to show here. (${formatSize(head.size)})`;
			else if (text === null) sourceNote = 'This file is not text, so its source cannot be shown here.';
			else source = text;
		} catch (e) {
			if (mine !== run) return;
			const f = failure(e);
			sourceNote = { unavailable: 'Files are not available yet.', missing: 'There is no such file.', forbidden: "You do not have access to this project's files." }[f.kind as string] ?? (f.kind === 'error' ? f.message : 'Could not load the source.');
		} finally {
			if (mine === run) sourceBusy = false;
		}
	}

	function toggleSource() {
		showSource = !showSource;
		if (showSource) void loadSource();
	}

	$effect(() => () => {
		aborter?.abort();
		clearSlow();
	});

	$effect(() => {
		path;
		name;
		retry; // read, so Try again re-runs the load
		load();
	});

	async function copyLink() {
		try {
			// The one link form, the project's Files tab at the file (IMM-2779); Open full page is the chromeless one.
			await navigator.clipboard.writeText(window.location.origin + link);
			copied = 'done';
		} catch {
			copied = 'failed';
		}
	}

	const why = {
		pdf: 'A PDF opens in your PDF viewer once downloaded.',
		large: 'This file is too large to show here.',
		binary: 'This file is not text, so it cannot be shown here.',
		'broken-image': 'This image could not be drawn.'
	} as const;
</script>

<section class="viewer" aria-label={`File ${name}`}>
	<div class="bar">
		<h2>{name}</h2>
		<div class="actions">
			{#if view.kind === 'frame'}
				<a class="button" href={viewHref} target="_blank" rel="noopener noreferrer">Open full page</a>
				<button type="button" class="button" aria-pressed={showSource} onclick={toggleSource}>{showSource ? 'Show rendered' : 'Show source'}</button>
			{/if}
			<button type="button" class="button" onclick={copyLink}>Copy link</button>
			<a class="button" href={downloadUrl} download aria-label={`Download ${name}`}>Download</a>
		</div>
	</div>
	{#if copied === 'done'}
		<p role="status" class="calm">Link copied.</p>
	{:else if copied === 'failed'}
		<p role="alert" class="error">Could not copy the link. Your browser refused clipboard access.</p>
	{/if}

	{#if view.kind === 'loading'}
		<p role="status">Loading file…</p>
	{:else if view.kind === 'frame'}
		{#if showSource}
			{#if source === null}
				{#if sourceNote !== ''}
					<p role="status" class="calm">{sourceNote}</p>
				{:else}
					<p role="status">Loading source…</p>
				{/if}
			{:else if source === ''}
				<p role="status" class="calm">This file is empty.</p>
			{:else}
				<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
				<pre class="text" role="region" tabindex="0" aria-label={`Source of ${name}`}>{source}</pre>
			{/if}
		{:else}
			<!-- No allow-same-origin, ever: see FRAME_SANDBOX. -->
			<iframe class="frame" title={`Rendered ${name}`} sandbox={FRAME_SANDBOX} referrerpolicy="no-referrer" src={viewHref} onload={() => { frameLoaded = true; frameSlow = false; clearSlow(); }}></iframe>
			{#if frameSlow}
				<p role="status" class="calm slow">
					This page is taking a long time to load, and the frame cannot say why.
					<a href={viewHref} target="_blank" rel="noopener noreferrer">Open the page in its own tab</a> or use Show source.
				</p>
			{/if}
		{/if}
	{:else if view.kind === 'text'}
		{#if view.text === ''}
			<p role="status" class="calm">This file is empty.</p>
		{:else}
			<!-- svelte-ignore a11y_no_noninteractive_tabindex -->
			<pre class="text" role="region" tabindex="0" aria-label={`Contents of ${name}`}>{view.text}</pre>
		{/if}
	{:else if view.kind === 'image'}
		<img class="image" src={contentUrl} alt={name} onerror={() => (view = { kind: 'download', why: 'broken-image' })} />
	{:else if view.kind === 'download'}
		<p role="status" class="calm">{why[view.why]}{view.size !== undefined ? ` (${formatSize(view.size)})` : ''}</p>
		<p><a class="button" href={downloadUrl} download>Download {name}</a></p>
	{:else if view.kind === 'unavailable'}
		<p role="status" class="calm">Files are not available yet.</p>
	{:else if view.kind === 'missing'}
		<p role="alert" class="error">There is no such file.</p>
	{:else if view.kind === 'forbidden'}
		<p role="alert" class="error">You do not have access to this project's files.</p>
	{:else}
		<p role="alert" class="error">{view.message}</p>
		<p><button type="button" class="button" onclick={() => retry++}>Try again</button></p>
	{/if}
</section>

<style>
	.viewer {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-m, 1rem);
	}

	.bar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s, 0.5rem);
	}

	h2 {
		margin: 0;
		font-size: 1.2rem;
		font-family: var(--font-mono);
		overflow-wrap: anywhere;
		min-width: 0;
	}

	.actions {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
	}

	.viewer :global(.button) {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		min-width: 44px;
	}

	.text {
		margin: 0;
		padding: var(--space-m, 1rem);
		overflow: auto;
		max-height: 70vh;
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m, 8px);
		background: var(--surface, transparent);
		color: var(--ink, inherit);
		font-family: var(--font-mono);
		font-size: 0.9rem;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.frame {
		width: 100%;
		/* Fills what is left of the screen below the bar, never shorter than a phone can read. */
		height: max(24rem, calc(100dvh - 14rem));
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m, 8px);
		background: var(--surface, transparent);
	}

	.image {
		max-width: 100%;
		height: auto;
		justify-self: start;
	}

	.calm {
		color: var(--ink-dim);
	}

	.slow a {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}

	.error {
		color: var(--red);
	}
</style>
