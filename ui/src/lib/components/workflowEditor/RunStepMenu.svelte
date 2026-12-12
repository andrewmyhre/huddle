<script lang="ts" module>
	import type { WorkflowRunStep } from '$lib/api/workflowRuns';

	/** IMM-3213: a waiting gate's step as the run's snapshot has it, and the answer the page sends for it. */
	export type GateAnswer = {
		step: { id: string; answers?: { id: string; label: string; condition?: string }[] | null; output_fields?: { name: string; label: string; type: string }[] | null } | undefined;
		busy: boolean;
		error: string | null;
		onanswer: (answerID: string, comment: string, output: Record<string, unknown>) => void;
	};

	/** IMM-3213: what a step execution's output shows: the stored {answer, output} unwrapped to its output. */
	export function outputOf(e: WorkflowRunStep | undefined): unknown {
		const out = e?.output;
		if (out && typeof out === 'object' && !Array.isArray(out) && 'output' in out) return (out as { output: unknown }).output;
		return out;
	}
</script>

<script lang="ts">
	import WorkflowGateCard from '$lib/components/WorkflowGateCard.svelte';
	import { elapsed, type CardRun } from './runGraph';

	/**
	 * IMM-3213: what a step's hover menu shows in run mode: its status, when its latest execution started and finished
	 * and for how long, its round, its output (long output collapses) or its error, "Open agent stream" when it has a
	 * session (IMM-3214 opens it in place), and for a waiting gate the question and its answers (WorkflowGateCard).
	 */
	let {
		title,
		card,
		now,
		gate,
		onstream
	}: {
		title: string;
		card: CardRun;
		now: number;
		/** A waiting gate the person may answer. */
		gate?: GateAnswer;
		/** Opens the step's agent stream; shown when the latest execution has a session. */
		onstream?: (execution: WorkflowRunStep, sessionID: string) => void;
	} = $props();

	const last = $derived(card.last);
	const time = (iso: string | undefined) => (iso ? new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' }) : '');
	const output = $derived(outputOf(last));
	const shown = $derived(output === undefined || output === null ? '' : typeof output === 'string' ? output : JSON.stringify(output, null, 2));
	/** Long output starts collapsed. */
	const long = $derived(shown.length > 280 || shown.split('\n').length > 6);
	const waitingGate = $derived(card.state === 'waiting' && last?.status === 'waiting' && last.step_kind === 'approval');
</script>

<div class="run-menu-body" data-testid="run-step-menu">
	<p class="head">
		<strong class="name">{title}</strong>
		<span class="state {card.state}" data-testid="run-step-state">{card.label}</span>
	</p>
	{#if last}
		<dl class="facts">
			{#if last.started_at}<dt>Started</dt><dd>{time(last.started_at)}</dd>{/if}
			{#if last.finished_at}<dt>Finished</dt><dd>{time(last.finished_at)}</dd>{/if}
			{#if last.started_at}<dt>{last.finished_at ? 'Took' : 'Running for'}</dt><dd>{elapsed(last.started_at, last.finished_at, now)}</dd>{/if}
			{#if card.rounds > 1}<dt>Round</dt><dd>{card.rounds}</dd>{/if}
			{#if last.answer}<dt>Output</dt><dd>{last.answer}</dd>{/if}
		</dl>
		{#if last.error}
			<p class="error" data-testid="run-step-error">{last.error}</p>
		{:else if shown}
			{#if long}
				<details class="output">
					<summary>Output</summary>
					<pre data-testid="run-step-output">{shown}</pre>
				</details>
			{:else}
				<pre class="output" data-testid="run-step-output">{shown}</pre>
			{/if}
		{/if}
		{#if last.session_id && onstream}
			{@const sid = last.session_id}
			<button type="button" class="stream" onclick={() => onstream(last, sid)}>Open agent stream</button>
		{/if}
		{#if waitingGate && gate}
			<WorkflowGateCard gate={last} step={gate.step} canAnswer busy={gate.busy} error={gate.error} onanswer={gate.onanswer} />
		{:else if gate?.error}
			<!-- A 409 ("Already answered.") reads the run again, so the gate no longer waits: its reason stays here. -->
			<p class="error" role="alert">{gate.error}</p>
		{/if}
	{:else}
		<p class="note">{card.state === 'skipped' ? 'The run ended before this step.' : 'This step has not started yet.'}</p>
	{/if}
</div>

<style>
	.run-menu-body {
		display: grid;
		gap: 0.375rem;
		font-size: var(--text-s);
		min-width: 0;
	}

	.head {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: 0.375rem;
		margin: 0;
	}

	.name {
		overflow-wrap: anywhere;
	}

	.state {
		flex: none;
		padding: 0.05rem 0.375rem;
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--run-tone, var(--ink-dim)) 14%, transparent);
		color: var(--run-tone, var(--ink-dim));
		font-weight: var(--font-semibold);
		white-space: nowrap;
	}

	.state.running {
		--run-tone: var(--tone-blue);
	}

	.state.finished {
		--run-tone: var(--tone-green);
	}

	.state.failed {
		--run-tone: var(--red);
	}

	.state.waiting {
		--run-tone: var(--tone-amber);
	}

	.facts {
		display: grid;
		grid-template-columns: auto 1fr;
		gap: 0.125rem 0.5625rem;
		margin: 0;
	}

	dt {
		color: var(--ink-dim);
	}

	dd {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.error {
		margin: 0;
		color: var(--red);
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	pre {
		max-height: 12rem;
		margin: 0;
		padding: var(--space-xxs) 0.375rem;
		overflow: auto;
		border-radius: var(--radius-xs);
		background: var(--hover);
		font-size: 0.95em;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	details.output summary {
		cursor: pointer;
		color: var(--ink-dim);
	}

	details.output pre {
		margin-top: 0.1875rem;
	}

	.note {
		margin: 0;
		color: var(--ink-dim);
	}

	.stream {
		justify-self: start;
		min-height: 2rem;
		padding: 0.1875rem 0.5625rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--accent-text);
		font: inherit;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.stream:hover,
	.stream:focus-visible {
		background: var(--hover);
	}
</style>
