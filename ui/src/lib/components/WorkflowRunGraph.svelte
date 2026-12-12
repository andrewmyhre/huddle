<script lang="ts">
	import { goto } from '$app/navigation';
	import { onDestroy, onMount, untrack } from 'svelte';
	import type { WorkflowRunDetail } from '$lib/api/workflowRuns';
	import { narrow } from '$lib/narrow.svelte';
	import { sessionHref } from '$lib/sessions';
	import { deriveRunGraph, stateLabel } from '$lib/workflowRunState';
	import FlowGraph, { type GraphRun } from './workflowEditor/FlowGraph.svelte';
	import RunStepMenu from './workflowEditor/RunStepMenu.svelte';
	import { ChildRuns } from './workflowEditor/childRuns.svelte';
	import { fromSnapshot } from './workflowEditor/fromSnapshot';
	import { UNTITLED, type StepNode } from './workflowEditor/flow';
	import { runGraph, type CardRun } from './workflowEditor/runGraph';

	/**
	 * A run's picture (IMM-3248, was IMM-3174): the run's own snapshot drawn on the new editor's graph (FlowGraph, run
	 * mode, read-only) through fromSnapshot, each card in its state in the run (runGraph.ts), with the editor's item
	 * strips, output nodes, taken routes and hover menus. Nothing here reads the live workflow: editing it never changes
	 * a run's picture. A for-each body is drawn from its selected item's child run, read and polled (ChildRuns, shared
	 * with the editor page) through `read`; without `read` the bodies show the snapshot's own. A step's hover menu has
	 * its output, its error and a link to its session; a gate is answered in the page's gate cards (WorkflowGateCard,
	 * which hold the Workflows: Run gating).
	 *
	 * A snapshot fromSnapshot can't represent (it gives `reasons`) is not drawn: a plain ordered list of its steps with
	 * their states and session links stands in, with why, so the page is never blank.
	 */
	let {
		run,
		runHref,
		read,
		pollMs = 3000
	}: {
		run: Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps'> & { id?: string; children?: WorkflowRunDetail['children'] };
		runHref?: (runID: string) => string;
		/** Reads a child run (a for-each item's) for its body; unset, none is read. */
		read?: (runID: string) => Promise<WorkflowRunDetail>;
		pollMs?: number;
	} = $props();

	const built = $derived(fromSnapshot(run.snapshot ?? { steps: [], links: [] }));
	const snapSteps = $derived(run.snapshot?.steps ?? []);
	const drawn = $derived(built.reasons.length === 0 && built.flow.rows.length > 0);
	const states = $derived(deriveRunGraph(run));

	// IMM-3229: each for-each's picked item, by selection key; unpicked shows runGraph's default.
	let picks: Record<string, number> = $state({});
	const kids = new ChildRuns((id) => (read ? read(id) : Promise.reject(new Error('No reader'))), untrack(() => pollMs));
	const shown = $derived(drawn ? runGraph(built.flow, (id) => built.ids.steps.get(id), { ...run, children: run.children ?? null }, { children: kids.children, selected: picks }) : null);
	$effect(() => {
		const follow = read ? (shown?.follow ?? []) : [];
		untrack(() => kids.watch(follow));
	});

	// The time now, ticking each second while the run is live, for the times so far.
	let now = $state(Date.now());
	const live = $derived(['pending', 'running', 'waiting'].includes(run.status));
	$effect(() => {
		if (!live) return;
		now = Date.now();
		const t = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(t);
	});
	onMount(() => narrow.watch());
	onDestroy(() => kids.reset());

	const graphRun = $derived<GraphRun | undefined>(
		shown ? { graph: shown, now, menu: stepMenu, runHref, childErrors: kids.errors, answerOf: (id) => built.ids.answers.get(id), onitem: (key, index) => (picks = { ...picks, [key]: index }) } : undefined
	);
	const noop = () => {};

	/** The steps in snapshot order with their state, for the list that stands in when the graph can't be drawn. */
	const ordered = $derived([...snapSteps].sort((a, b) => (a.position ?? 0) - (b.position ?? 0)));
	const sessionOf = (stepID: string) => [...(run.steps ?? [])].reverse().find((e) => e.step_id === stepID && e.session_id)?.session_id;
</script>

{#snippet stepMenu(step: StepNode, card: CardRun, close: () => void)}
	<RunStepMenu
		title={step.title || UNTITLED}
		{card}
		{now}
		onstream={(_e, sid) => {
			close();
			void goto(sessionHref(sid));
		}} />
{/snippet}

{#if states.running.length > 1}
	<p class="parallel" role="status" data-testid="run-parallel">{states.running.length} steps running in parallel: {states.running.map((id) => snapSteps.find((x) => x.id === id)?.name ?? 'a step').join(', ')}.</p>
{/if}
{#if drawn}
	<div class="viewport" data-testid="run-graph" role="group" aria-label="Graph of the run. The list of step executions below has the same information.">
		<FlowGraph
			flow={built.flow}
			readonly
			run={graphRun}
			phone={narrow.current}
			onchange={noop}
			ondelete={noop}
			onmove={noop}
			onadd={noop}
			onrowchange={noop}
			onforeach={noop}
			onremoveforeach={noop}
			ongiveoutcomes={noop}
			onthen={noop} />
	</div>
{:else}
	<!-- IMM-3248: the snapshot can't be drawn faithfully, so its steps are listed in order with their states. -->
	<div class="fallback" data-testid="run-steps-fallback">
		{#if built.reasons.length > 0}<p class="note" role="note">{built.reasons.join(' ')} Its steps are listed instead.</p>{/if}
		{#if ordered.length === 0}
			<p>This run's snapshot has no steps.</p>
		{:else}
			<ol aria-label="Steps of the run">
				{#each ordered as s, i (i)}
					{@const v = states.steps[s.id]}
					{@const sid = sessionOf(s.id)}
					<li data-step-state={v?.state}>
						<strong>{s.name || UNTITLED}</strong>
						<span class="state {v?.state}">{v ? stateLabel[v.state] : ''}</span>
						{#if sid}<a href={sessionHref(sid)}>Open session<span class="sr-only"> of {s.name}</span></a>{/if}
					</li>
				{/each}
			</ol>
		{/if}
	</div>
{/if}

<style>
	.parallel {
		margin: 0 0 var(--space-xs, 0.25rem);
		color: var(--ink-dim);
	}
	/* The graph scrolls inside its frame, as the editor's graph area does. */
	.viewport {
		position: relative;
		overflow: auto;
		max-height: 70vh;
		min-height: 200px;
		border: var(--edge-width) solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
	}
	.fallback {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}
	.fallback p {
		margin: 0;
	}
	.note {
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}
	ol {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
		min-width: 0;
		overflow-wrap: anywhere;
	}
	.state {
		color: var(--ink-dim);
	}
	.state.failed {
		color: var(--tone-red);
	}
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
