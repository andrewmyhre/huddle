<script lang="ts">
	import type { Component, Snippet } from 'svelte';
	import { leftPane } from '$lib/leftPane.svelte';

	// A layout with the left pane's outlet beside it (IMM-2941): what a layout registers with `<LeftPane>` is drawn
	// here the way the shell draws it, without the shell's own services and routes. `layout` is the layout component,
	// `children` its page.
	let { layout, children }: { layout: Component<{ children: Snippet }>; children: Snippet } = $props();
	const Layout = $derived(layout);
	const entry = $derived(leftPane.current);
</script>

<aside aria-label={entry?.label ?? 'Sidebar'} data-testid="left-pane">{#if entry}{@render entry.content()}{/if}</aside>
<Layout {children} />
