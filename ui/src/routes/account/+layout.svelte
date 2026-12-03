<script lang="ts">
	import type { Snippet } from 'svelte';
	import { page } from '$app/state';
	import LeftPane from '$lib/components/LeftPane.svelte';
	import SectionMenu from '$lib/components/SectionMenu.svelte';
	import { accountMenu } from '$lib/accountMenu';

	/**
	 * The Account section (IMM-2941): Connections, Tokens, Appearance (the old personal /settings page) and Activity,
	 * as a menu in the left pane with Back to Sessions. The open entry is the path.
	 */
	let { children }: { children: Snippet } = $props();

	const items = $derived(accountMenu(page.url.pathname));
</script>

<LeftPane level="section" label="Account"><SectionMenu title="Account" label="Account sections" {items} /></LeftPane>

{@render children()}
