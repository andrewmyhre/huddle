<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import { workflowRunErrorText, workflowRunsRegistry, type WorkflowRun } from '$lib/api/workflowRuns';
	import { projectWorkflowsHref } from '$lib/routing';

	/**
	 * A project's workflow runs (IMM-3036), newest first, a page at a time (`next_before` is the cursor of the next
	 * page), narrowed by status. A status change starts again from the newest.
	 */
	let { projectID, project, reload = 0 }: { projectID: string; project: { slug: string; organization_slug?: string }; reload?: number } = $props();

	const STATUSES = ['pending', 'running', 'waiting', 'finished', 'failed', 'cancelled'] as const;
	let status: '' | (typeof STATUSES)[number] = $state('');
	let runs: WorkflowRun[] = $state([]);
	let next: string | undefined = $state();
	let loading = $state(true);
	let more = $state(false);
	let error: string | null = $state(null);
	let token = 0;

	async function load(append: boolean) {
		const mine = ++token;
		error = null;
		if (append) more = true;
		else loading = true;
		try {
			const p = await workflowRunsRegistry(projectID).page({ ...(status ? { status } : {}), ...(append && next ? { before: next } : {}) });
			if (mine !== token) return;
			runs = append ? [...runs, ...p.runs] : p.runs;
			next = p.nextBefore;
		} catch (e) {
			if (mine !== token) return;
			error = workflowRunErrorText(e, 'see');
		} finally {
			if (mine === token) {
				loading = false;
				more = false;
			}
		}
	}

	onMount(() => void load(false));
	// A run started elsewhere on the page asks for a fresh list.
	let seen = untrack(() => reload);
	$effect(() => {
		if (reload !== seen) {
			seen = reload;
			void load(false);
		}
	});

	const when = (t?: string) => (t ? new Date(t).toLocaleString() : '');
</script>

<section class="runs" aria-labelledby="workflow-runs-heading" data-slot="workflow-runs">
	<h2 id="workflow-runs-heading">Runs</h2>
	<label class="field">Status
		<select value={status} onchange={(e) => ((status = e.currentTarget.value as typeof status), void load(false))}>
			<option value="">All</option>
			{#each STATUSES as s (s)}<option value={s}>{s}</option>{/each}
		</select>
	</label>
	{#if error}<p class="error" role="alert">{error}</p>{/if}
	{#if loading}
		<p role="status">Loading runs…</p>
	{:else if runs.length === 0 && !error}
		<p>{status ? `No ${status} runs.` : 'No runs yet.'}</p>
	{:else}
		<ul aria-label="Workflow runs">
			{#each runs as r (r.id)}
				<li>
					<a href={projectWorkflowsHref(project, { run: r.id })}>
						<span class="name">{r.workflow_name}</span>
						<span class="status" data-status={r.status}>{r.status === 'waiting' ? 'waiting for approval' : r.status}</span>
						<span class="meta">Started by {r.started_by} on {when(r.created_at)}{r.finished_at ? `, ended ${when(r.finished_at)}` : ''}</span>
					</a>
				</li>
			{/each}
		</ul>
		{#if next}
			<button type="button" class="button" onclick={() => void load(true)} disabled={more}>{more ? 'Loading…' : 'Older runs'}</button>
		{/if}
	{/if}
</section>

<style>
	.runs {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	h2,
	p {
		margin: 0;
	}
	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	.field select,
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	li a {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-height: 44px;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
		color: inherit;
		text-decoration: none;
		overflow-wrap: anywhere;
	}
	.name {
		font-weight: var(--font-semibold);
	}
	.meta {
		color: var(--ink-dim);
	}
	.status[data-status='failed'] {
		color: var(--tone-red);
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
</style>
