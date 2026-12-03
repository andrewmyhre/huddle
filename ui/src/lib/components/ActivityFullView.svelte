<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { ApiError, canStopSession, getMe, listActivity, type ActivitySession, type Me, type Project } from '$lib/api';
	import { createLivePoller } from '$lib/livePoller';
	import { CLOCK_MS } from '$lib/activity';
	import type { ActivitySelection } from '$lib/activityPanel';
	import { activityHref, organizationHref, projectPageHref, type ActivityTarget } from '$lib/routing';
	import ActivityPanel from './ActivityPanel.svelte';

	/**
	 * The full view of one Activity session, or one of its sub-agents
	 * (IMM-2187): the side panel's header, agent tree, stream and Stop on a
	 * page of its own at `/{project}/activity/{session}[/agents/{agent}]`, so
	 * the stream gets the window's height and the URL can be shared.
	 *
	 * The session's row (state, time in state, sub-agents) is the Activity
	 * listing's, asked for by session_id with every status so an ended
	 * session is found too. The listing needs the global read the Activity
	 * page needs, so this page answers to the same people; anyone else is
	 * told so. Picking an agent in the tree, or the link back to the
	 * session, goes to that agent's own URL; the path's router switches it in
	 * place, so the stream keeps what it read.
	 */
	let { project, multiOrg, target }: { project: Project; multiOrg: boolean; target: ActivityTarget } = $props();

	/** Every status, so the session is found whatever its state. */
	const ALL_STATUSES = ['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped'] as const;

	let me: Me | null = $state(null);
	let row: ActivitySession | null = $state(null);
	let error: string | null = $state(null);
	let missing = $state(false);
	let now = $state(Date.now());

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 401) return 'Sign in to view this session.';
			if (e.status === 403) return 'You do not have permission to view activity.';
		}
		return 'Could not load this session. Retrying.';
	}

	// The session is fixed for this view's life: the page keys it on the id.
	// svelte-ignore state_referenced_locally
	const sessionID = target.sessionID;
	// svelte-ignore state_referenced_locally
	const projectID = project.id;

	// This keeps polling after the session ends, on purpose: the row is how
	// the page notices a resume (a follow-up message sets it running again,
	// and the panel then starts reading the session again), as on the
	// Activity page. It reads on each listing signal (IMM-2649), not on a timer.
	const poller = createLivePoller(async ({ active, signal }) => {
		try {
			const list = await listActivity(
				undefined,
				{ status: [...ALL_STATUSES], project_id: projectID, session_id: sessionID, limit: 1 },
				{ signal }
			);
			if (!active()) return;
			const hit = list.find((s) => s.id === sessionID) ?? null;
			error = null;
			if (!hit) {
				// No such session in this project: polling again will not change that.
				missing = true;
				poller.stop();
				return;
			}
			row = hit;
		} catch (e) {
			if (!active()) return;
			error = describe(e);
			if (e instanceof ApiError && (e.status === 401 || e.status === 403)) {
				poller.stop();
				return;
			}
			throw e;
		} finally {
			if (active() || !poller.running()) now = Date.now();
		}
	});

	// Where the view starts on the page (under the app's menu bar on a
	// phone), so it ends at the window's bottom and only the stream scrolls.
	let box: HTMLElement | undefined = $state();
	let top = $state(0);
	function measure() {
		if (box) top = Math.round(box.getBoundingClientRect().top + window.scrollY);
	}

	// The time in a state keeps counting between reads (they follow the listing stream, IMM-2649).
	const clock = setInterval(() => (now = Date.now()), CLOCK_MS);
	onMount(() => {
		measure();
		window.addEventListener('resize', measure);
		poller.start();
		getMe()
			.then((m) => (me = m))
			.catch(() => {});
	});
	onDestroy(() => {
		clearInterval(clock);
		poller.stop();
		if (typeof window !== 'undefined') window.removeEventListener('resize', measure);
	});

	const hrefOf = (s: ActivitySelection) => activityHref(project, multiOrg, s);
	const select = (s: ActivitySelection) => goto(hrefOf(s));
</script>

<div class="fullview" bind:this={box} style:--top={top ? `${top}px` : undefined}>
	<nav class="crumb" aria-label="Breadcrumb">
		<a href="/sessions">Sessions</a>
		<span aria-hidden="true">/</span>
		{#if multiOrg}
			<a href={organizationHref({ slug: project.organization_slug })}>{project.organization_slug}</a>
			<span aria-hidden="true">/</span>
		{/if}
		<a href={projectPageHref(project)}>{project.name}</a>
	</nav>

	{#if row}
		{#if error}<p class="error" role="status">{error}</p>{/if}
		<div class="frame">
			<ActivityPanel
				{row}
				agentID={target.agentID}
				{multiOrg}
				{now}
				meID={me?.id}
				canStop={canStopSession(me, row.project.id, row.organization.id)}
				{hrefOf}
				onselect={select}
				onclose={() => goto('/sessions')}
			/>
		</div>
	{:else if missing}
		<h1>Not found</h1>
		<p>This project has no such session, or it no longer exists.</p>
		<p><a href="/sessions">Go to Sessions</a></p>
	{:else if error}
		<p class="error" role="alert">{error}</p>
	{:else}
		<p role="status">Loading...</p>
	{/if}
</div>

<style>
	/* The page fills the window from where it starts (--top, measured) to
	   the content padding at the bottom (app.css: 1.5rem, 1rem on a phone),
	   so the stream scrolls inside it rather than the page. */
	.fullview {
		display: flex;
		flex-direction: column;
		gap: var(--space-s);
		height: calc(100dvh - var(--top, 1.5rem) - 1.5rem);
		min-height: 20rem;
		min-width: 0;
	}

	.crumb {
		flex: none;
		overflow-wrap: anywhere;
		min-width: 0;
		color: var(--ink-dim);
		font-family: var(--font-mono);
		font-size: var(--text-s);
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs);
	}

	.frame {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}

	.error {
		color: var(--tone-red);
		margin: 0;
	}

	/* Phone: under the menu bar the window has too little height left, so
	   the view is the window's height less the content padding instead, and
	   the page scrolls the menu away to reach it (measured at 375 x 740: the
	   stream 273px fitted under the menu, about 440px this way). */
	@media (max-width: 640px) {
		.fullview {
			height: calc(100dvh - 2rem);
		}
	}
</style>
