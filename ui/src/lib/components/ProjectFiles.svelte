<script lang="ts">
	import { ApiError, createApiClient, listProjectFiles, problemText, projectFileUrl, type ProjectFileEntry } from '$lib/api';
	import { onDestroy, tick, untrack } from 'svelte';
	import FileViewer from './FileViewer.svelte';
	import FileDialog from './FileDialog.svelte';
	import {
		FileActionError,
		MAX_UPLOAD_BYTES,
		actionErrorText,
		deleteProjectEntry,
		destinationPath,
		makeProjectFolder,
		moveProjectFile,
		nameProblem,
		splitPath,
		uploadProjectFile,
		zipPreflight,
		zipUrl,
		type ZipPreflight
	} from '$lib/filesManage';
	import { PROJECT_TABS, projectFilesHref } from '$lib/routing';
	import { filesOfDrop } from '$lib/dropFiles';
	import { folderCrumbs, folderPath, formatSize, joinPath, mergeEntries, sortEntries } from '$lib/files';
	import { openFilesStream } from '$lib/filesStream';
	import { FILE_ICONS } from '$lib/fileIcons';

	/**
	 * A project's Files tab (IMM-2429): one folder at a time, the folder in the
	 * URL's `?path=` so a folder is a link and Back goes up a level of history.
	 * Folders are links; a file is a link to the viewer (IMM-2430), the same
	 * folder `?path=` plus `&file=<name>`, so Back returns to the folder, with a
	 * download link beside it. A 503 is the files broker not being
	 * set up yet: said calmly, not as an error.
	 */
	let {
		projectID,
		slug,
		organization,
		path = '',
		file = ''
	}: {
		projectID: string;
		/** The project's slug: every folder and file link is `/projects/<slug>?tab=files...` (projectFilesHref, IMM-2779). */
		slug: string;
		organization?: string;
		/** The folder, relative to the project's folder; '' is the root. Tidied by folderPath. */
		path?: string;
		/**
		 * The file to view; '' shows the listing. A path from the project's root (`docs/notes.md`, the form agents
		 * link), whose folder then wins over `path`, or a bare name in `path`'s folder (the older form).
		 */
		file?: string;
	} = $props();

	type State =
		| { kind: 'loading' }
		| { kind: 'ready'; entries: ProjectFileEntry[]; truncated: boolean }
		| { kind: 'unavailable' }
		| { kind: 'missing' }
		| { kind: 'forbidden' }
		| { kind: 'error'; message: string };

	const FOLDER_ICON = PROJECT_TABS.find((t) => t.id === 'files')?.icon ?? '';

	let view = $state<State>({ kind: 'loading' });
	let run = 0;
	let retry = $state(0);

	/** The file to view, split into its folder and name; null when `file` names none (empty, or a `.` or `..` segment). */
	const target = $derived.by(() => {
		const segs = file.split('/').filter((x) => x !== '');
		if (segs.length === 0 || segs.some((x) => x === '.' || x === '..')) return null;
		const name = segs[segs.length - 1];
		return { dir: segs.length === 1 ? folderPath(path) : segs.slice(0, -1).join('/'), name };
	});
	const dir = $derived(target ? target.dir : folderPath(path));
	const crumbs = $derived(folderCrumbs(dir));

	/** The link to a folder of this tab ('' is the root, the tab's own path). */
	const folderHref = (p: string) => projectFilesHref({ slug, organization_slug: organization }, { path: p });

	/** The link to the viewer of a file: its folder's link plus the file's name. */
	const fileHref = (folder: string, name: string) => projectFilesHref({ slug, organization_slug: organization }, { path: folder, file: joinPath(folder, name) });
	const viewing = $derived(target ? target.name : '');

	/** The folder the ready list on screen is of: a reload of the same folder keeps the list (IMM-2563). */
	let shownDir = $state<string | null>(null);

	/** Puts a listing on screen, merged by name into the list there so unchanged rows keep their DOM nodes. */
	function apply(listing: { entries?: ProjectFileEntry[] | null; truncated?: boolean }) {
		const sorted = sortEntries(listing.entries ?? []);
		const entries = view.kind === 'ready' ? (mergeEntries(view.entries, sorted) as ProjectFileEntry[]) : sorted;
		const truncated = listing.truncated === true;
		if (view.kind === 'ready' && entries === view.entries && truncated === view.truncated) return;
		view = { kind: 'ready', entries, truncated };
		const names = new Set(entries.map((e) => e.name));
		selected = selected.filter((n) => names.has(n));
	}

	async function load(folder: string) {
		const mine = ++run;
		const quiet = view.kind === 'ready' && shownDir === folder;
		if (!quiet) view = { kind: 'loading' };
		try {
			const listing = await listProjectFiles(createApiClient({ organization }), projectID, folder);
			if (mine !== run) return;
			apply(listing);
			shownDir = folder;
			// apply() dropped any selected name that is gone: a zip of it would 404.
			await tick();
			if (mine === run && (!document.activeElement || document.activeElement === document.body)) heading?.focus();
		} catch (e) {
			if (mine !== run) return;
			if (e instanceof ApiError && e.status === 503) view = { kind: 'unavailable' };
			else if (e instanceof ApiError && e.status === 404) view = { kind: 'missing' };
			else if (e instanceof ApiError && e.status === 403) view = { kind: 'forbidden' };
			else view = { kind: 'error', message: (e instanceof ApiError && problemText(e.problem)) || 'Could not load the files. Please try again.' };
		}
	}

	$effect(() => {
		const folder = dir;
		retry; // read, so Try again re-runs the load
		organization; // read, so a change of project or organization loads again
		projectID;
		if (viewing === '') untrack(() => load(folder));
	});

	// Live updates (IMM-2563): while a folder's list is on screen the server pushes its listing
	// whenever it changes, and it is merged in by name. A folder that is gone shows the missing state.
	let liveDown = $state(false);
	const live = $derived(viewing === '' && view.kind === 'ready' && shownDir === dir);
	$effect(() => {
		if (!live) return;
		const folder = untrack(() => dir);
		const id = untrack(() => projectID);
		const close = openFilesStream(id, folder, {
			onListing: (l) => apply(l),
			onGone: () => (view = { kind: 'missing' }),
			onStale: (v) => (liveDown = v),
			reload: () => reload()
		});
		return () => {
			close();
			liveDown = false;
		};
	});

	// ---- Managing files (IMM-2431) ----
	// The UI does not know the caller's role, so write actions are always shown
	// and a caller without the permission is told so by the API's 403.

	type Dialog =
		| { kind: 'mkdir' }
		| { kind: 'move'; entry: ProjectFileEntry }
		| { kind: 'delete'; entry: ProjectFileEntry }
		| { kind: 'replace'; name: string }
		| { kind: 'zip'; paths: string[]; check: ZipPreflight | null; error: string };

	let dialog = $state<Dialog | null>(null);
	let dialogError = $state('');
	let busy = $state(false);
	let notice = $state('');
	let problem = $state('');
	let retryFn = $state<(() => void) | null>(null);
	let fieldValue = $state('');
	let selected = $state<string[]>([]);
	let fileInput: HTMLInputElement | undefined = $state();
	let dragging = $state(false);
	let heading: HTMLElement | undefined = $state();
	let uploadAbort: AbortController | null = null;
	let zipAbort: AbortController | null = null;

	// Leaving the page stops an upload in flight, a preflight and a pending Replace prompt.
	onDestroy(() => {
		uploadAbort?.abort();
		zipAbort?.abort();
		replaceAnswer?.(false);
	});
	let replaceAnswer: ((replace: boolean) => void) | null = null;

	const reload = () => retry++;

	function fail(e: unknown, what: string, again: (() => void) | null = null) {
		problem = actionErrorText(e, what);
		retryFn = again && e instanceof FileActionError && e.status === 503 ? again : null;
	}

	const askReplace = (name: string) =>
		new Promise<boolean>((resolve) => {
			replaceAnswer = resolve;
			dialog = { kind: 'replace', name };
		});

	function answerReplace(replace: boolean) {
		const r = replaceAnswer;
		replaceAnswer = null;
		dialog = null;
		r?.(replace);
	}

	const FOLDERS_TEXT = 'Folders cannot be uploaded yet; drop files.';

	async function uploadAll(list: File[], folders = 0) {
		const abort = new AbortController();
		uploadAbort = abort;
		problem = folders > 0 ? FOLDERS_TEXT : '';
		notice = '';
		retryFn = null;
		busy = true;
		let done = 0;
		try {
			for (let i = 0; i < list.length; i++) {
				const f = list[i];
				const target = joinPath(dir, f.name);
				if (abort.signal.aborted) break;
				if (view.kind === 'ready' && view.entries.some((x) => x.name === f.name && x.kind === 'dir')) {
					problem = `${f.name} is a folder here, so a file cannot take its name. Rename the file and try again.`;
					continue;
				}
				if (f.size > MAX_UPLOAD_BYTES) {
					problem = `${f.name} is ${formatSize(f.size)}, over the 25 MB limit, and was not uploaded.`;
					continue;
				}
				notice = `Uploading ${f.name}${list.length > 1 ? ` (${i + 1} of ${list.length})` : ''}…`;
				try {
					await uploadProjectFile(projectID, target, f, { signal: abort.signal });
					done++;
				} catch (e) {
					if (e instanceof FileActionError && e.status === 409) {
						notice = '';
						if (!(await askReplace(f.name))) continue;
						notice = `Replacing ${f.name}…`;
						try {
							await uploadProjectFile(projectID, target, f, { replace: true, signal: abort.signal });
							done++;
						} catch (e2) {
							if (abort.signal.aborted) break;
							if (e2 instanceof FileActionError && e2.status === 409) {
								problem = `${f.name} is a folder here, so it cannot be replaced by a file.`;
								continue;
							}
							fail(e2, `replace ${f.name}`, () => uploadAll(list.slice(i)));
							break;
						}
					} else {
						if (abort.signal.aborted) break;
						fail(e, `upload ${f.name}`, () => uploadAll(list.slice(i)));
						break;
					}
				}
			}
		} finally {
			if (uploadAbort === abort) uploadAbort = null;
			busy = false;
			notice = done > 0 ? `Uploaded ${done} file${done === 1 ? '' : 's'}.` : '';
			if (done > 0) reload();
		}
	}

	function onPick(e: Event) {
		const input = e.currentTarget as HTMLInputElement;
		const list = Array.from(input.files ?? []);
		input.value = '';
		if (list.length > 0) uploadAll(list);
	}

	function onDrop(e: DragEvent) {
		e.preventDefault();
		dragging = false;
		if (busy) return;
		const { files: list, folders } = filesOfDrop(e.dataTransfer);
		if (list.length > 0) uploadAll(list, folders);
		else if (folders > 0) problem = FOLDERS_TEXT;
	}

	function openDialog(d: Dialog, initial = '') {
		dialogError = '';
		fieldValue = initial;
		dialog = d;
	}

	function closeDialog() {
		// The replace prompt is asked mid-upload, while busy; answering it is how the upload goes on.
		if (dialog?.kind === 'replace') answerReplace(false);
		else if (dialog?.kind === 'zip') {
			// The size check can run long: closing it abandons the request and its answer.
			zipAbort?.abort();
			zipAbort = null;
			dialog = null;
		} else if (!busy) dialog = null;
	}

	/** Runs a dialog's action: busy while it runs, the dialog closed and the list refreshed on success, the error shown in the dialog on failure. */
	async function perform(what: string, action: () => Promise<void>, done: string) {
		busy = true;
		dialogError = '';
		try {
			await action();
			dialog = null;
			problem = '';
			notice = done;
			reload();
		} catch (e) {
			dialogError = actionErrorText(e, what);
		} finally {
			busy = false;
		}
	}

	function submitMkdir(ev: Event) {
		ev.preventDefault();
		const name = fieldValue.trim();
		const bad = nameProblem(name);
		if (bad !== '') {
			dialogError = bad;
			return;
		}
		perform(`create the folder ${name}`, () => makeProjectFolder(projectID, joinPath(dir, name)), `Created the folder ${name}.`);
	}

	function submitMove(ev: Event) {
		ev.preventDefault();
		if (dialog?.kind !== 'move') return;
		const from = joinPath(dir, dialog.entry.name);
		const to = destinationPath(fieldValue);
		if ('error' in to) {
			dialogError = to.error;
			return;
		}
		if (to.path === from) {
			dialogError = 'That is where it already is.';
			return;
		}
		perform(`move ${dialog.entry.name}`, () => moveProjectFile(projectID, from, to.path), `Moved ${dialog.entry.name} to ${to.path}.`);
	}

	function confirmDelete() {
		if (dialog?.kind !== 'delete') return;
		const { entry } = dialog;
		perform(`delete ${entry.name}`, () => deleteProjectEntry(projectID, joinPath(dir, entry.name), entry.kind === 'dir'), `Deleted ${entry.name}.`);
	}

	// Selection: names in the open folder; cleared when the folder changes.
	$effect(() => {
		dir;
		selected = [];
	});
	const selectable = $derived(view.kind === 'ready' ? view.entries.filter((e) => e.kind === 'file' || e.kind === 'dir').map((e) => e.name) : []);
	const allSelected = $derived(selectable.length > 0 && selectable.every((n) => selected.includes(n)));
	const toggle = (name: string) => (selected = selected.includes(name) ? selected.filter((n) => n !== name) : [...selected, name]);
	const toggleAll = () => (selected = allSelected ? [] : [...selectable]);

	async function startZip(only?: string[]) {
		const paths = only ?? (selected.length > 0 ? selected.map((n) => joinPath(dir, n)) : [dir === '' ? '.' : dir]);
		dialogError = '';
		dialog = { kind: 'zip', paths, check: null, error: '' };
		zipAbort?.abort();
		const abort = new AbortController();
		zipAbort = abort;
		try {
			const check = await zipPreflight(projectID, paths, { signal: abort.signal });
			if (!abort.signal.aborted && dialog?.kind === 'zip') dialog = { kind: 'zip', paths, check, error: '' };
		} catch (e) {
			if (!abort.signal.aborted && dialog?.kind === 'zip') dialog = { kind: 'zip', paths, check: null, error: actionErrorText(e, 'prepare the zip') };
		} finally {
			if (zipAbort === abort) zipAbort = null;
		}
	}

	const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

	const when = (iso: string) => {
		const d = new Date(iso);
		return Number.isNaN(d.getTime()) ? '' : d.toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' });
	};
</script>

{#snippet glyph(d: string)}
	<svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false">{@html d}</svg>
{/snippet}

<div
	class="files"
	class:dragging
	role="presentation"
	ondragover={(e) => {
		if (viewing === '' && view.kind === 'ready' && e.dataTransfer?.types.includes('Files')) {
			e.preventDefault();
			dragging = true;
		}
	}}
	ondragleave={() => (dragging = false)}
	ondrop={(e) => {
		if (viewing === '' && view.kind === 'ready') onDrop(e);
	}}
>
	<h1 class="visually-hidden" bind:this={heading} tabindex="-1" data-files-focus>Files</h1>

	<nav class="crumbs" aria-label="Folder">
		<ol>
			<li>
				{#if crumbs.length === 0}
					<span aria-current="page">All files</span>
				{:else}
					<a href={folderHref('')}>All files</a>
				{/if}
			</li>
			{#each crumbs as c, i (c.path)}
				<li>
					<span aria-hidden="true">/</span>
					{#if i === crumbs.length - 1}
						<span aria-current="page">{c.name}</span>
					{:else}
						<a href={folderHref(c.path)}>{c.name}</a>
					{/if}
				</li>
			{/each}
		</ol>
	</nav>

	{#if viewing === '' && view.kind === 'ready'}
		<div class="toolbar" role="toolbar" aria-label="Manage files">
			<input bind:this={fileInput} type="file" multiple class="picker" tabindex="-1" aria-hidden="true" onchange={onPick} />
			<button type="button" class="button primary" onclick={() => fileInput?.click()} disabled={busy}>Upload</button>
			<button type="button" class="button" onclick={() => openDialog({ kind: 'mkdir' })} disabled={busy}>New folder</button>
			<button type="button" class="button" onclick={() => startZip()} disabled={busy}>
				{selected.length > 0 ? `Download ${selected.length} selected as zip` : dir === '' ? 'Download all as zip' : 'Download this folder as zip'}
			</button>
			{#if selectable.length > 0}
				<label class="selectall"><input type="checkbox" checked={allSelected} onchange={toggleAll} />Select all</label>
			{/if}
		</div>
		{#if notice !== ''}<p role="status" class="calm">{notice}</p>{/if}
		{#if problem !== ''}
			<p role="alert" class="error">
				{problem}
				{#if retryFn}<button type="button" class="button" onclick={() => retryFn?.()}>Retry</button>{/if}
			</p>
		{/if}
	{/if}

	{#if viewing !== ''}
		<p><a class="back" href={folderHref(dir)}>Back to {dir === '' ? 'all files' : dir}</a></p>
		<FileViewer {projectID} path={joinPath(dir, viewing)} name={viewing} link={projectFilesHref({ slug, organization_slug: organization }, { path: dir, file: joinPath(dir, viewing) })} />
	{:else if view.kind === 'loading'}
		<p role="status">Loading files…</p>
	{:else if view.kind === 'unavailable'}
		<p role="status" class="calm">Files are not available yet.</p>
	{:else if view.kind === 'missing'}
		<p role="alert" class="error">There is no such folder.</p>
		<p><a href={folderHref('')}>Back to all files</a></p>
	{:else if view.kind === 'forbidden'}
		<p role="alert" class="error">You do not have access to this project's files.</p>
	{:else if view.kind === 'error'}
		<p role="alert" class="error">{view.message}</p>
		<p><button type="button" class="button" onclick={() => retry++}>Try again</button></p>
	{:else if view.entries.length === 0}
		<p role="status" class="calm">{dir === '' ? 'No files yet.' : 'This folder is empty.'}</p>
	{:else}
		{#if liveDown}
			<p role="status" class="calm">Live updates are paused. This list may be out of date; trying again.</p>
		{/if}
		{#if view.truncated}
			<p role="status" class="calm">Only the first files are listed. Open a folder to see the rest.</p>
		{/if}
		<ul class="entries" aria-label={dir === '' ? 'Files' : `Files in ${dir}`}>
			{#each view.entries as e (e.name)}
				{@const p = joinPath(dir, e.name)}
				<li class:folder={e.kind === 'dir'}>
					{#if e.kind === 'dir' || e.kind === 'file'}
						<input type="checkbox" class="pick" aria-label={`Select ${e.name}`} checked={selected.includes(e.name)} onchange={() => toggle(e.name)} />
					{:else}
						<span></span>
					{/if}
					{#if e.kind === 'dir'}
						<a class="name" href={folderHref(p)}><svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" focusable="false"><path d={FOLDER_ICON} /></svg><span class="label">{e.name}</span><span class="sr"> (folder)</span></a>
						<span class="meta"><time datetime={e.mod_time}>{when(e.mod_time)}</time></span>
					{:else if e.kind === 'file'}
						<a class="name" href={fileHref(dir, e.name)}><span class="label">{e.name}</span></a>
						<span class="meta">{formatSize(e.size)} <time datetime={e.mod_time}>{when(e.mod_time)}</time></span>
					{:else}
						<span class="name dim"><span class="label">{e.name}</span><span class="sr"> ({e.kind})</span></span>
					{/if}
					{#if e.kind === 'dir' || e.kind === 'file'}
						<span class="actions">
							{#if e.kind === 'file'}
								<a class="act" href={projectFileUrl(projectID, p, 'download')} download aria-label={`Download ${e.name}`} title={`Download ${e.name}`}>{@render glyph(FILE_ICONS.download)}</a>
							{:else}
								<button type="button" class="act" aria-label={`Download ${e.name} as zip`} title={`Download ${e.name} as zip`} onclick={() => startZip([p])} disabled={busy}>{@render glyph(FILE_ICONS.download)}</button>
							{/if}
							<button type="button" class="act" aria-label={`Rename or move ${e.name}`} title={`Rename or move ${e.name}`} onclick={() => openDialog({ kind: 'move', entry: e }, p)} disabled={busy}>{@render glyph(FILE_ICONS.rename)}</button>
							<button type="button" class="act danger" aria-label={`Delete ${e.name}`} title={`Delete ${e.name}`} onclick={() => openDialog({ kind: 'delete', entry: e })} disabled={busy}>{@render glyph(FILE_ICONS.delete)}</button>
						</span>
					{/if}
				</li>
			{/each}
		</ul>
	{/if}
	{#if dialog?.kind === 'mkdir'}
		<FileDialog title="New folder" onclose={closeDialog}>
			<form onsubmit={submitMkdir}>
				<label for="mkdir-name">Folder name{dir === '' ? '' : ` (in ${dir})`}</label>
				<input id="mkdir-name" data-autofocus bind:value={fieldValue} autocomplete="off" aria-describedby={dialogError !== '' ? 'dialog-error' : undefined} />
				{#if dialogError !== ''}<p id="dialog-error" role="alert" class="error">{dialogError}</p>{/if}
				<div class="dialog-actions">
					<button type="button" class="button" onclick={closeDialog} disabled={busy}>Cancel</button>
					<button type="submit" class="button primary" disabled={busy}>{busy ? 'Creating…' : 'Create'}</button>
				</div>
			</form>
		</FileDialog>
	{:else if dialog?.kind === 'move'}
		<FileDialog title={`Rename or move ${dialog.entry.name}`} onclose={closeDialog}>
			<form onsubmit={submitMove}>
				<label for="move-to">New path (inside the project, folders separated by /)</label>
				<input id="move-to" data-autofocus bind:value={fieldValue} autocomplete="off" aria-describedby={dialogError !== '' ? 'dialog-error' : undefined} />
				<p class="calm hint">Change the last part to rename it; change the folders to move it. The folder must already exist.</p>
				{#if dialogError !== ''}<p id="dialog-error" role="alert" class="error">{dialogError}</p>{/if}
				<div class="dialog-actions">
					<button type="button" class="button" onclick={closeDialog} disabled={busy}>Cancel</button>
					<button type="submit" class="button primary" disabled={busy}>{busy ? 'Moving…' : 'Move'}</button>
				</div>
			</form>
		</FileDialog>
	{:else if dialog?.kind === 'delete'}
		<FileDialog title={`Delete ${dialog.entry.name}?`} onclose={closeDialog}>
			<p>
				{#if dialog.entry.kind === 'dir'}
					“{dialog.entry.name}” and everything in it will be deleted. This cannot be undone.
				{:else}
					“{dialog.entry.name}” will be deleted. This cannot be undone.
				{/if}
			</p>
			{#if dialogError !== ''}<p role="alert" class="error">{dialogError}</p>{/if}
			<div class="dialog-actions">
				<button type="button" class="button" data-autofocus onclick={closeDialog} disabled={busy}>Cancel</button>
				<button type="button" class="button danger" onclick={confirmDelete} disabled={busy}>{busy ? 'Deleting…' : 'Delete'}</button>
			</div>
		</FileDialog>
	{:else if dialog?.kind === 'replace'}
		<FileDialog title={`Replace ${dialog.name}?`} onclose={closeDialog}>
			<p>“{dialog.name}” already exists in this folder. Replacing it overwrites its contents (a folder cannot be replaced).</p>
			<div class="dialog-actions">
				<button type="button" class="button" data-autofocus onclick={() => answerReplace(false)}>Cancel</button>
				<button type="button" class="button danger" onclick={() => answerReplace(true)}>Replace</button>
			</div>
		</FileDialog>
	{:else if dialog?.kind === 'zip'}
		{@const z = dialog}
		<FileDialog title="Download as zip" onclose={closeDialog}>
			{#if z.error !== ''}
				<p role="alert" class="error">{z.error}</p>
			{:else if z.check === null}
				<p role="status">Checking the size…</p>
			{:else if z.check.exceeded}
				<p role="alert" class="error">
					This is too big for one zip. The limit is {formatSize(z.check.max_bytes)} and {plural(z.check.max_entries, 'file or folder', 'files and folders')}; this selection is over it. Select fewer or smaller items and try again.
				</p>
			{:else}
				<p role="status">
					{plural(z.check.files, 'file')}{z.check.dirs > 0 ? `, ${plural(z.check.dirs, 'folder')}` : ''}, {formatSize(z.check.bytes)} (before compression).
					{#if z.check.skipped > 0}{plural(z.check.skipped, 'link or special file', 'links or special files')} will be left out.{/if}
				</p>
			{/if}
			<div class="dialog-actions">
				<button type="button" class="button" data-autofocus onclick={closeDialog}>{z.check !== null && !z.check.exceeded ? 'Cancel' : 'Close'}</button>
				{#if z.check !== null && !z.check.exceeded}
					<a class="button primary" href={zipUrl(projectID, z.paths)} download onclick={() => (dialog = null)}>Download zip</a>
				{/if}
			</div>
		</FileDialog>
	{/if}
</div>

<style>
	.files {
		/* The width the rows answer to is this pane's, not the window's: the session view puts the browser in a narrower column (IMM-2564). */
		container: files / inline-size;
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-m, 1rem);
	}

	.crumbs ol {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		font-family: var(--font-mono);
		overflow-wrap: anywhere;
	}

	.crumbs li {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
	}

	.crumbs a {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}

	.crumbs [aria-current='page'] {
		font-weight: 600;
	}

	.entries {
		list-style: none;
		margin: 0;
		padding: 0;
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m, 8px);
		background: var(--surface, transparent);
	}

	.entries li {
		display: grid;
		grid-template-columns: 44px minmax(0, 1fr) auto auto;
		align-items: center;
		gap: var(--space-m, 1rem);
		min-height: 44px;
		padding: 0 var(--space-m, 1rem) 0 0;
		border-top: 1px solid var(--border);
	}

	.entries li:first-child {
		border-top: 0;
	}

	.name {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		min-width: 0;
	}

	/* A name never wraps; it is cut with an ellipsis only when its own row is too narrow for it (IMM-2564). */
	.label {
		min-width: 0;
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	svg {
		flex: none;
		margin-right: var(--space-xs, 0.25rem);
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linejoin: round;
	}

	.name.dim,
	.meta {
		color: var(--ink-dim);
	}

	.meta {
		font-size: 0.9rem;
		white-space: nowrap;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.actions {
		display: inline-flex;
		align-items: center;
	}

	.act svg {
		margin: 0;
	}

	.act {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-height: 44px;
		min-width: 44px;
		padding: 0 var(--space-s, 0.5rem);
		border: 0;
		background: none;
		color: var(--accent-text);
		font: inherit;
		cursor: pointer;
	}

	.act.danger {
		color: var(--red);
	}

	.act:disabled {
		opacity: 0.6;
		cursor: default;
	}

	.pick {
		justify-self: center;
		width: 22px;
		height: 22px;
		margin: 0;
	}

	.toolbar {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-s, 0.5rem);
	}

	.toolbar .button {
		min-height: 44px;
	}

	.picker {
		display: none;
	}

	.selectall {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
	}

	.selectall input {
		width: 22px;
		height: 22px;
	}

	.files.dragging .entries {
		outline: 2px dashed var(--accent-text);
		outline-offset: 2px;
	}

	form {
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	form input {
		min-height: 44px;
		padding: 0 var(--space-s, 0.5rem);
		font: inherit;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-m, 8px);
		background: transparent;
		color: inherit;
	}

	.hint {
		margin: 0;
		font-size: 0.9rem;
	}

	.dialog-actions {
		display: flex;
		justify-content: flex-end;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
		margin-top: var(--space-xs, 0.25rem);
	}

	.dialog-actions .button {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
	}

	.back {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}

	.calm {
		color: var(--ink-dim);
	}

	.error {
		color: var(--red);
	}

	.sr {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	/*
	 * Names win over size and date (IMM-2564). The tiers answer to the container's width (.files), so the session
	 * view's narrow column and a phone behave alike; the numbers sit beside narrow.svelte.ts's.
	 *   up to 720px: the date goes;  up to 600px: the size goes too;
	 *   up to 520px: two lines, the name on a line of its own, size, date and the buttons under it, nothing hidden.
	 */
	@container files (max-width: 720px) {
		.meta time {
			display: none;
		}
	}

	@container files (max-width: 600px) {
		.meta {
			display: none;
		}
	}

	@container files (max-width: 520px) {
		.entries {
			font-size: 0.875rem;
		}

		.entries li {
			grid-template-columns: 44px minmax(0, 1fr) auto;
			gap: 0 var(--space-s, 0.5rem);
			padding-right: var(--space-s, 0.5rem);
		}

		.pick {
			grid-row: 1;
			grid-column: 1;
		}

		.name {
			grid-row: 1;
			grid-column: 2 / -1;
		}

		.meta,
		.meta time {
			display: inline;
			grid-row: 2;
			grid-column: 2;
		}

		.actions {
			grid-row: 2;
			grid-column: 3;
		}
	}
</style>
