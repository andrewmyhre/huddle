<script lang="ts">
	import { untrack } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ApiError } from '$lib/api';
	import { workflowRunErrorText, workflowRunsRegistry, type WorkflowRunDetail } from '$lib/api/workflowRuns';
	import { sessionHref } from '$lib/sessions';
	import WorkflowRunGraph from './WorkflowRunGraph.svelte';

	/**
	 * One run (IMM-3036): its status, the inputs it was given, and each step execution in the order it ran, with
	 * the answer chosen, the structured output (collapsed JSON) and a link to the step's own session. While the run
	 * is pending or running the view re-reads it every few seconds, stops once it is final and stops on destroy.
	 * The run's graph (IMM-3174) is drawn from its snapshot with each step's state and the path taken; the executions
	 * list stays below it. Cancel (confirmed) is for someone who may run workflows.
	 */
	let {
		projectID,
		runID,
		back,
		canRun = false,
		pollMs = 3000
	}: { projectID: string; runID: string; back: string; canRun?: boolean; pollMs?: number } = $props();

	const reg = $derived(workflowRunsRegistry(projectID));
	let run: WorkflowRunDetail | null = $state(null);
	let missing = $state(false);
	let error: string | null = $state(null);
	let confirming = $state(false);
	let busy = $state(false);
	let cancelError: string | null = $state(null);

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

	const live = $derived((run as WorkflowRunDetail | null)?.status === 'pending' || (run as WorkflowRunDetail | null)?.status === 'running');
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
	{#if missing}
		<p role="alert">There is no such run in this project.</p>
	{:else if error && !run}
		<p class="error" role="alert">{error}</p>
	{:else if !run}
		<p role="status">Loading run…</p>
	{:else}
		<h2 id="run-heading">{run.workflow_name}</h2>
		<p>
			Status: <strong class="status" data-status={run.status}>{run.status}</strong>
			{#if canRun && live}<button type="button" class="button" onclick={() => ((cancelError = null), (confirming = true))}>Cancel run</button>{/if}
		</p>
		<p class="meta">Started by {run.started_by} on {when(run.created_at)}{run.finished_at ? `, ended ${when(run.finished_at)}` : ''}</p>
		{#if error}<p class="error" role="alert">{error}</p>{/if}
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
			<WorkflowRunGraph {run} />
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
