<script lang="ts">
	import type { ForEachCalls } from './calls';

	/**
	 * IMM-3227: IMM-3191's read-as-nested preview, shared by the for-each and the Workflow step: the called workflow's
	 * step names as small read-only cards in order. The whole preview is a link to that workflow's editor.
	 */
	let {
		calls,
		workflowId,
		name,
		onopen
	}: {
		calls: ForEachCalls;
		workflowId: string;
		name: string;
		onopen: (e: MouseEvent) => void;
	} = $props();

	let titles = $state<string[] | null>(null);
	let error = $state('');

	$effect(() => {
		const id = workflowId;
		titles = null;
		error = '';
		let live = true;
		calls.steps(id).then(
			(ts) => live && (titles = ts),
			() => live && (error = "Couldn't load its steps.")
		);
		return () => (live = false);
	});
</script>

<a class="preview" href={calls.href(workflowId)} aria-label="Open {name}" data-testid="callee-preview" onclick={onopen}>
	{#if titles === null && !error}
		<span class="dim">Loading steps…</span>
	{:else if error}
		<span class="dim">{error}</span>
	{:else if titles && titles.length === 0}
		<span class="dim">No steps yet</span>
	{:else if titles}
		<ol class="mini" aria-label="Steps of {name}">
			{#each titles as t, i (i)}<li class="mini-card">{t}</li>{/each}
		</ol>
	{/if}
</a>

<style>
	/* The called workflow's steps as small cards in order: a nested look, read only. */
	.preview {
		display: block;
		padding: 0.375rem;
		border: 1.5px dashed color-mix(in srgb, var(--call-accent, var(--wf-foreach)) 45%, transparent);
		border-radius: var(--radius-xs);
		color: inherit;
		text-decoration: none;
	}

	.preview:hover,
	.preview:focus-visible {
		border-style: solid;
		background: color-mix(in srgb, var(--call-accent, var(--wf-foreach)) 6%, var(--page));
	}

	.dim {
		color: var(--ink-dim);
	}

	.mini {
		display: grid;
		gap: 0.1875rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.mini-card {
		padding: 0.1875rem 0.375rem;
		border: 1px solid var(--border);
		border-left: 3px solid var(--wf-step, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		overflow-wrap: anywhere;
	}
</style>
