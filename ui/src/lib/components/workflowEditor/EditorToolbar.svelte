<script lang="ts" module>
	/** What the save loop is doing (IMM-3189), shown in the toolbar (IMM-3201). */
	export type SaveStatus = { kind: 'idle' } | { kind: 'saving' } | { kind: 'saved' } | { kind: 'paused'; message: string } | { kind: 'error'; message: string };
</script>

<script lang="ts">
	import { isMacPlatform } from '$lib/commandPalette';
	import { shortcutTitle } from './history';

	/**
	 * IMM-3201: the editor's toolbar: Undo and Redo (disabled with nothing to undo or redo, their shortcut in the
	 * tooltip) and the save status, with Retry after a failed save. Above the inputs panel, or in the title bar on a phone.
	 * A labelled group, not an ARIA toolbar: its few buttons each take Tab, with no arrow-key roving (IMM-3201 review).
	 * Only the status text is a live region; Retry sits beside it.
	 */
	let {
		canUndo,
		canRedo,
		status,
		onundo,
		onredo,
		onretry,
		keepFocus = false,
		mac = isMacPlatform()
	}: {
		canUndo: boolean;
		canRedo: boolean;
		status: SaveStatus;
		onundo: () => void;
		onredo: () => void;
		onretry: () => void;
		/**
		 * IMM-3201: pressing Undo or Redo keeps focus where it is: set while an added item is named, so the press does not
		 * commit or cancel the name first and Undo takes the add back whole.
		 */
		keepFocus?: boolean;
		mac?: boolean;
	} = $props();

	const hold = (e: PointerEvent) => keepFocus && e.preventDefault();
</script>

<div class="toolbar" role="group" aria-label="Editor" data-testid="editor-toolbar">
	<button type="button" class="tool" aria-label="Undo" aria-keyshortcuts="Control+Z Meta+Z" title={shortcutTitle('undo', mac)} disabled={!canUndo} onpointerdown={hold} onclick={onundo}><span aria-hidden="true">↶</span></button>
	<button type="button" class="tool" aria-label="Redo" aria-keyshortcuts="Control+Shift+Z Meta+Shift+Z Control+Y" title={shortcutTitle('redo', mac)} disabled={!canRedo} onpointerdown={hold} onclick={onredo}><span aria-hidden="true">↷</span></button>
	<p class="save-status" class:error={status.kind === 'error'} role="status" data-testid="save-status">
		{#if status.kind === 'saving'}Saving…{:else if status.kind === 'saved'}Saved{:else if status.kind === 'paused' || status.kind === 'error'}{status.message}{/if}
	</p>
	{#if status.kind === 'error'}<button type="button" class="retry" onclick={onretry}>Retry</button>{/if}
</div>

<style>
	.toolbar {
		display: flex;
		align-items: center;
		gap: 0.25rem;
		min-width: 0;
		font-size: var(--text-s);
	}

	.tool {
		display: grid;
		place-items: center;
		min-width: 2rem;
		height: 2rem;
		padding: 0 0.375rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink);
		font: inherit;
		font-size: 1.1em;
		cursor: pointer;
	}

	.tool:hover:not(:disabled),
	.tool:focus-visible {
		background: var(--hover);
	}

	.tool:disabled {
		color: var(--ink-dim);
		cursor: default;
		opacity: 0.5;
	}

	.save-status {
		flex: 1 1 auto;
		min-width: 0;
		margin: 0 0 0 0.25rem;
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.error {
		color: var(--tone-red);
	}

	.retry {
		flex: none;
		margin-left: 0.25rem;
	}
</style>
