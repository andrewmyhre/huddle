<script lang="ts" module>
	/** IMM-3257: where the navigator keeps its tab and whether it is collapsed, per browser (as the inputs panel's, IMM-3199). */
	export const TAB_KEY = 'huddle.workflowEditor.navTab';
	export const NAV_COLLAPSED_KEY = 'huddle.workflowEditor.navCollapsed';

	/** IMM-3257: the navigator's tabs; IMM-3260: Overview (the minimap) first, and the tab shown when none is kept. */
	export const TABS = [
		{ id: 'overview', label: 'Overview' },
		{ id: 'outline', label: 'Outline' }
	] as const;
	export type NavTab = (typeof TABS)[number]['id'];

	function storage(): Pick<Storage, 'getItem' | 'setItem'> | null {
		try {
			return globalThis.localStorage ?? null;
		} catch {
			return null;
		}
	}

	export function readTab(): NavTab {
		const v = storage()?.getItem(TAB_KEY);
		return TABS.find((t) => t.id === v)?.id ?? TABS[0].id;
	}
</script>

<script lang="ts">
	import OutlineTab from './OutlineTab.svelte';
	import OverviewTab from './OverviewTab.svelte';
	import type { RunGraph } from './runGraph';
	import type { Flow } from './flow';
	import type { SectionDraft } from './sections';

	/**
	 * IMM-3257 (owner 2026-12-12): the editor's navigator, below the floating Inputs panel, desktop only (the page leaves it
	 * out when narrow). `scroller` is the graph's scrolling box.
	 */
	let { flow, sections, scroller, run }: { flow: Flow; sections: SectionDraft[]; scroller: HTMLElement | undefined; run?: RunGraph | null } = $props();

	let tab = $state<NavTab>(readTab());
	let collapsed = $state(storage()?.getItem(NAV_COLLAPSED_KEY) === '1');

	function pick(next: NavTab) {
		tab = next;
		try {
			storage()?.setItem(TAB_KEY, next);
		} catch {
			// Blocked storage: the tab is kept for this visit only.
		}
	}

	function fold() {
		collapsed = !collapsed;
		try {
			storage()?.setItem(NAV_COLLAPSED_KEY, collapsed ? '1' : '0');
		} catch {
			// As above.
		}
	}

	function tabKey(e: KeyboardEvent, at: number) {
		const to = e.key === 'ArrowRight' ? at + 1 : e.key === 'ArrowLeft' ? at - 1 : -1;
		if (to < 0 || to >= TABS.length) return;
		e.preventDefault();
		pick(TABS[to].id);
		(e.currentTarget as HTMLElement).parentElement?.querySelectorAll<HTMLElement>('[role="tab"]')[to]?.focus();
	}
</script>

<section class="nav" class:collapsed data-testid="navigator" aria-label="Navigator">
	<div class="head">
		<div class="tabs" role="tablist" aria-label="Navigator views">
			{#each TABS as t, at (t.id)}
				<button type="button" role="tab" id="nav-tab-{t.id}" aria-selected={tab === t.id} aria-controls={collapsed ? undefined : 'nav-body'} tabindex={tab === t.id ? 0 : -1} onclick={() => pick(t.id)} onkeydown={(e) => tabKey(e, at)}>{t.label}</button>
			{/each}
		</div>
		<button type="button" class="fold" aria-expanded={!collapsed} aria-label={collapsed ? 'Expand navigator' : 'Collapse navigator'} onclick={fold}>{collapsed ? '▸' : '▾'}</button>
	</div>
	{#if !collapsed}
		<div class="body" id="nav-body" role="tabpanel" aria-labelledby="nav-tab-{tab}">
			{#if tab === 'overview'}
				<OverviewTab {flow} {sections} {scroller} {run} />
			{:else if tab === 'outline'}
				<OutlineTab {flow} {sections} {scroller} />
			{/if}
		</div>
	{/if}
</section>

<style>
	.nav {
		display: flex;
		flex: 0 1 auto;
		flex-direction: column;
		width: 18rem;
		max-width: 100%;
		min-height: 0;
		border-top: 1px solid var(--divider);
		background: var(--surface-raised);
		color: var(--ink);
	}

	.head {
		display: flex;
		flex: none;
		align-items: center;
		justify-content: space-between;
		padding: 0 0.1875rem 0 0.375rem;
		border-bottom: 1px solid var(--divider);
	}

	.nav.collapsed .head {
		border-bottom: 0;
	}

	.tabs {
		display: flex;
		gap: 0.1875rem;
	}

	.tabs button {
		padding: var(--space-xxs) var(--space-xxs);
		border: 0;
		border-bottom: 2px solid transparent;
		background: none;
		color: var(--ink-dim);
		font: inherit;
		font-size: 0.6875rem;
		font-weight: var(--font-semibold);
		letter-spacing: 0.06em;
		text-transform: uppercase;
		cursor: pointer;
	}

	.tabs button[aria-selected='true'] {
		border-bottom-color: var(--accent);
		color: var(--ink);
	}

	.tabs button:focus-visible,
	.fold:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: -2px;
	}

	.fold {
		min-width: 1.5rem;
		padding: 0.125rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: none;
		color: var(--ink-dim);
		font: inherit;
		cursor: pointer;
	}

	.fold:hover {
		background: var(--hover);
	}

	.body {
		min-height: 0;
		max-height: 40vh;
		overflow: auto;
	}

	/* IMM-3257: the graph element an outline item points at, outlined for a moment. */
	:global([data-nav-flash]) {
		outline: 2px solid var(--accent);
		outline-offset: 2px;
		border-radius: var(--radius-xs);
	}
</style>
