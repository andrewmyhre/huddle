<script lang="ts">
	import AppShell from '$lib/components/AppShell.svelte';
	import BarTitle from '$lib/components/BarTitle.svelte';

	// The shell with a page that registers a phone-bar title (IMM-3065).
	let { title = true }: { title?: boolean } = $props();
</script>

<AppShell>
	<p>The page</p>
	{#if title}<BarTitle><h2 data-testid="host-title">A very long session name</h2></BarTitle>{/if}
</AppShell>
