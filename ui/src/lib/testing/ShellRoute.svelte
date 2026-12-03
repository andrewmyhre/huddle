<script lang="ts">
	import type { Component } from 'svelte';
	import AppShell from '$lib/components/AppShell.svelte';

	// A route's page inside the shell, for the test that renders every route there (IMM-2938).
	let { route }: { route: Component } = $props();
	const Route = $derived(route);
</script>

<AppShell>
	<Route />
</AppShell>
