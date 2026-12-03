<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import PersonalMcpServers from '$lib/components/PersonalMcpServers.svelte';
	import { parseMcpCallback } from '$lib/mcpCallback';

	/**
	 * Account > Connections (IMM-2750, IMM-2941): the user's own MCP servers, where a personal sign-in ends
	 * (/account?mcp_result=...). Tokens, Appearance and Activity are the other entries of the section's menu
	 * (account/+layout.svelte).
	 */
	const callback = $derived(parseMcpCallback(page.url.searchParams));
</script>

<div class="stack">
	<header>
		<h1>Account</h1>
	</header>
	<PersonalMcpServers {callback} onCallbackHandled={() => goto('/account', { replaceState: true })} />
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
		min-width: 0;
	}
</style>
