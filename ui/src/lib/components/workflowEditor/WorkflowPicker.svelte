<script lang="ts">
	import type { CalledWorkflow } from './calls';

	/**
	 * IMM-3227: IMM-3191's workflow picker, shared by the for-each and the Workflow step: the organization's workflows
	 * (searchable once the list is long) and New workflow…, which the caller makes and opens.
	 */
	let {
		label,
		listLabel,
		workflows,
		listError = '',
		busy = false,
		onpick,
		oncreate
	}: {
		/** What the list is for, shown above it; `listLabel` names the list itself. */
		label: string;
		listLabel: string;
		/** Null while loading. */
		workflows: CalledWorkflow[] | null;
		listError?: string;
		busy?: boolean;
		onpick: (w: CalledWorkflow) => void;
		oncreate: (e: MouseEvent) => void;
	} = $props();

	/** The list is searchable from this many workflows (IMM-3191). */
	const SEARCH_FROM = 7;
	let query = $state('');
	const shown = $derived((workflows ?? []).filter((w) => w.name.toLowerCase().includes(query.trim().toLowerCase())));
</script>

<div class="picker" data-testid="workflow-picker">
	<span class="dim">{label}</span>
	{#if (workflows?.length ?? 0) >= SEARCH_FROM}
		<input type="search" class="search" placeholder="Search workflows" aria-label="Search workflows" bind:value={query} />
	{/if}
	<ul class="choices" aria-label={listLabel}>
		{#if listError}
			<li class="dim">{listError}</li>
		{:else if workflows === null}
			<li class="dim">Loading workflows…</li>
		{/if}
		{#each shown as w (w.id)}
			<li><button type="button" class="choice" onclick={() => onpick(w)}>{w.name}</button></li>
		{/each}
		<li><button type="button" class="choice new" disabled={busy} onclick={oncreate}>New workflow…</button></li>
	</ul>
</div>

<style>
	.picker {
		display: grid;
		gap: var(--space-xxs);
	}

	.dim {
		margin: 0;
		color: var(--ink-dim);
	}

	.search {
		box-sizing: border-box;
		width: 100%;
		padding: 0.1875rem 0.375rem;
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
		padding: 0.1875rem 0.375rem;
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

	@media (pointer: coarse) {
		.choice {
			min-height: var(--touch, 44px);
		}
	}

	.choice.new {
		color: var(--call-accent, var(--wf-foreach));
		font-weight: var(--font-semibold);
	}
</style>
