<script lang="ts">
	import { onDestroy, tick } from 'svelte';
		import { actionErrorText, deleteProjectEntry, moveProjectFile } from '$lib/filesManage';
	import { ApiError } from '$lib/api';
	import { folderOf, moveTarget } from '$lib/attachmentFiles';
	import { attachmentFiles as shared, type AttachmentFiles, type Resolved } from '$lib/attachmentFiles.svelte';
	import { projectFilesHref } from '$lib/routing';
	import { MenuButton } from '$lib/menuButton.svelte';

	/**
	 * The menu of one project-file attachment in the session log (IMM-2434):
	 * Open, Open folder, Move and Delete, as a menu button (ARIA APG): the button
	 * opens a menu of items, arrows move, Home and End jump, Escape and Tab close,
	 * a click outside closes. Move and Delete need the file to exist (`resolved`)
	 * and are refused by the API without ProjectFiles Patch and Delete, which the
	 * row then says. Open and Open folder go to the project's Files tab
	 * (projectFilesHref, IMM-2779): the one link form, whatever the screen.
	 */
	let {
		projectID,
		slug,
		organization,
		name,
		resolved,
		files = shared,
		readonly = false
	}: {
		projectID: string;
		/** The project's slug: Open and Open folder go to its Files tab (IMM-2779). */
		slug: string;
		/** The project's organization slug, so the link opens the project in it (slugs repeat across organizations). */
		organization?: string;
		name: string;
		/** Where the file is now and whether it is there. */
		resolved: Resolved;
		files?: AttachmentFiles;
		/** IMM-3214: only Open and Open folder (the workflow editor's read-only agent stream). */
		readonly?: boolean;
	} = $props();

	// Calls in flight stop with the row: a menu that goes away must not act on a screen that is gone.
	const aborter = new AbortController();
	onDestroy(() => aborter.abort());

	const path = $derived(resolved.path);
	const exists = $derived(resolved.state === 'present');
	const openHref = $derived(projectFilesHref({ slug, organization_slug: organization }, { path: folderOf(path), file: path }));

	// The menu button pattern is the shared helper's (IMM-2808).
	const mb = new MenuButton();
	const uid = $props.id();

	// The form under the row: moving or deleting.
	let mode = $state<'none' | 'move' | 'delete'>('none');
	let typed = $state('');
	let busy = $state(false);
	let failure = $state('');
	let input: HTMLInputElement | undefined = $state();
	let cancel: HTMLButtonElement | undefined = $state();

	async function begin(m: 'move' | 'delete') {
		mb.close(false);
		mode = m;
		typed = path;
		failure = '';
		await tick();
		if (m === 'move') {
			input?.focus();
			input?.select();
		} else cancel?.focus();
	}

	function end() {
		mode = 'none';
		failure = '';
		void tick().then(() => mb.trigger?.focus());
	}

	async function doMove(e: SubmitEvent) {
		e.preventDefault();
		if (busy) return;
		const to = moveTarget(typed, path);
		if ('error' in to) {
			failure = to.error;
			return;
		}
		busy = true;
		failure = '';
		try {
			await moveProjectFile(projectID, path, to.path, { signal: aborter.signal });
			files.moved(projectID, path, to.path);
			mode = 'none';
			// The form is gone: focus goes to the row's menu button, which stays (it now acts on the new path).
			void tick().then(() => mb.trigger?.focus());
		} catch (err) {
			if (aborter.signal.aborted) return;
			failure = actionErrorText(err, `move ${name}`);
			if (err instanceof ApiError && err.status === 404) files.refresh(projectID, [folderOf(path)]);
		} finally {
			busy = false;
		}
	}

	async function doDelete() {
		if (busy) return;
		busy = true;
		failure = '';
		try {
			await deleteProjectEntry(projectID, path, false, { signal: aborter.signal });
			files.deleted(projectID, path);
			mode = 'none';
			// The menu goes when the row reads Deleted; ProjectAttachment then moves focus to that text.
		} catch (err) {
			if (aborter.signal.aborted) return;
			failure = actionErrorText(err, `delete ${name}`);
			if (err instanceof ApiError && err.status === 404) files.refresh(projectID, [folderOf(path)]);
		} finally {
			busy = false;
		}
	}
</script>

<span class="wrap">
	<button
		type="button"
		bind:this={mb.trigger}
		class="trigger"
		aria-haspopup="menu"
		aria-expanded={mb.open}
		aria-controls={mb.open ? `${uid}-menu` : undefined}
		aria-label={`Actions for ${name}`}
		onclick={() => mb.toggle('first')}
		onkeydown={mb.onTriggerKey}>⋯</button
	>
	{#if mb.open}
		<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
		<div bind:this={mb.menu} id={`${uid}-menu`} class="attach-menu" role="menu" aria-label={`Actions for ${name}`} tabindex="-1" onkeydown={mb.onMenuKey}>
			{#if resolved.state !== 'folder'}<a
				role="menuitem"
				tabindex="-1"
				href={openHref}
				onclick={() => mb.close(false)}>Open</a
			>{/if}
			<a
				role="menuitem"
				tabindex="-1"
				href={projectFilesHref({ slug, organization_slug: organization }, { path: resolved.state === 'folder' ? path : folderOf(path) })}
				onclick={() => mb.close(false)}>Open folder</a
			>
			{#if exists && !readonly}
				<button type="button" role="menuitem" tabindex="-1" onclick={() => void begin('move')}>Move…</button>
				<button type="button" role="menuitem" tabindex="-1" class="danger" onclick={() => void begin('delete')}>Delete…</button>
			{/if}
		</div>
	{/if}
</span>

{#if mode === 'move'}
	<form class="panel" aria-label={`Move ${name}`} onsubmit={doMove}>
		<label for={`${uid}-to`}>New path</label>
		<input id={`${uid}-to`} bind:this={input} bind:value={typed} disabled={busy} autocomplete="off" autocapitalize="off" spellcheck="false" />
		<span class="buttons">
			<button type="submit" class="button primary" disabled={busy}>{busy ? 'Moving…' : 'Move'}</button>
			<button type="button" class="button" disabled={busy} onclick={end}>Cancel</button>
		</span>
		{#if failure}<p class="error" role="alert">{failure}</p>{/if}
	</form>
{:else if mode === 'delete'}
	<div class="panel" role="group" aria-label={`Delete ${name}`}>
		<p>Delete {name} from the project's files? The message keeps what was sent.</p>
		<span class="buttons">
			<button type="button" class="button danger-btn" disabled={busy} onclick={() => void doDelete()}>{busy ? 'Deleting…' : 'Delete'}</button>
			<button type="button" class="button" bind:this={cancel} disabled={busy} onclick={end}>Cancel</button>
		</span>
		{#if failure}<p class="error" role="alert">{failure}</p>{/if}
	</div>
{/if}

<style>
	.wrap {
		position: relative;
		display: inline-block;
	}

	.trigger,
	.attach-menu a,
	.attach-menu button {
		min-height: var(--touch, 44px);
		min-width: var(--touch, 44px);
		font: inherit;
	}

	.trigger {
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s, 8px);
		background: var(--surface);
		color: var(--ink);
		cursor: pointer;
	}

	/* Named attach-menu, not menu: a global .menu rule once styled the app sidebar (height: 100dvh, removed with it in IMM-2938;
	   position: sticky), and a bare .menu here picked up its height and stretched the items (IMM-2834). */
	.attach-menu {
		position: absolute;
		z-index: 5;
		top: 100%;
		right: 0;
		display: grid;
		min-width: 11rem;
		margin-top: 0.25rem;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s, 8px);
		background: var(--surface);
		box-shadow: 0 4px 14px var(--shadow);
	}

	.attach-menu a,
	.attach-menu button {
		display: flex;
		align-items: center;
		padding: 0 0.9rem;
		border: 0;
		background: none;
		color: var(--ink);
		text-align: left;
		text-decoration: none;
		cursor: pointer;
	}

	.attach-menu a:hover,
	.attach-menu button:hover,
	.attach-menu a:focus-visible,
	.attach-menu button:focus-visible {
		background: color-mix(in srgb, currentColor 12%, transparent);
	}

	.attach-menu .danger {
		color: var(--tone-red);
	}

	.panel {
		display: grid;
		gap: 0.5rem;
		flex-basis: 100%;
		margin: 0.4rem 0;
		padding: 0.6rem;
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-s, 8px);
		background: var(--surface);
		color: var(--ink);
	}

	.panel p {
		margin: 0;
	}

	.panel input {
		min-height: var(--touch, 44px);
		font: inherit;
		padding: 0 0.6rem;
	}

	.buttons {
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
	}

	.buttons .button {
		min-height: var(--touch, 44px);
		min-width: var(--touch, 44px);
	}

	.danger-btn {
		color: var(--tone-red);
	}

	.error {
		color: var(--tone-red);
	}
</style>
