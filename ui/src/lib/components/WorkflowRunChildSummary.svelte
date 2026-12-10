<script lang="ts">
	import { itemsProgress, type StepRunView } from '$lib/workflowRunState';

	/**
	 * What a run's graph card says about the runs behind a step (IMM-3181), in place of the answer line: a sub-workflow
	 * step's child run (its workflow, status and a link to its page), a for-each step's progress (the list of items is in
	 * the executions list under the graph), or a join's wait for its branches.
	 */
	let { run, runHref, name }: { run: StepRunView; runHref?: (runID: string) => string; name: string } = $props();
</script>

{#if run.child}
	<p class="prompt" data-testid="child-run" data-child-status={run.child.status} title={run.child.error || undefined}>
		{run.child.workflowName}: {run.child.status}{run.child.error ? `, ${run.child.error}` : ''}</p>
	{#if runHref}<a class="session nodrag nopan" href={runHref(run.child.id)}>Open run<span class="sr-only"> of {name}</span></a>{/if}
{:else if run.items}
	<p class="prompt" data-testid="item-progress">{itemsProgress(run.items)}{run.items.running > 0 ? `, ${run.items.running} running` : ''}</p>
{:else if run.waiting}
	<p class="prompt" data-testid="join-waiting">{run.waiting.open > 0 ? `Waiting for ${run.waiting.open} of ${run.waiting.total} branches.` : 'All branches are in.'}</p>
{/if}
