<script lang="ts">
	/**
	 * The tabs of the session's stream window (IMM-2637): Main first, then one per opened agent, each with a close
	 * button. On a phone the bar scrolls sideways inside itself, never the page.
	 */
	let {
		tabs,
		active,
		label,
		onselect,
		onclose
	}: {
		/** The agent ids with a tab, after Main. */
		tabs: string[];
		/** The agent showing, or null for Main. */
		active: string | null;
		label: (id: string) => string;
		onselect: (id: string | null) => void;
		onclose: (id: string) => void;
	} = $props();

	// The bar's measured height goes to its host (the stream's wrapper) as --tabs-h, so the stream's scroll targets can
	// stop below the tabs as well as the page's bars (IMM-2866). Removed with the bar.
	let bar = $state<HTMLElement>();
	$effect(() => {
		const el = bar;
		const host = el?.parentElement;
		if (!el || !host) return;
		const apply = () => host.style.setProperty('--tabs-h', `${el.getBoundingClientRect().height}px`);
		apply();
		const ro = new ResizeObserver(apply);
		ro.observe(el);
		return () => {
			ro.disconnect();
			host.style.removeProperty('--tabs-h');
		};
	});
</script>

<div class="bar" bind:this={bar} role="tablist" aria-label="Streams" data-testid="agent-tabs">
	<button type="button" role="tab" class="tab" aria-selected={active === null} onclick={() => onselect(null)}>Main</button>
	{#each tabs as id (id)}
		<span class="agent" class:current={active === id}>
			<button type="button" role="tab" class="tab" aria-selected={active === id} data-agent-tab={id} onclick={() => onselect(id)}>{label(id)}</button>
			<button type="button" class="close" aria-label="Close {label(id)} tab" onclick={() => onclose(id)}>×</button>
		</span>
	{/each}
</div>

<style>
	.bar {
		display: flex;
		flex-wrap: nowrap;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		max-width: 100%;
		overflow-x: auto;
		border-bottom: 1px solid var(--border);
		/* Stays under the page's sticky bars (--stuck-h, IMM-2866) while the sub-agent's stream scrolls beneath it. */
		position: sticky;
		top: var(--stuck-h, 0px);
		z-index: 7;
		background: var(--page);
	}

	/* A short viewport (a phone with the keyboard open, or landscape) cannot spare the tabs' height as well as the
	   menu and the page bar: the tabs scroll away with the stream there, and stay sticky otherwise (IMM-2866). */
	@media (max-height: 500px) {
		.bar {
			position: static;
		}
	}

	.agent {
		display: inline-flex;
		flex: none;
		align-items: center;
	}

	.tab,
	.close {
		flex: none;
		min-height: var(--touch, 44px);
		padding: 0 0.75rem;
		font: inherit;
		border: none;
		border-bottom: 2px solid transparent;
		background: none;
		color: inherit;
		cursor: pointer;
		white-space: nowrap;
	}

	.tab {
		max-width: 12rem;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.close {
		padding: 0 0.5rem;
		color: var(--ink-dim);
	}

	.tab[aria-selected='true'] {
		font-weight: var(--font-semibold, 600);
		border-bottom-color: currentColor;
	}

	.tab:focus-visible,
	.close:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: -2px;
	}
</style>
