<script lang="ts">
	import { projectWorkflowsHref } from '$lib/routing';
	import RunModeChip from '$lib/components/RunModeChip.svelte';
	import { runElapsed, RUN_STATUS_LABEL } from './runGraph';
	import type { EditorRun } from './run.svelte';

	/**
	 * IMM-3213: the run bar, shown over the graph while a run is shown (run mode, the graph locked): the run's status,
	 * its time so far (ticking while live), the project it runs in, Open run (its page) and Back to editing, which
	 * leaves run mode and lets a live run carry on (the toolbar's Stop still stops it). `changed` says the workflow was
	 * edited elsewhere since the run started, so some steps may not show their state. With no run (`run` null) it stays
	 * mounted and empty, so a change of its status is announced.
	 * IMM-3236: a run in Auto-accept edits or Auto shows that mode as a chip after its status.
	 */
	let {
		run,
		live,
		now,
		error = '',
		changed = false,
		onback
	}: {
		run: EditorRun | null;
		live: boolean;
		now: number;
		error?: string;
		changed?: boolean;
		onback: () => void;
	} = $props();

	const status = $derived(run ? RUN_STATUS_LABEL[run.status] : '');
	const time = $derived(run ? runElapsed(run.detail, live, now) : '');
</script>

<div class="run-bar" class:idle={!run} data-testid="editor-run-bar" data-run-status={run?.status}>
	<span class="status" role="status">{#if run}<span class="dot" aria-hidden="true"></span>Run {status.toLowerCase()}{/if}</span>
	{#if run}
		<RunModeChip mode={run.detail.permission_mode} />
		{#if time}<span class="time" data-testid="run-elapsed" aria-label="Elapsed {time}">{time}</span>{/if}
		<span class="project">in {run.project.name}</span>
		<a class="open" href={projectWorkflowsHref(run.project, { run: run.id })}>Open run</a>
		<span class="spacer"></span>
		<button type="button" class="back" class:primary={!live} onclick={onback}>Back to editing</button>
		{#if changed}<p class="note" role="note">The workflow changed since this run started; some steps may not show their state.</p>{/if}
		{#if error}<p class="error" role="alert">{error}</p>{/if}
	{/if}
</div>

<style>
	.run-bar {
		--run-tone: var(--tone-blue);
		display: flex;
		flex: none;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xxs) 0.5625rem;
		padding: var(--space-xxs) 0.75rem;
		border-bottom: 1px solid var(--divider);
		background: color-mix(in srgb, var(--run-tone) 7%, var(--page));
		font-size: var(--text-s);
		overflow-wrap: anywhere;
	}

	.run-bar.idle {
		padding: 0;
		border: 0;
	}

	.run-bar[data-run-status='finished'] {
		--run-tone: var(--tone-green);
	}

	.run-bar[data-run-status='failed'] {
		--run-tone: var(--red);
	}

	.run-bar[data-run-status='waiting'] {
		--run-tone: var(--tone-amber);
	}

	.run-bar[data-run-status='cancelled'] {
		--run-tone: var(--ink-dim);
	}

	.status {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xxs);
		color: var(--run-tone);
		font-weight: var(--font-semibold);
	}

	.dot {
		width: 0.5rem;
		height: 0.5rem;
		border-radius: 999px;
		background: var(--run-tone);
	}

	.run-bar[data-run-status='running'] .dot,
	.run-bar[data-run-status='pending'] .dot,
	.run-bar[data-run-status='waiting'] .dot {
		animation: run-bar-pulse 1.4s ease-in-out infinite;
	}

	@keyframes run-bar-pulse {
		50% {
			opacity: 0.35;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.run-bar .dot {
			animation: none !important;
		}
	}

	.time {
		font-variant-numeric: tabular-nums;
	}

	.project {
		color: var(--ink-dim);
	}

	.open {
		color: var(--accent-text);
		text-decoration: underline;
	}

	.open:hover {
		text-decoration-thickness: 2px;
	}

	.spacer {
		flex: 1 1 auto;
	}

	.back {
		min-height: 2rem;
		padding: 0.1875rem 0.5625rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.back:hover,
	.back:focus-visible {
		background: var(--hover);
	}

	/* The obvious next step once the run is over. */
	.back.primary {
		border-color: var(--accent);
		background: var(--accent);
		color: var(--text-on-accent);
	}

	.back.primary:hover,
	.back.primary:focus-visible {
		background: color-mix(in srgb, var(--accent) 85%, var(--ink));
	}

	.note,
	.error {
		flex-basis: 100%;
		margin: 0;
	}

	.note {
		color: var(--ink-dim);
	}

	.error {
		color: var(--red);
	}
</style>
