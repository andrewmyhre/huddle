<script module lang="ts">
	import type { Callee } from './flow';

	/** A workflow a for-each can call, as the picker shows it (IMM-3191). */
	export interface CalledWorkflow extends Callee {
		name: string;
	}

	/**
	 * What a for-each body needs from the page (IMM-3191): the workflows it may call, a called workflow's steps for the
	 * preview, and the moves that leave the page (each saves this workflow first, and resolves with why not if it can't).
	 */
	export interface ForEachCalls {
		/** The organization's workflows except this one. */
		workflows(): Promise<CalledWorkflow[]>;
		/** A workflow's step names, in order. */
		steps(workflowId: string): Promise<string[]>;
		/** A called workflow's editor, opened with this workflow as its parent. */
		href(workflowId: string): string;
		/** Saves this workflow, then opens a called workflow's editor. */
		open(workflowId: string): Promise<string | null>;
		/** Saves this workflow, creates a workflow for the for-each in this row, then opens its editor. */
		create(rowId: string): Promise<string | null>;
		/** This workflow in the classic editor, where inputs are mapped for now. */
		classic: string;
	}
</script>

<script lang="ts">
	import { pickWorkflow, unmappedInputs, type ForEach } from './flow';

	/**
	 * The body of a for-each container (IMM-3191, owner decision 2026-12-11): it picks a workflow, and draws the picked
	 * one as a compact, read-only list of its steps so it reads as nested. Clicking the preview or Open goes to that
	 * workflow's own editor, which knows it came from here. With none picked it is a picker over the organization's
	 * workflows (searchable when long) and New workflow…, which makes one for this for-each and opens it.
	 */
	let {
		rowId,
		forEach: fe,
		calls,
		onpick,
		warning = null,
		readonly = false
	}: {
		rowId: string;
		forEach: ForEach;
		/** Why it cannot run as it is (IMM-3191: a list of a named outcome), shown above the rest. */
		warning?: string | null;
		calls?: ForEachCalls;
		onpick: (next: ForEach) => void;
		readonly?: boolean;
	} = $props();

	const SEARCH_FROM = 7;

	let workflows = $state<CalledWorkflow[] | null>(null);
	let listError = $state('');
	let titles = $state<string[] | null>(null);
	let stepsError = $state('');
	let query = $state('');
	let busy = $state(false);
	let error = $state('');

	$effect(() => {
		if (!calls) return;
		calls.workflows().then(
			(ws) => (workflows = ws),
			() => (listError = "Couldn't load the workflows.")
		);
	});

	$effect(() => {
		const id = fe.workflowId;
		titles = null;
		stepsError = '';
		if (!id || !calls) return;
		let live = true;
		calls.steps(id).then(
			(ts) => live && (titles = ts),
			() => live && (stepsError = "Couldn't load its steps.")
		);
		return () => (live = false);
	});

	const called = $derived(fe.workflowId ? (workflows?.find((w) => w.id === fe.workflowId) ?? null) : null);
	const calledName = $derived(called?.name ?? (workflows || listError ? 'A workflow not in the list' : 'Loading…'));
	const unmapped = $derived(called ? unmappedInputs(fe, called) : []);
	const shown = $derived((workflows ?? []).filter((w) => w.name.toLowerCase().includes(query.trim().toLowerCase())));

	/** Leaves for another page through the page's save first; a modified click opens a tab as a link does. */
	async function go(e: MouseEvent, run: () => Promise<string | null>) {
		if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
		e.preventDefault();
		if (busy) return;
		busy = true;
		error = '';
		try {
			error = (await run()) ?? '';
		} finally {
			busy = false;
		}
	}
</script>

<div class="fe-body" data-testid="foreach-body">
	{#if warning}<p class="fe-warning" role="alert">{warning} A for-each runs whatever outcome is chosen, so it needs a list every outcome has.</p>{/if}
	{#if fe.workflowId}
		<!-- IMM-3224 (ADR 0006 3.6): the call form reads as the body's one Workflow step, which yields. -->
		<div class="call-card" data-testid="call-card">
			<p class="call-kind">Workflow <span class="yields" title="Each item's answer and output join the for-each's items">Yields</span></p>
			<div class="called">
				<span class="called-label">Runs</span>
				<strong class="called-name">{calledName}</strong>
				{#if calls}
					<a class="fe-action" href={calls.href(fe.workflowId)} onclick={(e) => go(e, () => calls.open(fe.workflowId!))}>Open</a>
				{/if}
				{#if !readonly}
					<button type="button" class="fe-action" onclick={() => onpick({ ...fe, workflowId: null, inputMap: {} })}>Change</button>
				{/if}
			</div>
			{#if calls}
				<a class="preview" href={calls.href(fe.workflowId)} aria-label="Open {calledName}" onclick={(e) => go(e, () => calls.open(fe.workflowId!))}>
					{#if titles === null && !stepsError}
						<span class="dim">Loading steps…</span>
					{:else if stepsError}
						<span class="dim">{stepsError}</span>
					{:else if titles && titles.length === 0}
						<span class="dim">No steps yet</span>
					{:else if titles}
						<ol class="mini" aria-label="Steps of {calledName}">
							{#each titles as t, i (i)}<li class="mini-card">{t}</li>{/each}
						</ol>
					{/if}
				</a>
			{/if}
			{#if unmapped.length > 0}
				<p class="note">{unmapped.length === 1 ? 'Its input is' : 'Its inputs are'} not mapped: <a href={calls?.classic}>map inputs in the classic editor</a>.</p>
			{/if}
		</div>
	{:else if !readonly && calls}
		<div class="picker">
			<span class="called-label">Pick a workflow to run for each item</span>
			{#if (workflows?.length ?? 0) >= SEARCH_FROM}
				<input type="search" class="search" placeholder="Search workflows" aria-label="Search workflows" bind:value={query} />
			{/if}
			<ul class="choices" aria-label="Workflows to run for each item">
				{#if listError}
					<li class="dim">{listError}</li>
				{:else if workflows === null}
					<li class="dim">Loading workflows…</li>
				{/if}
				{#each shown as w (w.id)}
					<li><button type="button" class="choice" onclick={() => onpick(pickWorkflow(fe, w))}>{w.name}</button></li>
				{/each}
				<li><button type="button" class="choice new" disabled={busy} onclick={(e) => go(e, () => calls.create(rowId))}>New workflow…</button></li>
			</ul>
		</div>
	{:else}
		<p class="dim">No workflow picked</p>
	{/if}
	{#if busy}<p class="dim" role="status">Saving…</p>{/if}
	{#if error}<p class="fe-error" role="alert">{error}</p>{/if}
</div>

<style>
	.fe-body {
		display: grid;
		gap: 0.5rem;
		box-sizing: border-box;
		min-width: 14rem;
		max-width: var(--node-max, 24rem);
		font-size: var(--text-s);
	}

	/* IMM-3224: the call form as a Workflow card, as WorkflowStepCard draws one. */
	.call-card {
		display: grid;
		gap: 0.5rem;
		padding: 0.625rem 0.75rem;
		border: 1px solid var(--divider);
		border-left: 4px solid var(--wf-workflow, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 1px 2px var(--shadow);
	}

	.call-kind {
		display: flex;
		align-items: center;
		gap: 0.3rem;
		margin: 0;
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

	.called {
		display: flex;
		flex-wrap: wrap;
		align-items: baseline;
		gap: 0.375rem;
	}

	.called-label,
	.dim {
		margin: 0;
		color: var(--ink-dim);
	}

	.called-name {
		overflow-wrap: anywhere;
	}

	.fe-action {
		padding: 0 0.375rem;
		border: 0;
		border-radius: 999px;
		background: transparent;
		color: var(--wf-foreach);
		font: inherit;
		font-weight: var(--font-semibold);
		text-decoration: none;
		cursor: pointer;
	}

	.fe-action:hover,
	.fe-action:focus-visible {
		background: var(--hover);
	}

	/* The called workflow's steps as small cards in order: a nested look, read only. */
	.preview {
		display: block;
		padding: 0.5rem;
		border: 1.5px dashed color-mix(in srgb, var(--wf-foreach) 45%, transparent);
		border-radius: var(--radius-xs);
		color: inherit;
		text-decoration: none;
	}

	.preview:hover,
	.preview:focus-visible {
		border-style: solid;
		background: color-mix(in srgb, var(--wf-foreach) 6%, var(--page));
	}

	.mini {
		display: grid;
		gap: 0.25rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.mini-card {
		padding: 0.25rem 0.5rem;
		border: 1px solid var(--border);
		border-left: 3px solid var(--wf-step);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		overflow-wrap: anywhere;
	}

	.note {
		margin: 0;
		color: var(--ink-dim);
	}

	.picker {
		display: grid;
		gap: 0.375rem;
	}

	.search {
		box-sizing: border-box;
		width: 100%;
		padding: 0.25rem 0.5rem;
		border: 1px solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: inherit;
		font: inherit;
	}

	.choices {
		display: grid;
		gap: 0.125rem;
		max-height: 14rem;
		margin: 0;
		padding: 0;
		overflow-y: auto;
		list-style: none;
	}

	.choice {
		box-sizing: border-box;
		width: 100%;
		min-height: 2rem;
		padding: 0.25rem 0.5rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}

	.choice:hover,
	.choice:focus-visible {
		background: var(--hover);
	}

	.choice.new {
		color: var(--wf-foreach);
		font-weight: var(--font-semibold);
	}

	.fe-warning {
		margin: 0;
		color: var(--tone-amber);
	}

	.fe-error {
		margin: 0;
		color: var(--tone-red);
	}
</style>
