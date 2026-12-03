<script lang="ts">
	import { untrack } from 'svelte';
	import { page } from '$app/state';
	import { goto } from '$app/navigation';
	import {
		listOrganizations,
		getMe,
		getProject,
		listProjects,
		createApiClient,
		ApiError,
		problemText
	} from '$lib/api';
	import { activityUnder, isMultiOrg, resolvePath, projectPageHref, type Resolution } from '$lib/routing';
	import ActivityFullView from '$lib/components/ActivityFullView.svelte';

	/**
	 * Every path no other route claims: a session's Activity full view (IMM-2187) at
	 * `/{project}/activity/{session}[/agents/{agent}]` (the organization first when the instance has
	 * more than one, src/lib/routing.ts), and the old project page's URLs, which redirect to the Sessions
	 * page or the project's sessions list (IMM-2554, resolvePath).
	 */

	type View =
		| { kind: 'loading' }
		| { kind: 'error'; message: string }
		| { kind: 'resolved'; resolution: Resolution; multiOrg: boolean };

	let view = $state<View>({ kind: 'loading' });
	// Bumped per resolution, so a slow one cannot overwrite a newer path's.
	let run = 0;

	async function resolve(path: string) {
		const mine = ++run;
		// Another agent of the full view shown (its tree, its back link): switch
		// in place rather than resolving the project again, so the page keeps
		// what it has read and does not flash Loading.
		if (view.kind === 'resolved' && view.resolution.kind === 'activity') {
			const { project } = view.resolution;
			const target = activityUnder(
				path.split('/').filter((s) => s !== ''),
				project,
				view.multiOrg
			);
			if (target) {
				view = { ...view, resolution: { kind: 'activity', project, target } };
				return;
			}
		}
		view = { kind: 'loading' };
		try {
			const [me, organizations] = await Promise.all([getMe(), listOrganizations()]);
			if (!me) throw new ApiError(401);
			const multiOrg = isMultiOrg(me);
			const resolution = await resolvePath(
				path.split('/').filter((s) => s !== ''),
				{ multiOrg, organizations },
				{
					// The slug is resolved in the organization the path names, by
					// the header, so a caller in several organizations never gets 400.
					getProject: (ref, organization) => getProject(createApiClient({ organization }), ref),
					listProjects: () => listProjects()
				}
			);
			if (mine !== run) return;
			if (resolution.kind === 'redirect') {
				await goto(resolution.to, { replaceState: true });
				return;
			}
			view = { kind: 'resolved', resolution, multiOrg };
		} catch (e) {
			if (mine !== run) return;
			view = {
				kind: 'error',
				message:
					e instanceof ApiError && e.status === 401
						? 'Sign in to see this page.'
						: (e instanceof ApiError && problemText(e.problem)) || 'Could not load this page. Please try again.'
			};
		}
	}

	$effect(() => {
		const path = page.params.path ?? '';
		// Only the path re-runs this: resolve reads and writes view.
		untrack(() => resolve(path));
	});
</script>

{#if view.kind === 'loading'}
	<p role="status">Loading…</p>
{:else if view.kind === 'error'}
	<p class="error" role="alert">{view.message}</p>
{:else if view.resolution.kind === 'activity'}
	{@const r = view.resolution}
	{#key `${r.project.id}/${r.target.sessionID}`}
		<ActivityFullView project={r.project} multiOrg={view.multiOrg} target={r.target} />
	{/key}
{:else if view.resolution.kind === 'not-found'}
	<div class="stack">
		{#if view.resolution.candidates.length > 0}
			<h1>Which project?</h1>
			<p>More than one organization has a project with this name. Choose one:</p>
			<ul class="choices" aria-label="Matching projects">
				{#each view.resolution.candidates as p (p.id)}
					<li><a href={projectPageHref(p)}>{p.organization_slug} / {p.slug}</a></li>
				{/each}
			</ul>
		{:else}
			<h1>Not found</h1>
			<p>There is no page here, or you do not have access to it.</p>
			<p><a href="/projects">Go to projects</a></p>
		{/if}
	</div>
{/if}

<style>
	.stack {
		display: grid;
		/* A grid item is as wide as its content unless told it may shrink: a long name would widen the page. */
		grid-template-columns: minmax(0, 1fr);
		gap: var(--space-l);
	}

	.error {
		color: var(--red);
	}

	.choices {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs);
		max-width: 44rem;
	}

	/* Each choice is a 44px tap target. */
	.choices a {
		display: flex;
		align-items: center;
		min-height: 44px;
		padding: 0 var(--space-m);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-m);
		background: var(--surface);
		font-family: var(--font-mono);
		overflow-wrap: anywhere;
	}

	@media (max-width: 640px) {
		.stack {
			gap: var(--space-m);
		}
	}
</style>
