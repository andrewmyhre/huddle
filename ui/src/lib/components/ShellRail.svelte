<script lang="ts">
	import { page } from '$app/state';
	import type { Me } from '$lib/api';
	import { shell } from '$lib/shell.svelte';
	import { MENU_ICONS } from '$lib/menuIcons';
	import { badgeText, invitationCount } from '$lib/invitations';

	/**
	 * The collapsed left pane (IMM-2938): a rail about 52px wide with a glyph each for Sessions, Settings and Account,
	 * and a chevron that opens the pane again (dragging the divider out does the same). Go to stays on Ctrl/Cmd-K.
	 */
	let { me, settingsHref }: { me: Me | null; settingsHref: string } = $props();

	const path = $derived(page.url.pathname);
	// Signed out there is no account or settings to open.
	const entries = $derived([
		{ label: 'Sessions', href: '/', current: path === '/' },
		{ label: 'Settings', href: settingsHref, current: path.startsWith('/settings') },
		{ label: 'Account', href: '/account', current: path.startsWith('/account') }
	].filter((e) => me !== null || e.label === 'Sessions'));
</script>

<nav class="rail" aria-label="Main (collapsed)" data-testid="shell-rail">
	<ul>
		{#each entries as e (e.label)}
			{@const badge = e.label === 'Sessions' ? shell.invitations : 0}
			<li>
				<a href={e.href} aria-label={badge > 0 ? `${e.label}, ${invitationCount(badge)}` : e.label} title={e.label} aria-current={e.current ? 'page' : undefined}>
					<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">{@html MENU_ICONS[e.label]}</svg>
					{#if badge > 0}<span class="badge" data-testid="invitations-badge" aria-hidden="true">{badgeText(badge)}</span>{/if}
				</a>
			</li>
		{/each}
	</ul>
	<button type="button" class="expand" aria-label="Expand the sidebar" title="Expand the sidebar" data-testid="shell-expand" onclick={() => shell.expand()}>
		<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M9 6l6 6-6 6" /></svg>
	</button>
</nav>

<style>
	.rail {
		display: flex;
		flex-direction: column;
		align-items: center;
		justify-content: space-between;
		height: 100%;
		padding: 0.5rem 0;
	}

	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 0.25rem;
	}

	a {
		position: relative;
	}

	.badge {
		position: absolute;
		top: 2px;
		right: 2px;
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
		pointer-events: none;
	}

	a,
	.expand {
		display: flex;
		align-items: center;
		justify-content: center;
		width: var(--touch, 44px);
		height: var(--touch, 44px);
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	a:hover,
	.expand:hover {
		background: var(--hover);
	}

	a[aria-current='page'] {
		background: var(--selected);
		box-shadow: inset 3px 0 0 currentColor;
	}

	@media (forced-colors: active) {
		a[aria-current='page'] {
			outline: 2px solid Highlight;
			outline-offset: -2px;
		}
	}
</style>
