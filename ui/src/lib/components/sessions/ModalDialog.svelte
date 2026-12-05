<script lang="ts">
	import { tick, type Snippet } from 'svelte';
	import { inertOutside } from '$lib/inertOutside';

	/**
	 * The session page's modal (IMM-2490, shared since IMM-2491 by the
	 * filter dialog and the agents dialog). Its content stays mounted while it
	 * is closed (hidden). Open, focus moves into it and Tab and Shift+Tab wrap
	 * inside it, the page behind is inert, and Escape, Done or a tap outside
	 * closes it; focus then returns to the control that opened it.
	 */
	let {
		open = $bindable(false),
		opener,
		title,
		titleID,
		testid,
		closeButton = true,
		children
	}: {
		open: boolean;
		/** The control that opened it, which gets focus back on close. */
		opener?: HTMLElement | null;
		/** The dialog's heading, which names it. */
		title: string;
		/** The heading's id, unique on the page. */
		titleID: string;
		/** The backdrop's data-testid. */
		testid: string;
		/** Draw the Done button (default). A dialog that closes itself when its job is done turns it off (IMM-3070); Escape and a tap on the backdrop still close it. */
		closeButton?: boolean;
		children: Snippet;
	} = $props();

	let box: HTMLElement | undefined = $state();
	let backdrop: HTMLElement | undefined = $state();

	$effect(() => {
		if (!open) return;
		void tick().then(() => box?.focus());
	});

	/** While open, everything outside the dialog is inert (IMM-2490); see inertOutside. */
	$effect(() => {
		if (!open || !backdrop) return;
		return inertOutside(backdrop);
	});

	async function close() {
		open = false;
		await tick();
		// A detached opener takes no focus, so there is nothing to check first.
		opener?.focus();
	}

	/** Escape closes; Tab and Shift+Tab wrap between the dialog's first and last control. */
	function keys(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			void close();
			return;
		}
		if (e.key !== 'Tab' || !box) return;
		const items = [...box.querySelectorAll<HTMLElement>('input:not([disabled]), select:not([disabled]), textarea:not([disabled]), button:not([disabled])')];
		// Without Done a dialog may have no control at all (a read-only viewer): Tab stays on the dialog itself.
		if (items.length === 0) {
			e.preventDefault();
			box.focus();
			return;
		}
		const first = items[0];
		const last = items[items.length - 1];
		const at = document.activeElement;
		if (e.shiftKey && (at === first || at === box)) {
			e.preventDefault();
			last.focus();
		} else if (!e.shiftKey && at === last) {
			e.preventDefault();
			first.focus();
		}
	}
</script>

<div class="backdrop" hidden={!open} data-testid={testid} bind:this={backdrop}>
	<!-- A tap on the backdrop closes, as Escape does; the keyboard has Escape and Done. -->
	<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
	<div class="scrim" onclick={close}></div>
	<div class="dialog" role="dialog" aria-modal="true" aria-labelledby={titleID} tabindex="-1" bind:this={box} onkeydown={keys}>
		<h2 id={titleID}>{title}</h2>
		<div class="body" data-testid="dialog-body">{@render children()}</div>
		{#if closeButton}<button type="button" class="button done" onclick={close}>Done</button>{/if}
	</div>
</div>

<style>
	.backdrop {
		position: fixed;
		inset: 0;
		/* Above the sticky project bar and the sticky composer. */
		z-index: 20;
		display: grid;
		place-items: center;
		padding: var(--space-m, 1rem);
	}

	.backdrop[hidden] {
		display: none;
	}

	.scrim {
		position: absolute;
		inset: 0;
		background: var(--scrim);
	}

	/* The heading and Done stay put; a long body (a big agent tree) scrolls between them. */
	.dialog {
		position: relative;
		display: flex;
		flex-direction: column;
		gap: var(--space-s, 0.5rem);
		width: min(28rem, 100%);
		min-width: 0;
		max-height: calc(100dvh - 2 * var(--space-m, 1rem));
		padding: var(--space-m, 1rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m, 6px);
		/* Opaque: the stream must not show through. */
		background: var(--page);
		color: inherit;
	}

	.body {
		display: grid;
		gap: var(--space-s, 0.5rem);
		flex: 1 1 auto;
		min-width: 0;
		min-height: 0;
		overflow-y: auto;
	}

	.dialog:focus {
		outline: none;
	}

	h2 {
		flex: none;
		margin: 0;
		font-size: 1.1rem;
	}

	.done {
		align-self: flex-end;
		flex: none;
		min-height: var(--touch, 44px);
		font: inherit;
		padding: 0 1rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
</style>
