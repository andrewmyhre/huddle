<script lang="ts">
	import StorageTable from '$lib/components/StorageTable.svelte';
	import { getSessionStorage, storageErrorText, type StorageClaim } from '$lib/api/storage';
	import { createApiClient } from '$lib/api';

	/**
	 * A compact, read-only storage panel for the session view (IMM-3153): the session's repositories claim and the
	 * project's files and sessions claims. It is closed at first and reads the cluster only when opened, and again
	 * each time it is reopened, so opening a session costs no cluster call.
	 */
	let { projectID, sessionID, organization }: { projectID: string; sessionID: string; organization: string } = $props();

	let claims = $state<StorageClaim[] | null>(null);
	let error = $state<string | null>(null);
	let loading = $state(false);

	async function load() {
		loading = true;
		error = null;
		try {
			claims = await getSessionStorage(createApiClient({ organization }), projectID, sessionID);
		} catch (e) {
			error = storageErrorText(e);
		} finally {
			loading = false;
		}
	}

	function ontoggle(e: Event) {
		if ((e.currentTarget as HTMLDetailsElement).open) void load();
	}
</script>

<details class="storage" data-testid="session-storage" {ontoggle}>
	<summary>Storage</summary>
	<div class="body" aria-busy={loading}>
		{#if error}
			<p class="error" role="alert">{error}</p>
			<button type="button" class="button" onclick={load}>Retry<span class="sr-only"> reading storage</span></button>
		{:else if claims === null}
			<p role="status">Reading storage…</p>
		{:else if claims.length === 0}
			<p class="empty">This session has no volumes yet.</p>
		{:else}
			<StorageTable {claims} caption="Storage used by this session" compact />
		{/if}
	</div>
</details>

<style>
	.storage {
		margin-top: var(--space-s, 0.5rem);
		min-width: 0;
	}

	summary {
		cursor: pointer;
		min-height: 44px;
		display: flex;
		align-items: center;
		font-weight: var(--font-semibold);
	}

	.body {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.empty {
		margin: 0;
		color: var(--ink-dim);
	}
</style>
