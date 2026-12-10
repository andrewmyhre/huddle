<script lang="ts">
	import { workflowRunsRegistry } from '$lib/api/workflowRuns';

	/**
	 * The way up from a child run (IMM-3181): the runs and the page of runs, outermost first, ending at this run. The
	 * run read names only its parent and the top run, so the ones between are read through their parents (a tree is at
	 * most 5 deep). A top run shows no trail. A run that cannot be read (gone, or not permitted) is left out, and the
	 * trail stays whole where it can: this run's own name is plain text, the rest are links.
	 */
	let { projectID, run, back, runHref }: { projectID: string; run: { id: string; workflow_name: string; parent_run_id?: string }; back: string; runHref: (runID: string) => string } = $props();

	// Keyed on the parent's id alone: the page re-reads the run every few seconds, and a new object with the same
	// parent must not refetch the trail.
	const parentID = $derived(run.parent_run_id);
	let chain: { id: string; name: string }[] = $state([]);
	$effect(() => {
		const start = parentID;
		chain = [];
		if (!start) return;
		const reg = workflowRunsRegistry(projectID);
		let live = true;
		void (async () => {
			const up: { id: string; name: string }[] = [];
			let next: string | undefined = start;
			for (let n = 0; next && n < 6; n++) {
				// A repeated id would be a cycle (and a duplicate key below): stop there.
				if (up.some((u) => u.id === next)) break;
				try {
					const r = await reg.get(next);
					up.unshift({ id: r.id, name: r.workflow_name });
					next = r.parent_run_id;
				} catch {
					break;
				}
			}
			if (live) chain = up;
		})();
		return () => (live = false);
	});
</script>

{#if run.parent_run_id}
	<nav aria-label="Run ancestry" data-testid="run-breadcrumb">
		<ol>
			<li><a href={back}>Runs</a></li>
			{#each chain as c, i (c.id)}
				<li><a href={runHref(c.id)} data-testid={i === 0 ? 'breadcrumb-top' : undefined}>{c.name}</a></li>
			{/each}
			<li aria-current="page">{run.workflow_name}</li>
		</ol>
	</nav>
{/if}

<style>
	ol {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	li:not(:last-child)::after {
		content: '>';
		margin-left: var(--space-xs, 0.25rem);
		color: var(--ink-dim);
	}
	li {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
		overflow-wrap: anywhere;
	}
	a {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}
</style>
