<script lang="ts">
	import { onMount, type Snippet } from 'svelte';
	import { themeStore } from '$lib/theme.svelte';
	import { paletteStore } from '$lib/palette.svelte';
	import AppShell from '$lib/components/AppShell.svelte';
	import '../app.css';
	import '$lib/palettes.css';

	let { children }: { children: Snippet } = $props();

	// The signed-in user's theme (IMM-2710): app.html's script applied the cached one before first paint; the server's
	// value replaces it here, on every page, so a change made on another device shows on the next load.
	onMount(() => {
		void themeStore.load();
		// The palette (IMM-2802): the same, for colours and type; the mode above is independent of it.
		void paletteStore.load();
	});
</script>

<AppShell>
	{@render children()}
</AppShell>
