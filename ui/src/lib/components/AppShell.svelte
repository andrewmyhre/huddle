<script lang="ts">
	import { onMount, type Snippet } from 'svelte';
	import { page } from '$app/state';
	import { isGlobalAdmin, type Me } from '$lib/api';
	import { leftPane } from '$lib/leftPane.svelte';
	import { narrow } from '$lib/narrow.svelte';
	import { RAIL_WIDTH, shell } from '$lib/shell.svelte';
	import { barTitle } from '$lib/barTitle.svelte';
	import SideMenuIcon from './SideMenuIcon.svelte';
	import ShellServices from './ShellServices.svelte';
	import ShellNav from './ShellNav.svelte';
	import ShellFooter from './ShellFooter.svelte';
	import ShellRail from './ShellRail.svelte';

	/**
	 * The app shell (IMM-2938): a left pane and a main pane with a draggable divider between them.
	 *
	 * - The left pane holds whatever a page registers with `<LeftPane>` (lib/leftPane.svelte.ts), or the plain
	 *   navigation list until then, and always the footer (avatar, settings, go to) under it.
	 * - The divider resizes the pane: 420px by default, 560px at most; dragged below 240px the pane snaps to a rail
	 *   of glyphs, and dragging it out, the rail's chevron or the arrow keys open it again. The layout is kept per browser.
	 * - At phone width (760px, narrow.svelte.ts) one pane shows at a time, `shell.pane`, chosen with
	 *   `shell.showPane('left' | 'main')`. The main pane has a bar with a Menu button back to the left pane.
	 *
	 * Both panes stay mounted whichever shows (the other is `hidden`), so a page keeps its state while the list is open.
	 */
	let { children }: { children: Snippet } = $props();

	let me = $state<Me | null>(null);
	const phone = $derived(narrow.current);
	const railed = $derived(!phone && shell.collapsed);
	// The gear opens the Settings section (IMM-2941) for a global Admin, the only person it admits. Everyone else's
	// settings are their own appearance, Account > Appearance, so the gear never leads to a page that refuses them.
	const settingsHref = $derived(isGlobalAdmin(me) ? '/settings' : '/account/appearance');
	const entry = $derived(leftPane.current);
	const titleContent = $derived(barTitle.current);

	// Focus follows the control the person used (IMM-3065): opening the menu moves it to the close control, closing puts it
	// back on the opener. Set only by those paths, so the shell's own flips (the first paint, a followed link) leave it alone.
	let opener = $state<HTMLButtonElement>();
	let closer = $state<HTMLButtonElement>();
	let focusNext: 'opener' | 'closer' | null = null;
	function openMenu() {
		focusNext = 'closer';
		shell.showPane('left');
	}
	function closeMenu() {
		focusNext = 'opener';
		shell.showPane('main');
	}
	$effect(() => {
		const pane = shell.pane;
		const want = focusNext;
		if (!want) return;
		focusNext = null;
		queueMicrotask(() => (pane === 'left' ? closer : opener)?.focus());
	});

	onMount(() => {
		shell.load();
		const stop = narrow.watch();
		// A phone lands on the list first, at the bare Sessions address; a link to anything else (a session, a form, a
		// page) opens that page.
		shell.showPane(narrow.current && page.url.pathname === '/' && page.url.search === '' ? 'left' : 'main');
		return stop;
	});

	// Following a link on a phone shows the page it leads to: a new path, or another session. Not any change of the
	// query, so a filter kept in the URL by the left pane's own list does not eject the person from it. And a page's own
	// showPane wins: the flip waits a microtask and yields if showPane was called meanwhile (a page that redirects
	// and then shows the list). The bare `/` redirects (routes/+page.svelte), so a phone that lands there ends on the
	// main pane unless the page that owns the list calls showPane('left') after the redirect.
	let seenKey: string | null = null;
	$effect(() => {
		const key = `${page.url.pathname}\n${page.url.searchParams.get('session') ?? ''}`;
		const was = seenKey;
		seenKey = key;
		if (was === null || was === key) return;
		const seen = shell.paneCalls;
		queueMicrotask(() => {
			if (shell.paneCalls === seen && narrow.current) shell.showPane('main');
		});
	});
	function onLeftClick(e: MouseEvent) {
		// The same link again leaves the URL as it is, so the URL effect above would not fire for it.
		// A click a row took for itself (Select items ticks it, preventDefault) is not a visit.
		if (e.defaultPrevented) return;
		if (phone && (e.target as HTMLElement | null)?.closest('a[href]')) shell.showPane('main');
	}
	function onLeftKey(e: KeyboardEvent) {
		if (phone && e.key === 'Escape' && !e.defaultPrevented) {
			e.preventDefault();
			closeMenu();
		}
	}

	// ---- The divider ----
	let drag: { x: number; w: number; collapsed: boolean; width: number } | null = null;
	let dragging = $state(false);
	function dragStart(e: PointerEvent) {
		// No native drag of a link or a text selection under the pointer, and the pointer stays on the divider.
		e.preventDefault();
		drag = { x: e.clientX, w: shell.paneWidth, collapsed: shell.collapsed, width: shell.width };
		dragging = true;
		(e.currentTarget as HTMLElement).setPointerCapture?.(e.pointerId);
	}
	// A cancelled pointer (the browser took it for something else) is not a drop: put the pane back as it was.
	function dragAbort() {
		if (!drag) return;
		shell.restore(drag.width, drag.collapsed);
		drag = null;
		dragging = false;
	}
	function dragMove(e: PointerEvent) {
		if (drag) shell.preview(drag.w + e.clientX - drag.x);
	}
	function dragEnd(e: PointerEvent) {
		if (!drag) return;
		shell.set(drag.w + e.clientX - drag.x);
		drag = null;
		dragging = false;
	}
	function resizeKey(e: KeyboardEvent) {
		const step = e.shiftKey ? 48 : 16;
		if (e.key === 'ArrowRight') {
			// From the rail the first press opens the pane at the width it had.
			if (shell.collapsed) shell.expand();
			else shell.set(shell.effective + step);
		} else if (e.key === 'ArrowLeft') {
			if (!shell.collapsed) shell.set(shell.effective - step);
		} else if (e.key === 'Home') shell.collapse();
		else if (e.key === 'End') shell.set(shell.max);
		else return;
		e.preventDefault();
	}
</script>

<svelte:window onresize={() => shell.resize()} />

<ShellServices bind:me />

<div class="shell" class:phone class:dragging data-pane={shell.pane} style:--left-w="{shell.paneWidth}px">
	<!-- svelte-ignore a11y_no_noninteractive_element_interactions, a11y_click_events_have_key_events -->
	<aside class="left" aria-label={railed ? 'Sidebar (collapsed)' : (entry?.label ?? 'Sidebar')} data-testid="left-pane" hidden={phone && shell.pane !== 'left'} onclick={onLeftClick} onkeydown={onLeftKey}>
		{#if railed}
			<ShellRail {me} {settingsHref} />
		{:else}
			{#if phone}
				<button type="button" class="phone-close" bind:this={closer} aria-label="Close menu" aria-expanded="true" data-testid="shell-close-left" onclick={closeMenu}>
					<SideMenuIcon />
				</button>
			{/if}
			<div class="left-body" data-testid="left-body">
				{#if entry}{@render entry.content()}{:else}<ShellNav {me} />{/if}
			</div>
			<!-- Signed out there is nothing to open: no account, no settings, no go to. -->
			{#if me}<ShellFooter {me} {settingsHref} />{/if}
		{/if}
		{#if !phone}
			<!-- svelte-ignore a11y_no_noninteractive_tabindex, a11y_no_noninteractive_element_interactions -->
			<div
				class="divider"
				data-testid="shell-divider"
				role="separator"
				aria-orientation="vertical"
				aria-label="Resize the sidebar"
				aria-valuemin={RAIL_WIDTH}
				aria-valuemax={shell.max}
				aria-valuenow={shell.paneWidth}
				tabindex="0"
				onpointerdown={dragStart}
				onpointermove={dragMove}
				onpointerup={dragEnd}
				onpointercancel={dragAbort}
				onkeydown={resizeKey}
			></div>
		{/if}
	</aside>
	<div class="main" data-testid="main-pane" hidden={phone && shell.pane !== 'main'}>
		{#if phone}
			<div class="phone-bar" data-testid="phone-bar">
				<button type="button" class="menu-button" bind:this={opener} aria-label="Open menu" aria-expanded={shell.pane === 'left'} data-testid="shell-show-left" onclick={openMenu}>
					<SideMenuIcon />
				</button>
				{#if titleContent}<div class="phone-title" data-testid="phone-title">{@render titleContent()}</div>{/if}
			</div>
		{/if}
		<div class="content">
			{@render children()}
		</div>
	</div>
</div>

<style>
	[hidden] {
		display: none !important;
	}

	.shell {
		display: grid;
		grid-template-columns: var(--left-w) minmax(0, 1fr);
		min-height: 100vh;
	}

	/* The left pane is pinned to the viewport while the page scrolls past it (IMM-2550): a column of its content, which
	   scrolls inside itself, and the footer. */
	.left {
		position: sticky;
		top: 0;
		align-self: start;
		display: flex;
		flex-direction: column;
		height: 100dvh;
		min-width: 0;
		background: var(--page);
		border-right: 1px solid var(--divider);
	}

	.left-body {
		flex: 1 1 auto;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
	}

	/* The drag handle: a strip over the pane's right edge, so the 1px border is the only thing drawn until it is used. */
	.divider {
		position: absolute;
		top: 0;
		right: -0.3rem;
		width: 0.6rem;
		height: 100%;
		z-index: 10;
		cursor: col-resize;
		touch-action: none;
		user-select: none;
		-webkit-user-drag: none;
	}

	/* While the divider is dragged nothing under the pointer is selected or starts a native drag. */
	.shell.dragging {
		user-select: none;
		cursor: col-resize;
	}

	.shell.dragging :global(a),
	.shell.dragging :global(img) {
		-webkit-user-drag: none;
	}

	.divider:hover,
	.divider:focus-visible {
		background: color-mix(in srgb, var(--accent) 45%, transparent);
	}

	.main {
		min-width: 0;
	}

	/* Phone width (760px, narrow.svelte.ts): one pane at a time. */
	.shell.phone {
		display: block;
		/* The bar's height, for the sticky rows stacked below it: the touch-sized button, the padding and the border.
		   The Sessions page measures the real bar and overwrites this (--menu-bar). */
		--menu-bar: calc(var(--touch) + 0.5rem + 1px);
	}

	.shell.phone .left {
		position: static;
		height: 100dvh;
		border-right: 0;
	}

	.shell.phone .phone-close {
		display: flex;
		align-items: center;
		justify-content: center;
		align-self: flex-end;
		flex: none;
		min-width: var(--touch);
		min-height: var(--touch);
		margin: 0.25rem 0.5rem 0 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.shell.phone .phone-bar {
		/* Pinned to the top while the page scrolls, so the way back to the list is in reach (IMM-2589). */
		position: sticky;
		top: 0;
		z-index: 9;
		display: flex;
		align-items: center;
		gap: 0.25rem;
		padding: 0.25rem 0.5rem;
		background: var(--page);
		border-bottom: 1px solid var(--divider);
	}

	/* The page's title shares the bar's row with the button and takes the rest of it (IMM-3065); a long one is cut. */
	.phone-title {
		flex: 1 1 0;
		min-width: 0;
	}

	.menu-button {
		flex: none;
		display: flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch);
		min-height: var(--touch);
		padding: 0 0.5rem;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}
</style>
