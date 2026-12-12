<script lang="ts" module>
	/** What the save loop is doing (IMM-3189), shown in the toolbar (IMM-3201). */
	export type SaveStatus = { kind: 'idle' } | { kind: 'saving' } | { kind: 'saved' } | { kind: 'paused'; message: string } | { kind: 'error'; message: string };
	/**
	 * IMM-3212: the Run button beside Redo: Run (`blocked` holds it, the reason in its tooltip and its description), or
	 * Stop while the editor's run is live; `busy` holds either.
	 */
	export type RunButton = { mode: 'run' | 'stop'; blocked?: string; busy?: boolean; onclick: () => void };
</script>

<script lang="ts">
	import { isMacPlatform } from '$lib/commandPalette';
	import { shortcutTitle } from './history';

	/**
	 * IMM-3201: the editor's toolbar: Undo and Redo (disabled with nothing to undo or redo, their shortcut in the
	 * tooltip), Run or Stop (IMM-3212) and the save status, with Retry after a failed save. At the top of the editor's floating panel (IMM-3209).
	 * A labelled group, not an ARIA toolbar: its few buttons each take Tab, with no arrow-key roving (IMM-3201 review).
	 * Only the status text is a live region; Retry sits beside it.
	 * IMM-3246: Export YAML after Run downloads the workflow's file, the save queue flushed first (`onexport`); held while
	 * it runs (`exporting`).
	 * IMM-3256: Search, left of Undo, opens and closes the search field under the toolbar (`search`); `edits` false (a
	 * read-only workflow) shows Search alone.
	 */
	let {
		canUndo,
		canRedo,
		status,
		onundo,
		onredo,
		onretry,
		run,
		keepFocus = false,
		onexport,
		exporting = false,
		search,
		searchButton = $bindable(),
		edits = true,
		mac = isMacPlatform()
	}: {
		canUndo: boolean;
		canRedo: boolean;
		status: SaveStatus;
		onundo: () => void;
		onredo: () => void;
		onretry: () => void;
		/** IMM-3212: absent, no Run button. */
		run?: RunButton;
		/**
		 * IMM-3201: pressing Undo or Redo keeps focus where it is: set while an added item is named, so the press does not
		 * commit or cancel the name first and Undo takes the add back whole.
		 */
		keepFocus?: boolean;
		/** IMM-3246: absent, no Export button. */
		onexport?: () => void;
		exporting?: boolean;
		/** IMM-3256: absent, no Search button. `controls` is the search field's id. */
		search?: { open: boolean; controls: string; ontoggle: () => void };
		/** IMM-3256: the Search button, so focus can come back to it when the field closes. */
		searchButton?: HTMLButtonElement;
		/** IMM-3256: false, only Search (no Undo, Redo, Run, Export or save status). */
		edits?: boolean;
		mac?: boolean;
	} = $props();

	const hold = (e: PointerEvent) => keepFocus && e.preventDefault();
	const uid = $props.id();
</script>

<div class="toolbar" role="group" aria-label="Editor" data-testid="editor-toolbar">
	{#if search}
		<button
			bind:this={searchButton}
			type="button"
			class="tool search"
			aria-label="Search"
			aria-expanded={search.open}
			aria-controls={search.open ? search.controls : undefined}
			aria-keyshortcuts="Control+F Meta+F"
			title={mac ? 'Search (⌘F)' : 'Search (Ctrl+F)'}
			onclick={search.ontoggle}
			data-testid="editor-search-toggle">
			<!-- IMM-3256: a 16 by 16 magnifier. -->
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="7" cy="7" r="4.25" stroke="currentColor" stroke-width="1.6" fill="none" /><path d="M10.25 10.25L13.5 13.5" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
		</button>
	{/if}
	{#if edits}
		<button type="button" class="tool" aria-label="Undo" aria-keyshortcuts="Control+Z Meta+Z" title={shortcutTitle('undo', mac)} disabled={!canUndo} onpointerdown={hold} onclick={onundo}>
			<!-- IMM-3209: square 16 by 16 arrows, not tall text glyphs. -->
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M5.5 3.5L2.5 6.5l3 3M2.5 6.5h7a3.5 3.5 0 0 1 0 7H6" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" fill="none" /></svg>
		</button>
		<button type="button" class="tool" aria-label="Redo" aria-keyshortcuts="Control+Shift+Z Meta+Shift+Z Control+Y" title={shortcutTitle('redo', mac)} disabled={!canRedo} onpointerdown={hold} onclick={onredo}>
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M10.5 3.5l3 3-3 3M13.5 6.5h-7a3.5 3.5 0 0 0 0 7H10" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" fill="none" /></svg>
		</button>
		{#if run}
			{@const stop = run.mode === 'stop'}
			{@const held = run.busy || (!stop && run.blocked !== undefined)}
			<!--
				IMM-3212: one button for Run and Stop, so focus comes back to it when the Run dialog or the Stop confirm closes.
				Held with aria-disabled, not disabled, so it keeps focus and its reason (aria-describedby) can be read.
			-->
			<button
				type="button"
				class="tool"
				aria-label={stop ? 'Stop run' : 'Run workflow'}
				title={stop ? 'Stop run' : (run.blocked ?? 'Run workflow')}
				aria-disabled={held ? 'true' : undefined}
				aria-describedby={!stop && run.blocked !== undefined ? `${uid}-run-blocked` : undefined}
				onclick={() => !held && run.onclick()}
				data-testid={stop ? 'editor-stop' : 'editor-run'}>
				{#if stop}
					<!-- IMM-3212: a square stop glyph. -->
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><rect x="3.5" y="3.5" width="9" height="9" rx="1" fill="currentColor" /></svg>
				{:else}
					<!-- IMM-3212: a play glyph. -->
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4.5 2.8v10.4L13 8z" fill="currentColor" stroke="currentColor" stroke-width="1" stroke-linejoin="round" /></svg>
				{/if}
			</button>
			{#if !stop && run.blocked !== undefined}<span id="{uid}-run-blocked" class="visually-hidden">{run.blocked}</span>{/if}
		{/if}
		{#if onexport}
			<!-- IMM-3246: held with aria-disabled while exporting, so it keeps focus. -->
			<button type="button" class="tool export" aria-label="Export YAML" title={exporting ? 'Exporting…' : 'Export YAML'} aria-disabled={exporting ? 'true' : undefined} onclick={() => !exporting && onexport()} data-testid="editor-export">
				<!-- IMM-3246: a 16 by 16 download glyph: an arrow down into a tray. -->
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M8 2.5v7.5M4.75 7L8 10.25 11.25 7M2.75 11.5v1.75h10.5V11.5" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" fill="none" /></svg>
			</button>
		{/if}
		<p class="save-status" class:error={status.kind === 'error'} class:paused={status.kind === 'paused'} role="status" data-testid="save-status">
			{#if status.kind === 'saving'}Saving…{:else if status.kind === 'saved'}Saved{:else if status.kind === 'paused' || status.kind === 'error'}{status.message}{/if}
		</p>
		{#if status.kind === 'error'}<button type="button" class="retry" onclick={onretry}>Retry</button>{/if}
	{/if}
</div>

<style>
	.toolbar {
		display: flex;
		align-items: center;
		gap: 0.1875rem;
		min-width: 0;
		font-size: var(--text-s);
	}

	/* IMM-3209: a square button around a square icon. */
	.tool {
		display: grid;
		place-items: center;
		flex: none;
		width: 1.75rem;
		height: 1.75rem;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink);
		cursor: pointer;
	}

	.tool:hover:not(:disabled, [aria-disabled='true']),
	.tool:focus-visible {
		background: var(--hover);
	}

	.tool:disabled,
	.tool[aria-disabled='true'] {
		color: var(--ink-dim);
		cursor: default;
		opacity: 0.5;
	}

	.save-status {
		flex: 1 1 auto;
		min-width: 0;
		margin: 0 0 0 0.1875rem;
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.error {
		color: var(--tone-red);
	}

	.retry {
		flex: none;
		margin-left: 0.1875rem;
	}

	.tool[aria-expanded='true'] {
		background: var(--hover);
	}

	/* IMM-3246: a 44px touch target under a coarse pointer. IMM-3256: Search too. */
	@media (pointer: coarse) {
		.search,
		.export {
			width: var(--touch, 44px);
			height: var(--touch, 44px);
		}
	}
</style>
