<script lang="ts">
	import { onMount, tick, type Snippet } from 'svelte';

	/**
	 * A modal dialog for the Files tab (IMM-2431): labelled by its title, focus
	 * moves in on open (to the element marked `data-autofocus`, else the first
	 * control), Tab and Shift+Tab cycle inside it, Escape closes, and focus
	 * returns to what had it before. It is moved to the body and the rest of the page is made inert while it is open.
	 */
	let { title, onclose, children, wide = false }: { title: string; onclose: () => void; children: Snippet; wide?: boolean } = $props();

	let box: HTMLDivElement;
	let backdrop: HTMLDivElement;
	const titleId = `file-dialog-${Math.random().toString(36).slice(2, 8)}`;
	const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

	const focusables = () => Array.from(box.querySelectorAll<HTMLElement>(FOCUSABLE));

	onMount(() => {
		const before = document.activeElement as HTMLElement | null;
		const inerted: HTMLElement[] = [];
		// Moved to the body so the rest of the page can be made inert beside it.
		document.body.appendChild(backdrop);
		for (const sib of Array.from(document.body.children)) {
			if (sib instanceof HTMLElement && sib !== backdrop && !sib.inert) {
				sib.inert = true;
				inerted.push(sib);
			}
		}
		tick().then(() => {
			const el = box.querySelector<HTMLElement>('[data-autofocus]') ?? focusables()[0] ?? box;
			el.focus();
		});
		return () => {
			for (const s of inerted) s.inert = false;
			// Svelte removes its nodes where it put them; this one was moved, so it goes itself.
			backdrop.remove();
			// Back to the opener if it is still there and usable, else the page's heading.
			if (before?.isConnected && !(before as HTMLButtonElement).disabled && !before.closest('[inert]')) before.focus();
			else document.querySelector<HTMLElement>('[data-files-focus]')?.focus();
		};
	});

	function onkeydown(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.stopPropagation();
			onclose();
			return;
		}
		if (e.key !== 'Tab') return;
		const items = focusables();
		if (items.length === 0) {
			e.preventDefault();
			return;
		}
		const first = items[0];
		const last = items[items.length - 1];
		const active = document.activeElement;
		if (e.shiftKey && (active === first || !box.contains(active))) {
			e.preventDefault();
			last.focus();
		} else if (!e.shiftKey && (active === last || !box.contains(active))) {
			e.preventDefault();
			first.focus();
		}
	}
</script>

<div class="backdrop" bind:this={backdrop}>
	<div bind:this={box} class="dialog" class:wide role="dialog" aria-modal="true" aria-labelledby={titleId} tabindex="-1" {onkeydown}>
		<h2 id={titleId}>{title}</h2>
		{@render children()}
	</div>
</div>

<style>
	.backdrop {
		position: fixed;
		inset: 0;
		z-index: 50;
		display: grid;
		place-items: center;
		padding: var(--space-m, 1rem);
		background: var(--scrim);
	}

	.dialog {
		width: min(100%, 26rem);
		max-height: 100%;
		overflow: auto;
		padding: var(--space-l, 1.5rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-l, 12px);
		background: var(--surface);
		color: var(--ink);
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.dialog.wide {
		width: min(100%, 34rem);
	}

	h2 {
		margin: 0;
		font-size: 1.2rem;
		overflow-wrap: anywhere;
	}
</style>
