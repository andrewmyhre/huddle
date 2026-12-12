<script lang="ts" module>
	import type { ItemView } from '$lib/workflowRunState';

	/** IMM-3229: an item's state as a glyph on its pill, and in words for its name. */
	export const ITEM_GLYPH: Record<string, string> = { finished: '✓', running: '●', waiting: '⏸', pending: '○', failed: '✗', cancelled: '⊘', skipped: '↷' };
	export const ITEM_WORDS: Record<string, string> = { finished: 'done', running: 'running', waiting: 'waiting for an answer', pending: 'not started', failed: 'failed', cancelled: 'cancelled', skipped: 'skipped' };

	/** IMM-3229: a pill's accessible name: "Item 2, running: <the item>". */
	export const itemName = (it: ItemView) => `Item ${it.index + 1}, ${ITEM_WORDS[it.status] ?? it.status}${it.item ? `: ${it.item}` : ''}`;
</script>

<script lang="ts">
	import { tick } from 'svelte';

	/**
	 * IMM-3229: a for-each's items in run mode, one pill each with its number, its state and its item (truncated, whole in
	 * the tooltip), for example `1 ✓  2 ●  3 ○  4 ✗`. Picking one shows that item's child run on the body's cards. A
	 * listbox: Tab reaches the selected pill, the arrow keys, Home and End move the selection. One line that scrolls
	 * sideways, so a long list fits a 390px phone; `phone` narrows each item's label.
	 */
	let {
		items,
		selected,
		label,
		phone = false,
		onselect
	}: {
		items: readonly ItemView[];
		/** The selected item's index, if any. */
		selected?: number;
		label: string;
		phone?: boolean;
		onselect: (index: number) => void;
	} = $props();

	let strip: HTMLDivElement | undefined = $state();
	/** The pill a Tab lands on: the selected one, else the first. */
	const focusAt = $derived(Math.max(0, items.findIndex((i) => i.index === selected)));

	async function move(e: KeyboardEvent, at: number) {
		const to = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? at + 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? at - 1 : e.key === 'Home' ? 0 : e.key === 'End' ? items.length - 1 : null;
		if (to === null) return;
		e.preventDefault();
		const next = Math.min(items.length - 1, Math.max(0, to));
		onselect(items[next].index);
		await tick();
		strip?.querySelectorAll<HTMLButtonElement>('[role="option"]')[next]?.focus();
	}

	// The selected pill stays in view as the selection moves (jsdom has no scrollIntoView).
	$effect(() => {
		const at = focusAt;
		const pill = strip?.querySelectorAll<HTMLElement>('[role="option"]')[at];
		pill?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' });
	});
</script>

<div bind:this={strip} class="item-strip" class:phone role="listbox" aria-orientation="horizontal" aria-label={label} data-testid="item-strip">
	{#each items as it, i (it.index)}
		<button
			type="button"
			role="option"
			class="item-pill"
			aria-selected={it.index === selected}
			aria-label={itemName(it)}
			tabindex={i === focusAt ? 0 : -1}
			title={it.item ? `${it.index + 1}: ${it.item}` : undefined}
			data-item-state={it.status}
			data-testid="item-pill"
			onclick={() => onselect(it.index)}
			onkeydown={(e) => move(e, i)}>
			<span class="item-n">{it.index + 1}</span>
			<span class="item-glyph" aria-hidden="true">{ITEM_GLYPH[it.status] ?? '○'}</span>
			{#if it.item}<span class="item-text">{it.item}</span>{/if}
		</button>
	{/each}
</div>

<style>
	/* IMM-3229: one line that scrolls sideways rather than widening the frame, so it fits a 390px phone. */
	.item-strip {
		display: flex;
		flex-wrap: nowrap;
		gap: 0.1875rem;
		box-sizing: border-box;
		min-width: 0;
		max-width: 100%;
		padding: 0.125rem 0.125rem 0.1875rem;
		overflow-x: auto;
		overscroll-behavior-x: contain;
		scroll-snap-type: x proximity;
		scrollbar-width: thin;
	}

	.item-pill {
		--run-tone: var(--ink-dim);
		display: inline-flex;
		flex: none;
		align-items: center;
		gap: 0.1875rem;
		min-height: var(--touch, 44px);
		padding: 0 0.375rem;
		border: 1px solid color-mix(in srgb, var(--run-tone) 40%, transparent);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		font: inherit;
		font-size: var(--text-s);
		scroll-snap-align: start;
		cursor: pointer;
	}

	.item-pill:hover,
	.item-pill:focus-visible {
		background: var(--hover);
	}

	.item-pill[aria-selected='true'] {
		border-color: var(--run-tone);
		background: color-mix(in srgb, var(--run-tone) 9%, var(--page));
		box-shadow: 0 0 0 1px var(--run-tone);
		font-weight: var(--font-semibold);
	}

	.item-pill[data-item-state='running'] {
		--run-tone: var(--tone-blue);
	}

	.item-pill[data-item-state='finished'] {
		--run-tone: var(--tone-green);
	}

	.item-pill[data-item-state='failed'] {
		--run-tone: var(--red);
	}

	.item-pill[data-item-state='waiting'] {
		--run-tone: var(--tone-amber);
	}

	.item-glyph {
		color: var(--run-tone);
	}

	.item-text {
		max-width: 8rem;
		overflow: hidden;
		color: var(--ink-dim);
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.phone .item-text {
		max-width: 4rem;
	}
</style>
