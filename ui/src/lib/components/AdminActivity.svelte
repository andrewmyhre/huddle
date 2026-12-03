<script lang="ts">
	import { onMount } from 'svelte';
	import { ApiError, listActivityCounts, type ActivityOrganizationCounts } from '$lib/api';
	import ActivityCounts from '$lib/components/ActivityCounts.svelte';

	/**
	 * Settings > Activity (IMM-2946, step G of IMM-2937): the global Admin's per-organization session counts, the
	 * section the old /sessions page showed under its list (IMM-2253), including organizations the Admin holds no
	 * role in. Counts only, never a session. Any time is the window, as the old page's default Updated filter was.
	 * An empty answer is ActivityCounts' own "no organizations yet" line. An Admin with no membership (the old "countsOnly" view) sees only this section too, since there is no list.
	 *
	 * Each organization links to the Sessions page filtered to it, in the Everyone scope (`scope=all`, IMM-2947): these are
	 * organizations whose sessions the Admin usually cannot see in the default Mine scope.
	 */
	type Phase = 'loading' | 'ready' | 'error' | 'forbidden';
	let phase = $state<Phase>('loading');
	let orgs = $state<ActivityOrganizationCounts[]>([]);

	async function load() {
		phase = 'loading';
		try {
			orgs = (await listActivityCounts(undefined, { updated_since: new Date(0).toISOString() })).organizations;
			phase = 'ready';
		} catch (e) {
			phase = e instanceof ApiError && e.status === 403 ? 'forbidden' : 'error';
		}
	}

	onMount(load);
</script>

<div class="stack">
	{#if phase === 'loading'}
		<p role="status">Loading activity…</p>
	{:else if phase === 'forbidden'}
		<p class="error" role="alert">You do not have access to the activity counts.</p>
	{:else if phase === 'error'}
		<p class="error" role="alert">Could not load the activity counts.</p>
		<div><button type="button" class="button" onclick={load}>Try again</button></div>
	{:else}
		<ActivityCounts organizations={orgs} since="any time" orgHref={(o) => `/?organization=${encodeURIComponent(o.slug)}&scope=all`} />
	{/if}
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-s);
		min-width: 0;
	}

	.error {
		color: var(--red);
	}

	.stack :global(.button) {
		min-height: 44px;
	}
</style>
