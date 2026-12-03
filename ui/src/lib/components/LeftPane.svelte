<script lang="ts">
	import type { Snippet } from 'svelte';
	import { leftPane, type LeftPaneLevel } from '$lib/leftPane.svelte';

	/**
	 * Fills the shell's left pane while it is mounted (IMM-2938):
	 *
	 *     <LeftPane label="Sessions"> ...the pane's content... </LeftPane>
	 *
	 * The component draws nothing where it sits; the shell draws `children` in the pane, above the footer. `level` is
	 * 'page' (the default) or 'section' (a layout's menu for every page under it): a page's wins over a section's
	 * wherever both exist, then the newest; when the winner unmounts the one under it returns. `label` names the pane
	 * for a screen reader. The snippet is drawn inside the shell, so it reaches the page's variables through its
	 * closure, not through Svelte context: a page's `getContext` (orgContext.ts, for one) is not visible in it.
	 */
	let { children, label = 'Navigation', level = 'page' }: { children: Snippet<[]>; label?: string; level?: LeftPaneLevel } = $props();

	$effect(() => leftPane.register(children, label, level));
</script>
