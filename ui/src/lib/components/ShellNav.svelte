<script lang="ts">
	import { page } from '$app/state';
	import type { Me } from '$lib/api';
	import { menuItems } from '$lib/menu';
	import { orgSelection } from '$lib/orgSelection.svelte';
	import { isMultiOrg } from '$lib/routing';
	import { MENU_ICONS } from '$lib/menuIcons';
	import { shell } from '$lib/shell.svelte';
	import { badgeText, invitationCount } from '$lib/invitations';
	import OrgSwitcher from './OrgSwitcher.svelte';

	/**
	 * The left pane's default content (IMM-2938): the organization switcher and a plain list of today's pages, so
	 * nothing is unreachable until the sessions list (step B) and the section menus (step D) register their own with
	 * `<LeftPane>`. The entries are menu.ts's, which the Go to palette lists too.
	 */
	let { me }: { me: Me | null } = $props();

	const items = $derived(menuItems(me, page.url.pathname, orgSelection.hasSelection).filter((i) => i.visible !== false));
	const sections = $derived.by(() => {
		const out: { name: string; items: typeof items }[] = [];
		if (items.some((i) => !i.group)) out.push({ name: '', items: items.filter((i) => !i.group) });
		for (const i of items) {
			if (!i.group) continue;
			let g = out.find((x) => x.name === i.group);
			if (!g) out.push((g = { name: i.group, items: [] }));
			g.items.push(i);
		}
		return out;
	});
	const uid = $props.id();
	const current = (i: { href: string; current?: boolean }) => i.current ?? page.url.pathname === i.href;
</script>

<nav class="shell-nav" aria-label="Main">
	<OrgSwitcher multiOrg={isMultiOrg(me)} />
	{#each sections as g, n (n)}
		{#if g.name}<div class="group" id="{uid}-group-{n}">{g.name}</div>{/if}
		<ul aria-labelledby={g.name ? `${uid}-group-${n}` : undefined}>
			{#each g.items as i (i.href)}
				{@const badge = i.label === 'Sessions' && i.href === '/' ? shell.invitations : 0}
				<li>
					<a href={i.href} aria-current={current(i) ? 'page' : undefined} aria-label={badge > 0 ? `${i.label}, ${invitationCount(badge)}` : undefined}>
						<svg class="glyph" viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
							{#if MENU_ICONS[i.label]}{@html MENU_ICONS[i.label]}{:else}<text x="12" y="17" text-anchor="middle" font-size="14" fill="currentColor" stroke="none">{i.label.charAt(0)}</text>{/if}
						</svg>
						<span class="label">{i.label}</span>
						{#if badge > 0}<span class="badge" data-testid="invitations-badge" aria-hidden="true">{badgeText(badge)}</span>{/if}
					</a>
				</li>
			{/each}
		</ul>
	{/each}
</nav>

<style>
	.shell-nav {
		padding: 0.75rem;
	}

	ul {
		list-style: none;
		margin: 0;
		padding: 0;
	}

	a {
		position: relative;
		display: flex;
		align-items: center;
		gap: 0.6rem;
		min-height: var(--touch, 44px);
		padding: 0.35rem 0.5rem;
		border-radius: var(--radius-xs);
		text-decoration: none;
		color: inherit;
	}

	a:hover {
		background: var(--hover);
	}

	a[aria-current='page'] {
		font-weight: 600;
		background: var(--selected);
		/* The tint alone is about 1.3:1: an inset bar in the text colour marks the entry too. */
		box-shadow: inset 3px 0 0 currentColor;
	}

	@media (forced-colors: active) {
		a[aria-current='page'] {
			outline: 2px solid Highlight;
			outline-offset: -2px;
		}
	}

	.glyph {
		flex: none;
	}

	/* The count of open invitations on the Sessions entry (IMM-2609): drawn only; the link's name carries the count. */
	.badge {
		margin-left: auto;
		min-width: 1.1rem;
		height: 1.1rem;
		padding: 0 0.25rem;
		box-sizing: border-box;
		border-radius: 999px;
		background: var(--red-solid);
		color: var(--text-on-red);
		font-size: 0.7rem;
		font-weight: 700;
		line-height: 1.1rem;
		text-align: center;
	}

	.group {
		margin-top: var(--space-m);
		padding: 0 0.5rem;
		font-size: 0.75rem;
		color: var(--ink-dim);
		text-transform: uppercase;
		letter-spacing: 0.05em;
	}
</style>
