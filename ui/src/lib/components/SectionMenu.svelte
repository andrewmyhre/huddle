<script lang="ts">
	import { goto } from '$app/navigation';
	import { BACK_HREF, escMeansBack, type SectionMenuItem } from '$lib/sectionMenu';

	/**
	 * A section's side menu (IMM-2941, step D of IMM-2937): a `<- Back` button with an `Esc` hint over the section's
	 * menu. A section's layout mounts it inside `<LeftPane level="section">`, so it shows on every page below the
	 * layout that has no menu of its own. Back goes to the Sessions page; `Esc` does the same unless the key was
	 * already used, the person is typing, or a dialog is open (`escMeansBack`). The entries are links, the open one
	 * marked `aria-current="page"`, so the selected entry lives in the URL.
	 */
	let { title, label, items }: { title: string; label: string; items: SectionMenuItem[] } = $props();

	const uid = $props.id();

	function back() {
		void goto(BACK_HREF);
	}

	function onKey(e: KeyboardEvent) {
		if (!escMeansBack(e)) return;
		e.preventDefault();
		back();
	}
</script>

<svelte:window onkeydown={onKey} />

<nav class="section-menu" aria-label={label} data-testid="section-menu">
	<button type="button" class="back" data-testid="section-back" aria-keyshortcuts="Escape" onclick={back}>
		<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M19 12H5M11 6l-6 6 6 6" /></svg>
		<span class="back-label">Back</span>
		<kbd class="hint" aria-hidden="true">Esc</kbd>
	</button>
	<div class="title" id="{uid}-title">{title}</div>
	<ul aria-labelledby="{uid}-title">
		{#each items as item, n (item.key)}
			{#if item.group && item.group !== items[n - 1]?.group}
				<li class="group" role="presentation">{item.group}</li>
			{/if}
			<li>
				<a href={item.href} aria-current={item.current ? 'page' : undefined}>{item.label}</a>
			</li>
		{/each}
	</ul>
</nav>

<style>
	.section-menu {
		padding: 0.75rem;
		display: grid;
		gap: 0.25rem;
		min-width: 0;
	}

	.back {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--touch, 44px);
		padding: 0.35rem 0.5rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
		text-align: left;
	}

	.back:hover {
		background: var(--hover);
	}

	.back:focus-visible,
	a:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: -2px;
	}

	.back-label {
		flex: 1;
	}

	.hint {
		padding: 0 0.4rem;
		border: 1px solid var(--border);
		border-radius: var(--radius-xs);
		color: var(--ink-dim);
		font: inherit;
		font-size: 0.75rem;
		line-height: 1.4rem;
	}

	.title {
		margin: var(--space-s) 0 0;
		padding: 0 0.5rem;
		font-size: 1.1rem;
		font-weight: 600;
		overflow-wrap: anywhere;
	}

	ul {
		list-style: none;
		margin: 0;
		padding: 0;
	}

	a {
		display: flex;
		align-items: center;
		min-height: var(--touch, 44px);
		padding: 0.35rem 0.5rem;
		border-radius: var(--radius-xs);
		text-decoration: none;
		color: inherit;
		overflow-wrap: anywhere;
	}

	a:hover {
		background: var(--hover);
	}

	a[aria-current='page'] {
		font-weight: 600;
		background: var(--selected);
		/* The tint alone is about 1.3:1: an inset bar in the text colour marks the entry too. */
		box-shadow: inset 3px 0 0 currentColor;
	}

	@media (forced-colors: active) {
		a[aria-current='page'] {
			outline: 2px solid Highlight;
			outline-offset: -2px;
		}
	}

	.group {
		margin-top: var(--space-m);
		padding: 0 0.5rem;
		font-size: 0.75rem;
		color: var(--ink-dim);
		text-transform: uppercase;
		letter-spacing: 0.05em;
	}
</style>
