<script lang="ts">
	/**
	 * The one way back (IMM-2797, nav-review R7; the same piece of UI as R1's project link on a session): the trail to
	 * the page ("Org / Project / Session" where each applies) as links, the last item being the page itself and marked
	 * `aria-current="page"`. Up to 760px the trail collapses to a back arrow and the parent's name (the item before the
	 * last), a 44px target. Navigation only: no sibling lists.
	 */
	export type Crumb = { label: string; href?: string };
	let { items, testid = 'breadcrumb' }: { items: readonly Crumb[]; testid?: string } = $props();
	// The parent is the nearest item that links somewhere before the page itself.
	const parent = $derived.by(() => {
		for (let i = items.length - 2; i >= 0; i--) if (items[i].href) return i;
		return -1;
	});
</script>

<nav class="breadcrumb" aria-label="Breadcrumb" data-testid={testid}>
	<ol>
		{#each items as item, i (i)}
			{@const last = i === items.length - 1}
			<li class:parent={i === parent} class:last>
				{#if last || !item.href}
					<span class="item" aria-current={last ? 'page' : undefined}>{item.label}</span>
				{:else}
					<a href={item.href} title={item.label}>
						{#if i === parent}<svg class="arrow" viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false"><path d="M19 12H5M11 6l-6 6 6 6" /></svg>{/if}
						<span class="item">{item.label}</span>
					</a>
				{/if}
			</li>
		{/each}
	</ol>
</nav>

<style>
	.breadcrumb {
		min-width: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
	}

	ol {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	li {
		display: flex;
		align-items: center;
		min-width: 0;
		min-height: var(--touch, 44px);
	}

	li:not(.last)::after {
		content: '/';
		padding: 0 var(--space-xs, 0.25rem);
	}

	a {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: var(--touch, 44px);
		color: inherit;
		text-decoration: none;
	}

	a:hover,
	a:focus-visible {
		text-decoration: underline;
	}

	.item {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	[aria-current='page'] {
		color: var(--ink);
	}

	.arrow {
		display: none;
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	/* A phone: only the parent shows, as an arrow and its name, in a box at least 44px square. */
	@media (max-width: 760px) {
		li:not(.parent) {
			display: none;
		}

		li.parent::after {
			content: none;
		}

		li.parent a {
			min-width: var(--touch, 44px);
		}

		.arrow {
			display: block;
		}
	}
</style>
