<script lang="ts">
	import { UNTITLED, type StepNode } from './flow';
	import type { CalledWorkflow, ForEachCalls } from './ForEachBody.svelte';

	/**
	 * IMM-3224: a Workflow step (the server's sub_workflow), as a minimal card: its title, the workflow it runs with
	 * Open, or "Pick a workflow" while none is picked, and Yields when it yields to its for-each (ADR 0006 3.5). The
	 * picker and the input mapping come with IMM-3227.
	 */
	let {
		step,
		calls,
		readonly = false,
		ondelete,
		ondragstart
	}: {
		step: StepNode;
		calls?: ForEachCalls;
		readonly?: boolean;
		ondelete: () => void;
		ondragstart?: (e: PointerEvent) => void;
	} = $props();

	let workflows = $state<CalledWorkflow[] | null>(null);
	let listError = $state(false);
	let error = $state('');

	$effect(() => {
		if (!calls || !step.callWorkflowId) return;
		calls.workflows().then(
			(ws) => (workflows = ws),
			() => (listError = true)
		);
	});

	const called = $derived(step.callWorkflowId ? (workflows?.find((w) => w.id === step.callWorkflowId)?.name ?? (workflows || listError ? 'A workflow not in the list' : 'Loading…')) : null);

	/** Opens the called workflow through the page's save first; a modified click opens a tab as a link does. */
	async function open(e: MouseEvent) {
		if (!calls || !step.callWorkflowId || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
		e.preventDefault();
		error = (await calls.open(step.callWorkflowId)) ?? '';
	}
</script>

<div class="card" class:empty={!step.callWorkflowId} data-kind="workflow" data-testid="workflow-step-card">
	{#if !readonly}
		<div class="actions">
			{#if ondragstart}
				<button type="button" class="icon grip" aria-label="Drag {step.title} to group or move it" onpointerdown={ondragstart}>
					<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="6" cy="4" r="1.3" /><circle cx="10" cy="4" r="1.3" /><circle cx="6" cy="8" r="1.3" /><circle cx="10" cy="8" r="1.3" /><circle cx="6" cy="12" r="1.3" /><circle cx="10" cy="12" r="1.3" /></svg>
				</button>
			{/if}
			<button type="button" class="icon delete" aria-label="Delete {step.title}" onclick={ondelete}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
			</button>
		</div>
	{/if}
	<p class="kind">
		<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><rect x="2" y="2.5" width="8" height="7" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.6" /><rect x="6" y="6.5" width="8" height="7" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.6" /></svg>
		Workflow
		{#if step.yield}<span class="yields" title="Each time it finishes, its answer and output join the for-each's yields">Yields</span>{/if}
	</p>
	<p class="title">{step.title || UNTITLED}</p>
	{#if step.callWorkflowId}
		<p class="called">
			<span class="dim">Runs</span>
			<strong class="name">{called}</strong>
			{#if calls}<a class="open" href={calls.href(step.callWorkflowId)} onclick={open}>Open</a>{/if}
		</p>
	{:else}
		<p class="dim">Pick a workflow</p>
	{/if}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</div>

<style>
	.card {
		position: relative;
		display: grid;
		gap: 0.35rem;
		box-sizing: border-box;
		min-width: var(--node-min, 11rem);
		max-width: var(--node-max, 24rem);
		padding: 0.75rem 0.75rem 0.75rem 0.875rem;
		border: 1px solid var(--divider);
		border-left: 4px solid var(--wf-workflow, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 1px 2px var(--shadow);
		font-size: var(--text-s);
	}

	.card.empty {
		border-left-color: color-mix(in srgb, var(--wf-workflow, var(--tone-blue)) 35%, transparent);
	}

	.actions {
		position: absolute;
		top: 0.375rem;
		right: 0.375rem;
		display: flex;
		gap: 0.125rem;
	}

	.icon {
		display: grid;
		place-items: center;
		width: 1.75rem;
		height: 1.75rem;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		cursor: pointer;
		fill: currentColor;
	}

	.icon:hover,
	.icon:focus-visible {
		background: var(--hover);
	}

	.icon.delete:hover,
	.icon.delete:focus-visible {
		color: var(--red);
	}

	/* The grip takes the whole touch gesture, so dragging it does not scroll the page. */
	.grip {
		touch-action: none;
		cursor: grab;
	}

	.kind {
		display: flex;
		align-items: center;
		gap: 0.3rem;
		margin: 0;
		padding: 0 4rem 0 0.375rem;
		color: var(--wf-workflow, var(--tone-blue));
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
	}

	.yields {
		padding: 0 0.375rem;
		border-radius: 999px;
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 14%, transparent);
		color: var(--wf-output, var(--tone-amber));
		letter-spacing: normal;
		text-transform: none;
	}

	.title {
		margin: 0;
		padding: 0 0.375rem;
		font-size: 1rem;
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	.called,
	.dim,
	.error {
		margin: 0;
		padding: 0 0.375rem;
	}

	.called {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.375rem;
	}

	.name {
		overflow-wrap: anywhere;
	}

	.dim {
		color: var(--ink-dim);
	}

	.open {
		color: var(--wf-workflow, var(--tone-blue));
		font-weight: var(--font-semibold);
	}

	.error {
		color: var(--red);
	}
</style>
