<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { listOrganizations, getMe, providerAccess, type Organization } from '$lib/api';

	/**
	 * /providers moved under the organization (IMM-2243): /orgs/{org}/providers.
	 * This stays as the way in from old links; the main menu no longer has a Providers entry (IMM-2601), the organization's Providers tab is its page. With one
	 * organization whose providers the caller may read it goes straight there;
	 * with several it offers the choice.
	 */

	type View =
		| { kind: 'loading' }
		| { kind: 'error' }
		| { kind: 'none' }
		| { kind: 'choose'; orgs: Organization[] };

	let view = $state<View>({ kind: 'loading' });

	const target = (o: Pick<Organization, 'slug'>) => `/orgs/${o.slug}/providers`;

	onMount(async () => {
		try {
			const [orgs, me] = await Promise.all([listOrganizations(), getMe().catch(() => null)]);
			const access = providerAccess(me);
			const mine = orgs.filter((o) => access.canRead(o.id));
			if (mine.length === 1) {
				await goto(target(mine[0]), { replaceState: true });
				return;
			}
			view = mine.length === 0 ? { kind: 'none' } : { kind: 'choose', orgs: mine };
		} catch {
			view = { kind: 'error' };
		}
	});
</script>

<div class="stack">
	<header>
		<h1>Model providers</h1>
		<p class="lede">Providers belong to an organization.</p>
	</header>
	{#if view.kind === 'loading'}
		<p role="status">Loading…</p>
	{:else if view.kind === 'error'}
		<p class="error" role="alert">Could not load your organizations. Please try again.</p>
	{:else if view.kind === 'none'}
		<p class="empty">You do not manage providers in any organization.</p>
	{:else}
		<ul class="orgs" aria-label="Organizations">
			{#each view.orgs as o (o.id)}
				<li><a href={target(o)}>{o.name}</a> <span class="slug">{o.slug}</span></li>
			{/each}
		</ul>
	{/if}
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
	}
	.lede,
	.empty,
	.slug {
		color: var(--ink-dim);
	}
	.lede {
		margin: var(--space-xs) 0 0;
	}
	.error {
		color: var(--red);
	}
	.orgs {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s);
	}
</style>
