<script lang="ts">
	import { PROJECT_TABS, type ProjectPage } from '$lib/routing';

	/**
	 * The tab bar of an open session (IMM-2412, IMM-2550): plain links, the current one marked
	 * `aria-current="page"`, so Back works and each tab has its own URL (`hrefOf`, the Sessions
	 * page's `/?session=<id>&tab=files`, IMM-2557). Links rather than a role=tablist because each
	 * tab is a URL of its own (a tablist would owe arrow-key and tabpanel wiring for panels that
	 * are not all in the document). The tabs come from PROJECT_TABS.
	 */
	let {
		current,
		tabs,
		hrefOf,
		counts = {},
		glyphs = false
	}: {
		/** The tab to mark current; none on the dashboard, where the session is on no tab. */
		current?: ProjectPage;
		/** Which tabs to show; all of them by default. */
		tabs?: readonly ProjectPage[];
		/** Where each tab links; the Sessions page switches tabs in place, and its links keep the page's scroll position. */
		hrefOf: (tab: ProjectPage) => string;
		/** A number to show on a tab (the people in the session on Participants, IMM-2607); none until it is known. */
		counts?: Partial<Record<ProjectPage, number>>;
		/** A glyph for each tab in place of its label (a phone, IMM-2667). The label stays as the accessible name and the tooltip. */
		glyphs?: boolean;
	} = $props();
	const shown = $derived(PROJECT_TABS.filter((t) => !tabs || tabs.includes(t.id)));
</script>

<nav class="tabs" class:many={shown.length > 2} class:glyphs aria-label="Project">
	{#each shown as t (t.id)}
		{@const n = counts[t.id]}
		<a
			href={hrefOf(t.id)}
			title={t.label}
			data-sveltekit-noscroll=""
			aria-current={t.id === current ? 'page' : undefined}
			class:current={t.id === current}>
			<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" focusable="false"><path d={t.icon} /></svg>
			<span class:visually-hidden={glyphs}>{t.label}</span>
			{#if n !== undefined}<span class="count" data-testid="tab-count-{t.id}"><span class="visually-hidden">{", "}</span>{n}</span>{/if}
		</a>
	{/each}
</nav>

<style>
	.tabs {
		display: flex;
		gap: var(--space-xs, 0.25rem);
		border-bottom: 1px solid var(--border);
	}

	svg {
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	a {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
		padding: 0 var(--space-m, 1rem);
		border-bottom: 3px solid transparent;
		color: var(--ink-dim);
		text-decoration: none;
	}

	/* A label stays on one line and is cut with an ellipsis rather than wrapping: a wrapped label would make the bar taller
	   than the 44px the sticky rows below it are placed from (IMM-2646). */
	a > span:not(.count) {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	/* The number on a tab: a small pill after the label, never wider than it needs. */
	.count {
		flex: none;
		min-width: 1.4em;
		padding: 0 0.35em;
		border-radius: 999px;
		background: var(--surface);
		color: inherit;
		font-size: 0.8em;
		line-height: 1.5;
		text-align: center;
	}

	a.current {
		color: inherit;
		border-bottom-color: currentColor;
		font-weight: 600;
	}

	/* A phone: the bar scrolls inside itself if a third tab (Files) ever overflows it, never the page. */
	@media (max-width: 640px) {
		.tabs {
			overflow-x: auto;
			/* No classic scrollbar: its height would make the page bar taller than the 44px the sticky rows assume (IMM-2646). */
			scrollbar-width: none;
		}

		.tabs::-webkit-scrollbar {
			display: none;
		}

		a {
			flex: 1 1 0;
			min-width: 0;
			justify-content: center;
			padding: 0 var(--space-s, 0.5rem);
		}
	}

	/* Three tabs (IMM-2607) on a phone, in the page's top bar between the toggle and the avatar: the icons go and each
	   tab takes the room its words need, so Chat, Files and "Participants, 3" fit 390px without the bar scrolling. */
	@media (max-width: 640px) {
		.many a {
			flex: 1 1 auto;
		}

		.many a svg {
			display: none;
		}
	}

	/* The narrowest phones: with the arrow beside them, the tabs drop their icons and keep their words, so 320px fits
	   three tabs without the bar scrolling (IMM-2491; measured, History needs 79px with its icon and gets 75). */
	@media (max-width: 360px) {
		a svg {
			display: none;
		}
	}

	/* Glyphs only (IMM-2667): each tab is a 44px square, so three of them and the avatar fit beside a title on a phone. */
	.glyphs a {
		flex: none;
		min-width: var(--touch, 44px);
		justify-content: center;
		padding: 0 var(--space-xs, 0.25rem);
	}

	.glyphs a svg {
		display: block;
	}

	/* Forced colors turn the transparent bottom border into a system colour on every tab, at every width (IMM-2668): only
	   the current one is marked. */
	@media (forced-colors: active) {
		a {
			border-bottom-style: none;
		}

		a.current {
			border-bottom-style: solid;
			border-bottom-color: Highlight;
		}
	}
</style>
