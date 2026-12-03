<script lang="ts">
	import { paletteStore } from '$lib/palette.svelte';
	import { PALETTES, type PaletteId } from '$lib/palette';
	import { ApiError, problemText } from '$lib/api';

	/**
	 * The theme picker (IMM-2802): the 20 palettes of the theme gallery, each a name and a small swatch (its page,
	 * surface, accent and ink in the current mode). It is a modal dialog like the account one, opened from the avatar
	 * menu. A radio group, so the arrow keys move and select, Tab reaches it and Escape closes it; every row is at
	 * least 44px high. A choice applies at once and saves; a failed save puts the old one back and says so. The
	 * light, dark or system mode is separate and stays on the Settings page.
	 */
	let { open, onclose }: { open: boolean; onclose: () => void } = $props();

	let dialog: HTMLDialogElement | undefined = $state();
	let error = $state('');

	$effect(() => {
		if (!dialog) return;
		if (open && !dialog.open) {
			error = '';
			dialog.showModal();
			// Land on the chosen palette so the arrow keys start from it.
			dialog.querySelector<HTMLInputElement>('input[type="radio"]:checked')?.focus();
		} else if (!open && dialog.open) {
			dialog.close();
		}
	});

	// Escape fires `cancel` on a modal dialog: keep `open` the one source of truth, as AccountModal does.
	function oncancel(e: Event) {
		e.preventDefault();
		onclose();
	}

	async function choose(id: PaletteId) {
		error = '';
		try {
			await paletteStore.set(id);
		} catch (e) {
			error = e instanceof ApiError ? problemText(e.problem) || 'Could not save your theme. Please try again.' : 'Could not save your theme. Please try again.';
		}
	}
</script>

<dialog bind:this={dialog} class="account-modal palette-modal" aria-modal="true" aria-labelledby="palette-title" {oncancel}>
	<h2 id="palette-title">Theme</h2>
	<p class="hint">Colours and type. Light or dark is set in Settings.</p>
	<div class="choices" role="radiogroup" aria-labelledby="palette-title">
		{#each PALETTES as p (p.id)}
			<label class="choice" class:selected={paletteStore.current === p.id}>
				<input type="radio" name="palette" value={p.id} checked={paletteStore.current === p.id} onchange={() => choose(p.id)} />
				<span
					class="swatch"
					aria-hidden="true"
					style:--sw-page-l={p.page[0]}
					style:--sw-page-d={p.page[1]}
					style:--sw-surface-l={p.surface[0]}
					style:--sw-surface-d={p.surface[1]}
					style:--sw-accent-l={p.accent[0]}
					style:--sw-accent-d={p.accent[1]}
					style:--sw-ink-l={p.ink[0]}
					style:--sw-ink-d={p.ink[1]}
				>
					<span class="sw-surface"></span>
					<span class="sw-accent"></span>
					<span class="sw-ink"></span>
				</span>
				<span class="label">
					<span class="name">{p.name}</span>
					<span class="desc">{p.description}</span>
				</span>
			</label>
		{/each}
	</div>
	{#if error}
		<p class="error" role="alert">{error}</p>
	{:else if paletteStore.saving}
		<p class="status" role="status">Saving...</p>
	{/if}
	<button type="button" class="button close" onclick={onclose}>Close</button>
</dialog>

<style>
	.palette-modal {
		width: min(26rem, calc(100vw - 2rem));
		max-height: calc(100dvh - 2rem);
		overflow-y: auto;
	}
	.hint {
		margin: 0 0 var(--space-s);
		color: var(--ink-dim);
		font-size: var(--text-s);
	}
	.choices {
		display: grid;
		gap: var(--space-xxs);
	}
	.choice {
		display: flex;
		align-items: center;
		gap: var(--space-s);
		min-height: var(--touch);
		padding: var(--space-xs) var(--space-s);
		border: var(--edge-width) solid var(--divider);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-s);
		cursor: pointer;
	}
	.choice.selected {
		border-color: var(--accent-text);
		background: var(--selected);
	}
	.choice:has(input:focus-visible) {
		outline: 2px solid var(--focus-ring);
		outline-offset: 2px;
	}
	/* The radio is the control; it stays real and focusable but out of the way of the swatch. */
	input[type='radio'] {
		margin: 0;
		flex: none;
	}
	.swatch {
		flex: none;
		display: flex;
		align-items: center;
		gap: 3px;
		padding: 4px 6px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: light-dark(var(--sw-page-l), var(--sw-page-d));
	}
	.swatch > span {
		width: 12px;
		height: 20px;
		border-radius: 3px;
	}
	.sw-surface {
		background: light-dark(var(--sw-surface-l), var(--sw-surface-d));
	}
	.sw-accent {
		background: light-dark(var(--sw-accent-l), var(--sw-accent-d));
	}
	.sw-ink {
		background: light-dark(var(--sw-ink-l), var(--sw-ink-d));
	}
	.label {
		display: grid;
		min-width: 0;
	}
	.name {
		font-weight: var(--font-semibold);
	}
	.desc {
		color: var(--ink-dim);
		font-size: var(--text-s);
	}
	.error {
		color: var(--red);
	}
	.close {
		margin-top: var(--space-m);
		min-height: var(--touch);
	}
</style>
