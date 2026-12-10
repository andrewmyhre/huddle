<script lang="ts">
	import { Handle, Position, type NodeProps } from '@xyflow/svelte';
	import { IN_HANDLE, START_HANDLE } from '$lib/workflowCanvas';
	import { GROUP_COLORS } from '$lib/workflowGroups';
	import { getCanvasContext, type GroupFlowNode } from './workflowCanvasContext';

	/**
	 * A visual step group on the canvas (IMM-3170): a labelled box drawn around its member cards, in the group's colour.
	 * Expanded, it is only a frame and a head (the cards are the nodes on top of it, and the frame lets pointers through
	 * to the canvas). Collapsed, it is one box that stands for its members: the links that cross its edge end on its two
	 * handles. A manager renames, recolours and deletes it from the head; everyone can collapse and expand it.
	 */
	let { data }: NodeProps<GroupFlowNode> = $props();
	const ctx = getCanvasContext();
	const g = $derived(data.group);
	const collapsed = $derived(data.collapsed);
	const count = $derived(data.count);
</script>

<div class="group {collapsed ? 'collapsed' : 'open'}" data-color={g.color} data-group={g.id}>
	{#if collapsed}
		<Handle type="target" position={Position.Left} id={IN_HANDLE} isConnectable={false} class="wf-group-handle" />
		<Handle type="source" position={Position.Right} id={START_HANDLE} isConnectable={false} class="wf-group-handle" />
	{/if}
	<div class="head">
		<button type="button" class="toggle nodrag nopan" aria-expanded={!collapsed} aria-label="{collapsed ? 'Expand' : 'Collapse'} group {g.label}" title={collapsed ? 'Expand' : 'Collapse'} onclick={() => ctx.toggleGroup(g.id)}>{collapsed ? '▸' : '▾'}</button>
		{#if ctx.canManage}
			<input class="title nodrag nopan" aria-label="Name of group {g.label}" value={g.label} maxlength="100" onchange={(e) => ctx.renameGroup(g, e.currentTarget)} />
			<select class="color nodrag nopan" aria-label="Colour of group {g.label}" value={g.color} disabled={ctx.busy} onchange={(e) => ctx.recolorGroup(g, e.currentTarget.value as typeof g.color)}>
				{#each GROUP_COLORS as c (c)}<option value={c}>{c}</option>{/each}
			</select>
			<button type="button" class="drop nodrag nopan" aria-label="Delete group {g.label}" title="Delete group (its steps stay)" disabled={ctx.busy} onclick={() => ctx.askDeleteGroup(g)}>×</button>
		{:else}
			<span class="title text">{g.label}</span>
		{/if}
		{#if collapsed}<span class="count">{count} {count === 1 ? 'step' : 'steps'}</span>{/if}
	</div>
</div>

<style>
	.group {
		--tint: var(--ink-dim);
		position: relative;
		width: 100%;
		height: 100%;
		box-sizing: border-box;
		border: 2px dashed var(--tint);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--tint) 8%, transparent);
		color: var(--ink);
		pointer-events: none;
	}
	.group.collapsed {
		border-style: solid;
		background: color-mix(in srgb, var(--tint) 14%, var(--surface));
	}
	.group[data-color='blue'] {
		--tint: var(--tone-blue);
	}
	.group[data-color='green'] {
		--tint: var(--tone-green);
	}
	.group[data-color='amber'] {
		--tint: var(--tone-amber);
	}
	.group[data-color='red'] {
		--tint: var(--tone-red);
	}
	.group[data-color='purple'] {
		--tint: var(--tone-purple);
	}
	.group[data-color='teal'] {
		--tint: var(--tone-teal);
	}
	.group[data-color='pink'] {
		--tint: var(--tone-pink);
	}
	.head {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
		height: 40px;
		padding: 0 var(--space-xs, 0.25rem);
		box-sizing: border-box;
		pointer-events: all;
	}
	.group.collapsed .head {
		height: 100%;
	}
	.toggle,
	.drop {
		display: grid;
		place-items: center;
		min-width: 28px;
		min-height: 28px;
		padding: 0;
		font: inherit;
		color: var(--ink);
		background: transparent;
		border: 0;
		cursor: pointer;
	}
	.drop:hover,
	.drop:focus-visible {
		color: var(--tone-red);
	}
	.title {
		flex: 1;
		min-width: 0;
		min-height: 28px;
		box-sizing: border-box;
		font: inherit;
		font-weight: var(--font-semibold);
		color: var(--ink);
		background: transparent;
		border: var(--edge-control) solid transparent;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	input.title:hover,
	input.title:focus {
		border-color: var(--border);
		background: var(--surface);
	}
	.color {
		font: inherit;
		min-height: 28px;
		max-width: 6rem;
	}
	.count {
		color: var(--ink-dim);
		font-size: 0.85rem;
		white-space: nowrap;
	}
	:global(.wf-group-handle.svelte-flow__handle) {
		opacity: 0;
		pointer-events: none;
	}
</style>
