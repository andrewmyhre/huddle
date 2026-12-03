<script lang="ts">
	/**
	 * A tab bar for tabs that switch panels on one page (IMM-2459): role=tablist
	 * with roving tabindex, ArrowLeft/ArrowRight (wrapping), Home and End, and
	 * selection that follows focus. Controlled: the parent owns `active` (it
	 * keeps it in the URL) and renders the tabpanels, giving each
	 * id={panelId(idBase, key)} role="tabpanel" aria-labelledby={tabId(idBase, key)}.
	 * On a phone the bar scrolls sideways inside itself and the page does not.
	 */
	import { tabId, panelId, type SettingsTab } from './settingsTabs';

	let {
		tabs,
		active,
		onselect,
		idBase,
		label
	}: {
		tabs: SettingsTab[];
		active: string;
		onselect: (key: string) => void;
		idBase: string;
		label: string;
	} = $props();

	let bar: HTMLElement | undefined = $state();

	function move(to: number) {
		const t = tabs[(to + tabs.length) % tabs.length];
		onselect(t.key);
		bar?.querySelector<HTMLElement>(`[id="${tabId(idBase, t.key)}"]`)?.focus();
	}

	function onkeydown(e: KeyboardEvent, i: number) {
		if (e.key === 'ArrowRight') move(i + 1);
		else if (e.key === 'ArrowLeft') move(i - 1);
		else if (e.key === 'Home') move(0);
		else if (e.key === 'End') move(tabs.length - 1);
		else return;
		e.preventDefault();
	}

	// On a phone the active tab may start off screen in the scrolling bar: bring it in.
	$effect(() => {
		active;
		bar?.querySelector<HTMLElement>('[aria-selected="true"]')?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' });
	});
</script>

<div class="tabs" role="tablist" aria-label={label} bind:this={bar}>
	{#each tabs as t, i (t.key)}
		<button
			type="button"
			role="tab"
			id={tabId(idBase, t.key)}
			aria-selected={t.key === active}
			aria-controls={panelId(idBase, t.key)}
			tabindex={t.key === active ? 0 : -1}
			onclick={() => onselect(t.key)}
			onkeydown={(e) => onkeydown(e, i)}
		>
			{t.label}{#if t.marked}<span class="mark" role="img" aria-label="unsaved changes">*</span>{/if}
		</button>
	{/each}
</div>

<style>
	.tabs {
		display: flex;
		gap: var(--space-xs);
		overflow-x: auto;
		max-width: 100%;
		min-width: 0;
		border-bottom: 1px solid var(--border);
	}

	button {
		flex: none;
		min-height: 44px;
		padding: 0 var(--space-m);
		white-space: nowrap;
		font: inherit;
		background: transparent;
		color: var(--ink-dim);
		border: 0;
		border-bottom: 2px solid transparent;
		margin-bottom: -1px;
		cursor: pointer;
	}

	button[aria-selected='true'] {
		color: inherit;
		font-weight: var(--font-semibold);
		border-bottom-color: currentColor;
	}

	button:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: -2px;
	}

	.mark {
		margin-left: 2px;
		color: var(--red);
	}
</style>
