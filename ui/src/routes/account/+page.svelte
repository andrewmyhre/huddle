<script lang="ts">
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import PersonalMcpServers from '$lib/components/PersonalMcpServers.svelte';
	import { parseMcpCallback } from '$lib/mcpCallback';
	import { getMe } from '$lib/api';
	import { copyText } from '$lib/clipboard';

	/**
	 * Account > Connections (IMM-2750, IMM-2941): the user's own MCP servers, where a personal sign-in ends
	 * (/account?mcp_result=...). Tokens, Appearance and Activity are the other entries of the section's menu
	 * (account/+layout.svelte).
	 */
	const callback = $derived(parseMcpCallback(page.url.searchParams));

	/**
	 * The signed-in user's id (IMM-3063): the one place a user can read their own id, which someone else needs to add
	 * them to an organization (Access tab) or a personal project (Participants). Copy writes it to the clipboard; if
	 * the browser refuses, the text is selected instead so Ctrl+C or a long press still works.
	 */
	let userId = $state('');
	let copyNote = $state('');
	let idEl: HTMLElement | undefined = $state();

	$effect(() => {
		let gone = false;
		getMe()
			.then((me) => {
				if (!gone && me) userId = me.id;
			})
			.catch(() => {});
		return () => (gone = true);
	});

	async function copyId() {
		const result = await copyText(userId);
		if (result === 'ok') {
			copyNote = 'Copied';
			return;
		}
		copyNote = 'Could not copy. The id is selected: copy it yourself.';
		if (idEl) {
			const range = document.createRange();
			range.selectNodeContents(idEl);
			const sel = window.getSelection();
			sel?.removeAllRanges();
			sel?.addRange(range);
		}
	}
</script>

<div class="stack">
	<header>
		<h1>Account</h1>
	</header>
	{#if userId}
		<p class="user-id">
			<span id="user-id-label">User id</span>
			<code bind:this={idEl} aria-labelledby="user-id-label">{userId}</code>
			<button type="button" onclick={copyId} aria-label="Copy user id">Copy</button>
			<span role="status">{copyNote}</span>
		</p>
	{/if}
	<PersonalMcpServers {callback} onCallbackHandled={() => goto('/account', { replaceState: true })} />
</div>

<style>
	.user-id {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		margin: 0;
	}

	.user-id code {
		overflow-wrap: anywhere;
	}

	.user-id button {
		min-height: var(--touch, 44px);
		padding: 0 0.75rem;
	}

	.stack {
		display: grid;
		gap: var(--space-l);
		min-width: 0;
	}
</style>
