<script lang="ts">
	import { onMount, tick, untrack } from 'svelte';

	/**
	 * IMM-3256: the editor's search field, under the toolbar in the floating panel. It slides out when opened (pushing the
	 * inputs down) and back up when closed, at once under prefers-reduced-motion. "n of m" is a polite live region; Enter
	 * and Shift+Enter (or the arrow buttons) go to the next and previous match; the X and Esc clear and close it. Focus
	 * moves into the field as it opens; the page puts it back on the toolbar's search button as it closes.
	 */
	let {
		open,
		query = $bindable(''),
		term,
		count,
		index,
		onnext,
		onprev,
		onclose,
		oninput
	}: {
		open: boolean;
		query?: string;
		/** The text last searched (the page debounces `query`), so the count is not read for a query still being typed. Unset: `query`. */
		term?: string;
		/** How many places match the current query (the debounced one). */
		count: number;
		/** The current match, from 0. */
		index: number;
		onnext: () => void;
		onprev: () => void;
		/** Clear and close: X or Esc. */
		onclose: () => void;
		/** Each keystroke, so the page can debounce. */
		oninput?: () => void;
	} = $props();

	/** IMM-3256: still drawn while sliding back up, so the close is seen. */
	let shown = $state(false);
	let sliding = $state(false);
	let field: HTMLInputElement | undefined = $state();
	let reduced = $state(false);

	onMount(() => {
		const mq = typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-reduced-motion: reduce)') : null;
		reduced = mq?.matches ?? false;
	});

	/** IMM-3256: the slide's length, as the CSS transition's. */
	const SLIDE_MS = 160;
	let timer: ReturnType<typeof setTimeout> | undefined;
	let frames: number[] = [];
	const frame = (fn: () => void) => frames.push(requestAnimationFrame(fn));

	$effect(() => {
		const now = open;
		untrack(() => {
			clearTimeout(timer);
			if (now) {
				shown = true;
				sliding = !reduced;
				// Drawn closed first, then opened, so the rows transition runs.
				tick().then(() => {
					// Two frames: the closed rows are painted once before they open.
					if (sliding) frame(() => frame(() => (sliding = false)));
					field?.focus();
				});
			} else if (shown) {
				sliding = true;
				if (reduced) shown = false;
				else timer = setTimeout(() => (shown = false), SLIDE_MS);
			}
		});
	});
	onMount(() => () => {
		clearTimeout(timer);
		for (const f of frames) cancelAnimationFrame(f);
	});

	const said = $derived((term ?? query).trim() === '' ? '' : count === 0 ? 'No matches' : `${index + 1} of ${count}`);

	function key(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			onclose();
		} else if (e.key === 'Enter') {
			e.preventDefault();
			if (e.shiftKey) onprev();
			else onnext();
		}
	}
</script>

{#if shown}
	<div class="editor-search" class:closed={sliding || !open} data-testid="editor-search">
		<div class="inner">
			<div class="line" role="search">
				<input
					bind:this={field}
					bind:value={query}
					id="editor-search-field"
					type="search"
					aria-label="Search this workflow"
					placeholder="Search steps and groups"
					autocomplete="off"
					spellcheck="false"
					inert={!open}
					oninput={() => oninput?.()}
					onkeydown={key}
					data-testid="editor-search-field" />
				<span class="count" aria-hidden="true">{said}</span>
				<button type="button" class="tool" aria-label="Previous match" title="Previous match (Shift+Enter)" disabled={count === 0} onclick={onprev}>
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 10l4-4 4 4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" fill="none" /></svg>
				</button>
				<button type="button" class="tool" aria-label="Next match" title="Next match (Enter)" disabled={count === 0} onclick={onnext}>
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 6l4 4 4-4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" fill="none" /></svg>
				</button>
				<button type="button" class="tool" aria-label="Clear and close search" title="Clear and close (Esc)" onclick={onclose} data-testid="editor-search-close">
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
				</button>
			</div>
		</div>
	</div>
{/if}

<!-- IMM-3256: always mounted, so a change of its text is announced; the drawn count beside the field is hidden from readers. -->
<span class="live" role="status" aria-live="polite" data-testid="editor-search-count">{said}</span>

<style>
	/* IMM-3256: slides by its rows, 0fr closed to 1fr open, so it pushes what is under it down as it opens. */
	.editor-search {
		display: grid;
		grid-template-rows: 1fr;
		flex: none;
		border-bottom: 1px solid var(--divider);
		transition: grid-template-rows 160ms ease, border-color 160ms ease;
	}

	.editor-search.closed {
		grid-template-rows: 0fr;
		border-bottom-color: transparent;
	}

	.inner {
		min-height: 0;
		overflow: hidden;
	}

	.line {
		display: flex;
		align-items: center;
		gap: 0.1875rem;
		min-width: 0;
		padding: 0.1875rem;
		font-size: var(--text-s);
	}

	input {
		flex: 1 1 8rem;
		min-width: 0;
		height: 1.75rem;
		padding: 0 var(--space-xxs);
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
	}

	input:focus-visible {
		outline: 2px solid var(--accent);
		outline-offset: 1px;
	}

	.live {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.count {
		flex: none;
		color: var(--ink-dim);
		white-space: nowrap;
		font-variant-numeric: tabular-nums;
	}

	/* As the toolbar's: a square button around a square 16 by 16 glyph. */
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

	.tool:hover:not(:disabled),
	.tool:focus-visible {
		background: var(--hover);
	}

	.tool:disabled {
		color: var(--ink-dim);
		cursor: default;
		opacity: 0.5;
	}

	/* IMM-3256: 44px targets under a coarse pointer. */
	@media (pointer: coarse) {
		.tool {
			width: var(--touch, 44px);
			height: var(--touch, 44px);
		}

		input {
			height: var(--touch, 44px);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.editor-search {
			transition: none;
		}
	}
</style>
