<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { canCreateSession, canStopSession, createApiClient, dismissSession, getMe, listSessionPage, resumeSession, ApiError, type Session, type Me, type Project } from '$lib/api';
	import { statusLabel } from '$lib/components/sessions/sessionState';
	import { resumeFailureText } from '$lib/sessionsController.svelte';
	import { isDismissable, isListedStatus, openProjectSession } from '$lib/projectSessions';
	import { failureReason, inFailedWindow, lastTurnFailedSuffix, newSessionHref } from '$lib/sessions';
	import DismissAllConfirm from '$lib/components/DismissAllConfirm.svelte';
	import { dismissFailureText } from '$lib/sessionsController.svelte';
	import { groupByRun, runHeading, runHref } from '$lib/workflowSessionGroups';

	/**
	 * A project's sessions, active and closed (IMM-2553), newest first: the Sessions tab of the project's page
	 * (IMM-2779). Opening one goes to the Sessions page. It loads only when the tab is shown, so a reader who may not
	 * see sessions still has the Files tab.
	 */
	let { project }: { project: Project } = $props();
	const projectID = $derived(project.id);

	let me: Me | null = $state(null);
	let rows: Session[] = $state([]);
	let cursor: string | undefined = $state();
	let loading = $state(true);
	let more = $state(false);
	let error: string | null = $state(null);
	let opening: string | null = $state(null);
	let openErrors: Record<string, string> = $state({});

	function failure(e: unknown): string {
		if (e instanceof ApiError && e.status === 404) return 'No such project, or you cannot see it.';
		if (e instanceof ApiError && e.status === 403) return 'You do not have permission to view this project.';
		return 'Could not load the sessions. Please try again.';
	}

	onMount(async () => {
		try {
			const [first, who] = await Promise.all([
				listSessionPage(undefined, projectID),
				// A failed /me leaves the rows enabled: the API decides, and says 403 on the row.
				getMe().catch(() => null)
			]);
			me = who;
			rows = first.sessions;
			cursor = first.next_cursor;
		} catch (e) {
			error = failure(e);
		} finally {
			loading = false;
		}
	});

	async function loadMore() {
		if (!cursor) return;
		more = true;
		try {
			const next = await listSessionPage(undefined, projectID, { cursor });
			rows = [...rows, ...next.sessions];
			cursor = next.next_cursor;
		} catch (e) {
			error = failure(e);
		} finally {
			more = false;
		}
	}

	async function open(c: Session) {
		opening = c.id;
		openErrors = Object.fromEntries(Object.entries(openErrors).filter(([id]) => id !== c.id));
		try {
			await openProjectSession(c, {
				// The one resume path of the Sessions page's History list (IMM-2552).
				resume: () => resumeSession(createApiClient({ organization: project.organization_slug }), projectID, c.id),
				goto: (href) => goto(href)
			});
		} catch (e) {
			// A 409 (failed, single-reply) says why on its row; the page stays.
			openErrors = { ...openErrors, [c.id]: resumeFailureText(e) };
		} finally {
			opening = null;
		}
	}

	// Dismiss (IMM-2618) moves a failed or interrupted session to Closed, stored on the server as the dashboard's is.
	// It needs what Stop needs; unknown /me leaves it offered and the API decides.
	let dismissing: string[] = $state([]);
	let dismissErrors: Record<string, string> = $state({});
	const mayDismiss = $derived.by(() => {
		const p: Project = project;
		return me === null || canStopSession(me, p.id, p.organization_id);
	});
	async function dismiss(c: Session): Promise<boolean> {
		if (dismissing.includes(c.id)) return false;
		dismissing = [...dismissing, c.id];
		dismissErrors = Object.fromEntries(Object.entries(dismissErrors).filter(([id]) => id !== c.id));
		try {
			await dismissSession(createApiClient({ organization: project.organization_slug }), projectID, c.id);
			rows = rows.map((r) => (r.id === c.id ? { ...r, dismissed: true } : r));
			return true;
		} catch (e) {
			dismissErrors = { ...dismissErrors, [c.id]: dismissFailureText(e) };
			return false;
		} finally {
			dismissing = dismissing.filter((id) => id !== c.id);
		}
	}

	// Resuming a closed session needs AgentMessages: Create, which a reader of the project may lack (IMM-2554, the
	// #300 review): those rows are disabled rather than failing with a 403 on click. Unknown (/me failed): enabled.
	const mayResume = $derived.by(() => {
		const p: Project = project;
		return me === null || canCreateSession(me, p.id, p.organization_id);
	});
	// A failed or interrupted session opens whoever may resume (it opens read-only or resumes with a message, IMM-2618);
	// only a stopped one is resumed by opening it.
	const canOpen = (c: Session) => c.status !== 'stopped' || mayResume;
	// Failed and interrupted sessions stay Active until a person dismisses them to History, or 24 hours after they
	// ended (IMM-2647): an older one is in Closed. The page lists every status, so the window is a split here and not
	// a server bound as it is for the Sessions list; nothing is hidden.
	const listed = (c: Session) => isListedStatus(c.status) && !(isDismissable(c.status) && c.dismissed === true) && inFailedWindow(c);
	const stateText = (c: Session) => {
		if (c.status === 'failed') {
			// The server's end_reason says it outright (IMM-2619); the first error is the fallback.
			const why = c.summary?.end_reason === ('out_of_memory' as string) ? 'out of memory' : failureReason(c.summary?.errors?.[0]);
			return why ? `Failed: ${why}` : 'Failed';
		}
		if (c.starting === true) return 'Starting';
		// IMM-2867: an idle session whose last turn failed says so, in the words the Sessions list uses.
		return statusLabel(c.status) + lastTurnFailedSuffix(c);
	};

	const label = (c: Session) => (c.title.trim() !== '' ? c.title : 'Untitled session');
	const active = $derived(rows.filter(listed));
	const closed = $derived(rows.filter((c) => !listed(c)));

	// Dismiss all (IMM-2647): the Active failed and interrupted rows, through the same route as one Dismiss. The
	// permission is the project's, so a caller who may dismiss one may dismiss them all.
	const dismissable = $derived(active.filter((c) => isDismissable(c.status)));
	let dismissingAll = $state(false);
	let allFailed = $state(0);
	async function dismissAll(held: readonly Session[]): Promise<number> {
		dismissingAll = true;
		try {
			const done = await Promise.all(held.map((c) => dismiss(c)));
			allFailed = done.filter((ok) => !ok).length;
			return allFailed;
		} finally {
			dismissingAll = false;
		}
	}
</script>

{#snippet sessionRow(c: Session, group: string)}
	<li>
		<button type="button" class="row" disabled={opening !== null || !canOpen(c)} onclick={() => open(c)}>
			<span class="title">{label(c)}</span>
			<span class="meta">
				{#if c.workflow_run?.step_workflow_name}<span data-testid="row-child-workflow">{c.workflow_run.step_workflow_name}: {c.workflow_run.step_name} · </span>{/if}{opening === c.id ? 'Opening…' : stateText(c)} · {new Date(c.updated_at).toLocaleString()}{c.status === 'failed' ? ' · read only' : !canOpen(c) ? ' · you cannot resume sessions here' : ''}
			</span>
		</button>
		{#if group === 'Active' && isDismissable(c.status) && mayDismiss}
			<button type="button" class="button dismiss" disabled={dismissing.includes(c.id)} aria-label="Dismiss {label(c)}" title="Move to Closed" onclick={() => dismiss(c)}>
				{dismissing.includes(c.id) ? 'Dismissing…' : 'Dismiss'}
			</button>
		{/if}
		{#if dismissErrors[c.id]}<p class="error" role="alert">{dismissErrors[c.id]}</p>{/if}
		{#if openErrors[c.id]}<p class="error" role="alert">{openErrors[c.id]}</p>{/if}
	</li>
{/snippet}

<div class="stack">
	{#if !loading && !error && mayResume}
		<!-- IMM-2795: starts a session here: the form opens with this project preselected. -->
		<a class="button new" href={newSessionHref(projectID)}>New session</a>
	{/if}
	{#if loading}
		<p role="status">Loading sessions…</p>
	{:else if error}
		<p class="error" role="alert">{error}</p>
	{:else if rows.length === 0}
		<p class="empty">This project has no sessions yet.</p>
	{:else}
		{#each [{ name: 'Active', list: active }, { name: 'Closed', list: closed }] as g (g.name)}
			<section aria-label="{g.name} sessions">
				<h2>{g.name}</h2>
				{#if g.name === 'Active' && mayDismiss && dismissable.length >= 2}
					<DismissAllConfirm rows={dismissable} busy={dismissingAll} ondismiss={dismissAll} />
				{/if}
				{#if g.name === 'Active' && allFailed > 0}<p class="error" role="alert">{allFailed} could not be dismissed</p>{/if}
				{#if g.list.length === 0}
					<p class="empty">None.</p>
				{:else}
					<ul class="rows">
						{#each groupByRun(g.list) as e (e.kind === 'run' ? `run-${e.run.run_id}` : e.row.id)}
							{#if e.kind === 'run'}
								<li class="run" data-run={e.run.run_id}>
									<a class="runhead" data-testid="run-heading" href={runHref(e.run, project)} title="Open the run">{runHeading(e.run)}</a>
									<ul class="steps" aria-label="Steps of {e.run.workflow_name}">
										{#each e.rows as c (c.id)}
											{@render sessionRow(c, g.name)}
										{/each}
									</ul>
								</li>
							{:else}
								{@render sessionRow(e.row, g.name)}
							{/if}
						{/each}
					</ul>
				{/if}
			</section>
		{/each}
		{#if cursor}
			<button type="button" class="button" onclick={loadMore} disabled={more}>{more ? 'Loading…' : 'Load more'}</button>
		{/if}
	{/if}
</div>

<style>
	.stack {
		display: grid;
		gap: var(--space-l);
	}
	.empty {
		color: var(--ink-dim);
	}
	.error {
		color: var(--red);
	}
	.rows {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
		max-width: 44rem;
	}
	.row {
		display: grid;
		gap: 2px;
		width: 100%;
		min-height: 44px;
		text-align: left;
		font: inherit;
		color: inherit;
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-m);
		background: var(--surface);
		cursor: pointer;
	}
	.new {
		justify-self: start;
	}
	/* A workflow run's line and its step sessions beneath it (IMM-3173). */
	.runhead {
		font-weight: var(--font-semibold);
		color: var(--ink);
		overflow-wrap: anywhere;
	}
	.run {
		display: grid;
		gap: var(--space-xs);
	}
	.steps {
		list-style: none;
		display: grid;
		gap: var(--space-xs);
		margin: 0 0 0 var(--space-l);
		padding: 0;
	}

	.dismiss {
		font: inherit;
		min-height: 44px;
		padding: var(--space-xs) var(--space-m);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-m);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
	.dismiss[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}
	.title {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}
	.meta {
		font-size: var(--text-s);
		color: var(--ink-dim);
	}
</style>
