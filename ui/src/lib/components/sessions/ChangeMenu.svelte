<script lang="ts">
	import { MenuButton } from '$lib/menuButton.svelte';

	/**
	 * A small text link that opens a menu of choices (IMM-2790): the link's text is the current choice, the menu
	 * lists the options with the current one marked. The same menu button as the Activity panel's ellipsis
	 * (MessageActions, IMM-2784; ARIA APG): arrows move, Home and End jump, Escape closes and returns focus to the
	 * link, Tab closes, a click outside closes, and choosing an item closes it. It opens upward because it sits at
	 * the bottom of the viewport, and scrolls itself into view.
	 */
	export interface MenuOption {
		value: string;
		label: string;
		current: boolean;
	}
	let {
		label,
		menuLabel,
		options,
		loading = false,
		failure = null,
		busy = false,
		testid,
		onopen,
		onpick
	}: {
		/** The link's text: what the session has now. */
		label: string;
		/** The menu's accessible name, e.g. "Change model". */
		menuLabel: string;
		options: MenuOption[];
		/** The options are being read. */
		loading?: boolean;
		/** Why the options could not be read; shown in the menu in place of them. */
		failure?: string | null;
		/** A change is under way: the link is disabled. */
		busy?: boolean;
		testid: string;
		/** Called each time the menu opens, so the options are read fresh. */
		onopen?: () => void;
		onpick: (value: string) => void;
	} = $props();

	const uid = $props.id();
	// The menu button pattern is the shared helper's (IMM-2808). The menu is in the top layer (a popover) where the
	// browser has them, placed above the link by its measured position: the comms area scrolls inside itself on a phone,
	// and would clip a menu that opened inside it. A scroll of the page or of any container moves the link out from
	// under the fixed menu, so it closes; a scroll inside the menu (a long list) does not.
	const mb = new MenuButton({
		popover: true,
		scrollIntoView: true,
		closeOnScroll: true,
		closeOnResize: true,
		onOpen: () => onopen?.(),
		// Placed through the CSSOM, not a style attribute (the app's style-src is self).
		place: (menu, r) => {
			const left = Math.max(8, Math.round(r.left));
			menu.style.setProperty('left', `${left}px`);
			menu.style.setProperty('max-width', `calc(100vw - ${left}px - 8px)`);
			menu.style.setProperty('bottom', `${Math.round(window.innerHeight - r.top) + 4}px`);
			menu.style.setProperty('max-height', `${Math.max(120, Math.round(r.top) - 12)}px`);
		}
	});

	// The options arrive after the menu opened (they are read on open): the keyboard user who opened it with focus
	// on the menu itself lands on the current item once they are there.
	$effect(() => {
		if (mb.open && options.length > 0 && mb.menu && document.activeElement === mb.menu) mb.focusCurrent();
	});

	function pick(o: MenuOption) {
		mb.close(true);
		if (!o.current) onpick(o.value);
	}
</script>

<span class="wrap">
	<button
		type="button"
		class="link"
		bind:this={mb.trigger}
		data-testid={`${testid}-link`}
		aria-haspopup="menu"
		aria-expanded={mb.open}
		aria-controls={mb.open ? `${uid}-menu` : undefined}
		aria-label={`${menuLabel}: ${label}`}
		title={label}
		aria-disabled={busy ? 'true' : undefined}
		onclick={() => {
			if (busy) return;
			mb.toggle('current');
		}}
		onkeydown={mb.onTriggerKey}>{busy ? 'Changing…' : label}</button
	>
	{#if mb.open}
		<div bind:this={mb.menu} id={`${uid}-menu`} class="choice-menu" popover="manual" role="menu" aria-label={menuLabel} tabindex="-1" data-testid={`${testid}-menu`} onkeydown={mb.onMenuKey}>
			{#if failure}
				<p class="note error" role="alert">{failure}</p>
			{:else if loading && options.length === 0}
				<p class="note" role="status">Loading…</p>
			{:else}
				{#each options as o (o.value)}
					<button type="button" class="item" role="menuitemradio" aria-checked={o.current} tabindex="-1" data-testid={`${testid}-option`} onclick={() => pick(o)}>
						{o.label}
					</button>
				{/each}
			{/if}
		</div>
	{/if}
</span>

<style>
	.wrap {
		position: relative;
		min-width: 0;
		max-width: 100%;
		display: inline-flex;
	}

	.link {
		font: inherit;
		font-size: var(--text-s, 0.85rem);
		min-height: var(--touch, 44px);
		max-width: 100%;
		padding: 0 0.4rem;
		border: 0;
		background: transparent;
		color: var(--ink-dim);
		text-decoration: underline;
		text-underline-offset: 0.2em;
		cursor: pointer;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.link:hover,
	.link:focus-visible,
	.link[aria-expanded='true'] {
		color: var(--ink);
	}

	.link[aria-disabled='true'] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.choice-menu {
		position: fixed;
		inset: auto;
		margin: 0;
		min-width: 12rem;
		overflow-y: auto;
		display: grid;
		padding: 0.25rem;
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-s);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: var(--shadow-card);
	}

	.item {
		display: flex;
		align-items: center;
		gap: 0.4rem;
		font: inherit;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		border: 0;
		border-radius: calc(var(--radius-s) * 0.7);
		background: transparent;
		color: inherit;
		text-align: left;
		cursor: pointer;
	}

	.item:hover,
	.item:focus-visible {
		background: var(--surface);
	}

	/* The tick marking the current item, as a pseudo-element so the item's text is just its label. */
	.item::before {
		content: '';
		display: inline-block;
		width: 1em;
		flex: none;
	}

	.item[aria-checked='true']::before {
		content: '✓';
	}

	.note {
		margin: 0;
		padding: 0.5rem 0.6rem;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.error {
		color: var(--red);
	}
</style>
