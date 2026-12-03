<script lang="ts">
	import { onMount, type Snippet } from 'svelte';
	import { inertOutside } from '$lib/inertOutside';

	type FocusTarget = HTMLElement | null | undefined;

	/**
	 * A confirm that appears where the person is (IMM-2787): fixed over the page with a scrim, so it never lands
	 * below a long list where a phone cannot see it. Mount it while the question is open. On mount, focus moves to
	 * Cancel (the safe choice) and the control that opened it is remembered; the page behind is inert and its scroll
	 * is locked; Tab wraps inside, Escape or a tap on the scrim cancels. When it unmounts focus returns to the
	 * opener, or to `restoreFocus` when the opener is gone (a deleted row).
	 *
	 * The backdrop sits above the toast region (z-index 30), so a toast shows only after the dialog closes: the
	 * dialog is a question that must be answered first, and a toast behind an inert page could not be acted on.
	 */
	let {
		title,
		confirmLabel,
		busyLabel,
		cancelLabel = 'Cancel',
		busy = false,
		danger = true,
		confirmDisabled = false,
		hideConfirm = false,
		restoreFocus,
		oncancel,
		onconfirm,
		children
	}: {
		/** The question; it names the dialog. */
		title: string;
		/** The confirm button's label. */
		confirmLabel: string;
		/** The confirm button's label while the request is in flight. */
		busyLabel: string;
		/** The cancel button's label (a notice with one button may call it Close). */
		cancelLabel?: string;
		busy?: boolean;
		/** Style the confirm as destructive (the default). */
		danger?: boolean;
		/** Keep the confirm button disabled (a type-to-confirm field not yet satisfied). */
		confirmDisabled?: boolean;
		/** Show only the cancel button. */
		hideConfirm?: boolean;
		/** Where focus goes on close when the opener no longer exists. */
		restoreFocus?: FocusTarget | (() => FocusTarget);
		oncancel: () => void;
		onconfirm: () => void;
		children: Snippet;
	} = $props();

	let box: HTMLElement | undefined = $state();
	let backdrop: HTMLElement | undefined = $state();
	const uid = Math.random().toString(36).slice(2, 8);
	const titleID = `confirm-title-${uid}`;
	const bodyID = `confirm-body-${uid}`;

	onMount(() => {
		// A click that focuses nothing (a menu item on some browsers) leaves the body active: that is no opener.
		const active = document.activeElement;
		const opener = active instanceof HTMLElement && active !== document.body ? active : null;
		box?.querySelector<HTMLElement>('[data-cancel]')?.focus();
		const overflow = document.body.style.overflow;
		document.body.style.overflow = 'hidden';
		const release = backdrop ? inertOutside(backdrop) : undefined;
		return () => {
			release?.();
			document.body.style.overflow = overflow;
			if (opener?.isConnected) {
				opener.focus();
				return;
			}
			const fb = typeof restoreFocus === 'function' ? restoreFocus() : restoreFocus;
			if (fb?.isConnected) fb.focus();
		};
	});

	const FOCUSABLE = 'a[href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), button:not([disabled]), [tabindex]:not([tabindex="-1"])';

	function keys(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			if (!busy) oncancel();
			return;
		}
		if (e.key !== 'Tab' || !box) return;
		const items = [...box.querySelectorAll<HTMLElement>(FOCUSABLE)];
		if (items.length === 0) {
			e.preventDefault();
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

<div class="backdrop" bind:this={backdrop}>
	<!-- A tap on the scrim cancels, as Escape does; the keyboard has Escape and Cancel. -->
	<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
	<div class="scrim" onclick={() => !busy && oncancel()}></div>
	<div class="dialog" role="alertdialog" aria-modal="true" aria-labelledby={titleID} aria-describedby={bodyID} tabindex="-1" bind:this={box} onkeydown={keys}>
		<h2 id={titleID}>{title}</h2>
		<div id={bodyID} class="body">{@render children()}</div>
		<div class="actions">
			<button type="button" class="button" data-cancel onclick={oncancel} disabled={busy}>{cancelLabel}</button>
			{#if !hideConfirm}
				<button type="button" class="button" class:danger data-confirm onclick={onconfirm} disabled={busy || confirmDisabled}>{busy ? busyLabel : confirmLabel}</button>
			{/if}
		</div>
	</div>
</div>

<style>
	.backdrop {
		position: fixed;
		inset: 0;
		/* Above the toast region (30) and below FileDialog (50). */
		z-index: 40;
		display: grid;
		place-items: center;
		padding: var(--space-m, 1rem);
	}

	.scrim {
		position: absolute;
		inset: 0;
		background: var(--scrim);
	}

	.dialog {
		position: relative;
		display: grid;
		gap: var(--space-s);
		width: min(26rem, 100%);
		min-width: 0;
		max-height: calc(100dvh - 2 * var(--space-m, 1rem));
		overflow-y: auto;
		padding: var(--space-l);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-l);
		background: var(--surface);
	}

	.dialog:focus {
		outline: none;
	}

	h2 {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.body {
		display: grid;
		gap: var(--space-s);
		min-width: 0;
	}

	.body :global(p) {
		margin: 0;
		color: var(--ink-dim);
	}

	/* A 44px touch target on a phone. */
	.actions :global(.button) {
		min-height: 44px;
	}

	.actions {
		display: flex;
		justify-content: flex-end;
		gap: var(--space-xs);
		margin-top: var(--space-xs);
	}
</style>
