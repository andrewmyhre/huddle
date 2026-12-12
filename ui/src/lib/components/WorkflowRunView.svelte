<script lang="ts">
	import { untrack } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ApiError } from '$lib/api';
	import { workflowRunErrorText, workflowRunsRegistry, type WorkflowRunDetail, type WorkflowRunStep } from '$lib/api/workflowRuns';
	import { sessionHref } from '$lib/sessions';
	import { deriveRunGraph } from '$lib/workflowRunState';
	import WorkflowRunGraph from './WorkflowRunGraph.svelte';
	import WorkflowGateCard from './WorkflowGateCard.svelte';
	import WorkflowRunBreadcrumb from './WorkflowRunBreadcrumb.svelte';
	import WorkflowRunItems from './WorkflowRunItems.svelte';
	import RunModeChip from './RunModeChip.svelte';

	/**
	 * One run (IMM-3036): its status, the inputs it was given, and each step execution in the order it ran, with
	 * the answer chosen, the structured output (collapsed JSON) and a link to the step's own session. While the run
	 * is pending or running the view re-reads it every few seconds, stops once it is final and stops on destroy.
	 * The run's graph (IMM-3174, on the new editor's graph by IMM-3248) is drawn from its snapshot with each step's
	 * state and the path taken; the executions list stays below it. Cancel (confirmed) is for someone who may run workflows.
	 */
	let {
		projectID,
		runID,
		back,
		canRun = false,
		pollMs = 3000,
		runHref
	}: { projectID: string; runID: string; back: string; canRun?: boolean; pollMs?: number; runHref?: (runID: string) => string } = $props();

	const reg = $derived(workflowRunsRegistry(projectID));
	let run: WorkflowRunDetail | null = $state(null);
	let missing = $state(false);
	let error: string | null = $state(null);
	let confirming = $state(false);
	let busy = $state(false);
	let cancelError: string | null = $state(null);
	let gateError: string | null = $state(null);
	let gateBusy = $state(false);

	// A response is applied only if it is the newest request's: a slow older answer never overwrites a newer
	// one (a final state above all), and a change of runID starts a newer request, so an answer for the previous
	// run is dropped too. A tick is skipped while a read is pending.
	let seq = 0;
	let inFlight = false;
	async function refresh() {
		const mine = ++seq;
		const id = runID;
		inFlight = true;
		try {
			const r = await reg.get(id);
			if (mine !== seq) return;
			run = r;
			error = null;
		} catch (e) {
			if (mine !== seq) return;
			if (e instanceof ApiError && e.status === 404) missing = true;
			else error = workflowRunErrorText(e, 'see');
		} finally {
			if (mine === seq) inFlight = false;
		}
	}
	// Mount, and again for another run: start clean, so the old run's body never shows under the new id.
	$effect(() => {
		runID;
		run = null;
		missing = false;
		error = null;
		confirming = false;
		untrack(() => void refresh());
	});

	const live = $derived(['pending', 'running', 'waiting'].includes((run as WorkflowRunDetail | null)?.status ?? ''));
	/** Gates waiting in the runs under this one, read from each waiting child's own run read (IMM-3179). */
	let childGates: { run: WorkflowRunDetail; gate: WorkflowRunStep }[] = $state([]);
	let unread: { id: string; name: string }[] = $state([]);
	async function loadChildGates(top: WorkflowRunDetail) {
		const found: { run: WorkflowRunDetail; gate: WorkflowRunStep }[] = [];
		const missed: { id: string; name: string }[] = [];
		let todo = (top.children ?? []).filter((c) => c.status === 'waiting').map((c) => ({ id: c.id, name: c.workflow_name }));
		for (let n = 0; todo.length > 0 && n < 30; n++) {
			const c = todo.shift() as { id: string; name: string };
			try {
				const r = await reg.get(c.id);
				for (const g of r.steps ?? []) if (g.status === 'waiting') found.push({ run: r, gate: g });
				todo.push(...(r.children ?? []).filter((x) => x.status === 'waiting').map((x) => ({ id: x.id, name: x.workflow_name })));
			} catch {
				missed.push(c);
			}
		}
		if (top.id === runID) {
			childGates = found;
			unread = missed;
		}
	}
	$effect(() => {
		const r = run as WorkflowRunDetail | null;
		if (r && r.waiting_gates > (r.steps ?? []).filter((s) => s.status === 'waiting').length) untrack(() => void loadChildGates(r));
		else {
			childGates = [];
			unread = [];
		}
	});
	const runLink = (id: string) => `${back}${back.includes('?') ? '&' : '?'}run=${id}`;
	/** The approval gates waiting for an answer (IMM-3179). */
	const gates = $derived(((run as WorkflowRunDetail | null)?.steps ?? []).filter((s) => s.status === 'waiting'));

	async function answer(executionID: string, answerID: string, comment: string, output: Record<string, unknown>, inRun = runID) {
		gateBusy = true;
		gateError = null;
		// Newer than any poll in flight, so a slow older read never hides the answer.
		seq++;
		inFlight = false;
		try {
			const updated = await reg.answerGate(inRun, executionID, { answer_id: answerID, ...(comment ? { comment } : {}), output });
			if (inRun === runID) run = updated;
			else await refresh();
		} catch (e) {
			gateError = workflowRunErrorText(e, 'answer');
			if (e instanceof ApiError && e.status === 409) await refresh();
		} finally {
			gateBusy = false;
		}
	}
	$effect(() => {
		if (!live) return;
		const t = setInterval(() => {
			if (!inFlight) void refresh();
		}, pollMs);
		return () => clearInterval(t);
	});

	async function cancel() {
		busy = true;
		cancelError = null;
		// Newer than any poll in flight, so a slow older read never overwrites the cancelled run.
		seq++;
		inFlight = false;
		try {
			run = await reg.cancel(runID);
			confirming = false;
		} catch (e) {
			cancelError = workflowRunErrorText(e, 'cancel');
			if (e instanceof ApiError && e.status === 409) await refresh();
		} finally {
			busy = false;
		}
	}

	const graph = $derived(run ? deriveRunGraph(run as WorkflowRunDetail) : null);
	// The latest execution of each step: the one whose child runs the view shows.
	const latest = $derived(new Set([...new Map((((run as WorkflowRunDetail | null)?.steps ?? []) as WorkflowRunDetail['steps'] & object).map((x) => [x.step_id, x.id] as const)).values()]));
	const when = (t?: string) => (t ? new Date(t).toLocaleString() : '');
	const pretty = (v: unknown) => JSON.stringify(v, null, 2);
	/** The values of the outputs the workflow declared (IMM-3177), once the run has stored them; none for a workflow that declares none. */
	const declared = $derived.by(() => {
		const r = run as WorkflowRunDetail | null;
		const list = r?.snapshot?.outputs ?? [];
		const values = ((r?.output ?? null) as { output?: Record<string, unknown> } | null)?.output;
		if (list.length === 0 || !values || tooLarge) return [];
		return list.map((o) => ({ name: o.name, label: o.label, value: values[o.name] }));
	});
	/** The values were over the 64 KiB cap and were dropped when the run ended. */
	const tooLarge = $derived.by(() => {
		const out = ((run as WorkflowRunDetail | null)?.output ?? null) as { truncated?: boolean } | null;
		return (((run as WorkflowRunDetail | null)?.snapshot?.outputs ?? []).length > 0) && out?.truncated === true;
	});
	const shown = (v: unknown) => (v === null || v === undefined ? 'No value: its step did not run' : typeof v === 'string' ? v : JSON.stringify(v, null, 2));
</script>

<section class="run" aria-labelledby="run-heading" data-slot="workflow-run">
	<p><a class="back" href={back}>Back to runs</a></p>
	{#if run && runHref && run.parent_run_id}<WorkflowRunBreadcrumb {projectID} {run} {back} {runHref} />{/if}
	{#if missing}
		<p role="alert">There is no such run in this project.</p>
	{:else if error && !run}
		<p class="error" role="alert">{error}</p>
	{:else if !run}
		<p role="status">Loading run…</p>
	{:else}
		<h2 id="run-heading">{run.workflow_name}</h2>
		<p>
			Status: <strong class="status" data-status={run.status}>{run.status === 'waiting' ? 'waiting for approval' : run.status}</strong>
			<!-- IMM-3236: a run in Auto-accept edits or Auto says so. -->
			<RunModeChip mode={run.permission_mode} />
			{#if canRun && live}<button type="button" class="button" onclick={() => ((cancelError = null), (confirming = true))}>Cancel run</button>{/if}
		</p>
		<p class="meta">Started by {run.started_by} on {when(run.created_at)}{run.finished_at ? `, ended ${when(run.finished_at)}` : ''}</p>
		{#if error}<p class="error" role="alert">{error}</p>{/if}
		{#each gates as g (g.id)}
			<WorkflowGateCard gate={g} step={(run.snapshot?.steps ?? []).find((x) => x.id === g.step_id)} canAnswer={canRun} busy={gateBusy} error={gateError} onanswer={(a, c, o) => answer(g.id, a, c, o)} />
		{/each}
		{#each childGates as cg (cg.gate.id)}
			<WorkflowGateCard gate={cg.gate} step={(cg.run.snapshot?.steps ?? []).find((x) => x.id === cg.gate.step_id)} where={cg.run.workflow_name} canAnswer={canRun} busy={gateBusy} error={gateError} onanswer={(a, c, o) => answer(cg.gate.id, a, c, o, cg.run.id)} />
		{/each}
		{#each unread as u (u.id)}
			<p class="error" role="status" data-testid="gate-unread">A gate is waiting in {u.name}. <a href={runLink(u.id)}>Open that run</a> to answer it.</p>
		{/each}
		{#if run.error}<p class="error" role="alert">{run.error}</p>{/if}
		{#if Object.keys(run.inputs ?? {}).length > 0}
			<h3>Inputs</h3>
			<dl>
				{#each Object.entries(run.inputs) as [name, value] (name)}
					<dt>{(run.snapshot?.inputs ?? []).find((i) => i.name === name)?.label ?? name}</dt>
					<dd>{value}</dd>
				{/each}
			</dl>
		{/if}
		{#if tooLarge}
			<h3>Outputs</h3>
			<p class="error" role="alert">The outputs are too large to store (over 64 KiB), so none were kept for this run.</p>
		{:else if declared.length > 0}
			<h3>Outputs</h3>
			<dl aria-label="Run outputs">
				{#each declared as o (o.name)}
					<dt>{o.label}</dt>
					<dd><pre class="value" class:none={o.value === null || o.value === undefined}>{shown(o.value)}</pre></dd>
				{/each}
			</dl>
		{/if}
		{#if (run.snapshot?.steps ?? []).length > 0}
			<h3>Graph</h3>
			<WorkflowRunGraph {run} {runHref} read={(id) => reg.get(id)} {pollMs} />
		{/if}
		<h3>Steps</h3>
		{#if (run.steps ?? []).length === 0}
			<p>{live ? 'No step has started yet.' : 'No steps ran.'}</p>
		{:else}
			<ol aria-label="Step executions">
				{#each run.steps ?? [] as s (s.id)}
					<li>
						<p class="step-head"><strong>{s.step_name}</strong> <span class="status" data-status={s.status}>{s.status}</span></p>
						<p class="meta">Answer: {s.answer || 'not answered yet'}</p>
						{#if s.error}<p class="error">{s.error}</p>{/if}
						{#if s.output !== undefined && s.output !== null}
							<details>
								<summary>Output<span class="sr-only"> of {s.step_name}</span></summary>
								<pre>{pretty(s.output)}</pre>
							</details>
						{/if}
						{#if runHref && latest.has(s.id)}
							{@const v = graph?.steps[s.step_id]}
							{#if v?.items && v.items.list.length > 0}
								<WorkflowRunItems items={v.items} name={s.step_name} {runHref} />
							{:else if v?.child}
								<a class="session" href={runHref(v.child.id)}>Open run {v.child.workflowName} ({v.child.status})</a>
							{/if}
						{/if}
						{#if s.session_id}
							<a class="session" href={sessionHref(s.session_id)}>Open session<span class="sr-only"> of {s.step_name}</span></a>
						{/if}
					</li>
				{/each}
			</ol>
		{/if}
	{/if}
</section>

{#if confirming && run}
	<ConfirmDialog title="Cancel this run?" confirmLabel="Cancel run" busyLabel="Cancelling…" cancelLabel="Keep running" {busy} oncancel={() => (confirming = false)} onconfirm={cancel}>
		<p>The current step stops and the run ends as cancelled.</p>
		{#if cancelError}<p class="error" role="alert">{cancelError}</p>{/if}
	</ConfirmDialog>
{/if}

<style>
	.run {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	h2,
	h3,
	p {
		margin: 0;
	}
	.back,
	.session {
		display: inline-flex;
		align-items: center;
		min-height: 44px;
	}
	.button {
		min-height: 44px;
		min-width: 44px;
	}
	.meta {
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}
	.error {
		color: var(--tone-red);
		overflow-wrap: anywhere;
	}
	.value {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.value.none {
		color: var(--ink-dim);
	}
	.status[data-status='failed'] {
		color: var(--tone-red);
	}
	ol {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}
	li {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
		min-width: 0;
	}
	summary {
		display: flex;
		align-items: center;
		min-height: 44px;
	}
	pre {
		margin: 0;
		overflow-x: auto;
		max-width: 100%;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	dl {
		margin: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
		overflow-wrap: anywhere;
	}
	dd {
		margin: 0;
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
