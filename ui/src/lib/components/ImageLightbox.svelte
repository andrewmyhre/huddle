<script lang="ts">
	import { onMount } from 'svelte';
	import { inertOutside } from '$lib/inertOutside';

	/**
	 * The original of an attachment image, full size, over the thread (IMM-2852): fixed over the page with a scrim,
	 * so it opens where the person tapped and is dismissed in place. Mount it while it is open. On mount focus moves
	 * to Close and the control that opened it is remembered; the page behind is inert and its scroll locked; Escape,
	 * the Close button or a tap on the scrim dismisses, and focus returns to the opener. The image is the original (the
	 * content route), fitted whole inside the screen.
	 */
	let { src, alt, onclose }: { src: string; alt: string; onclose: () => void } = $props();

	let backdrop: HTMLElement | undefined = $state();
	let close: HTMLButtonElement | undefined = $state();
	// The original did not load: say so instead of showing a broken image.
	let failed = $state(false);

	onMount(() => {
		const active = document.activeElement;
		const opener = active instanceof HTMLElement && active !== document.body ? active : null;
		close?.focus();
		const overflow = document.body.style.overflow;
		document.body.style.overflow = 'hidden';
		const release = backdrop ? inertOutside(backdrop) : undefined;
		return () => {
			release?.();
			document.body.style.overflow = overflow;
			if (opener?.isConnected) opener.focus();
		};
	});

	function keys(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			onclose();
		} else if (e.key === 'Tab') {
			// Close is the only control: keep focus on it.
			e.preventDefault();
			close?.focus();
		}
	}
</script>

<div class="backdrop" bind:this={backdrop} role="dialog" aria-modal="true" aria-label={alt} tabindex="-1" onkeydown={keys}>
	<!-- A tap on the scrim dismisses, as Escape does; the keyboard has Escape and Close. -->
	<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
	<div class="scrim" data-testid="lightbox-scrim" onclick={onclose}></div>
	{#if failed}
		<p class="sorry" role="alert">The image could not be loaded.</p>
	{:else}
		<img {src} {alt} onerror={() => (failed = true)} />
	{/if}
	<button type="button" class="button x" bind:this={close} onclick={onclose}>Close</button>
</div>

<style>
	.backdrop {
		position: fixed;
		inset: 0;
		/* Above the toast region (30) and ConfirmDialog (40). */
		z-index: 45;
		display: grid;
		place-items: center;
		padding: var(--space-m, 1rem);
	}

	.backdrop:focus {
		outline: none;
	}

	.scrim {
		position: absolute;
		inset: 0;
		background: var(--scrim);
	}

	img {
		position: relative;
		display: block;
		max-width: 100%;
		max-height: calc(100dvh - 2 * var(--space-m, 1rem) - var(--touch, 44px) - var(--space-xs, 0.5rem));
		object-fit: contain;
		pointer-events: none;
	}

	.sorry {
		position: relative;
		margin: 0;
		padding: var(--space-m, 1rem);
		border-radius: var(--radius-l);
		background: var(--surface);
		color: var(--ink);
	}

	.x {
		position: absolute;
		top: var(--space-s, 0.5rem);
		right: var(--space-s, 0.5rem);
		min-height: var(--touch, 44px);
		min-width: var(--touch, 44px);
	}
</style>
