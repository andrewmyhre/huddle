<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { newField, OUTPUT_TYPES, type OutputFieldDraft, type OutputType } from './flow';

	/**
	 * A step's output nodes (IMM-3184): tabs on the step card's bottom edge, one
	 * per value the step hands on, so they read as the step's own exits. A node's name is edited in place like the
	 * step's title; hovering (or focusing) a node shows a little toolbar under it
	 * to set its type (text, number, list), fan out over a list (For each), or remove it. A ghost tab at the end adds
	 * one, shown with the step's other hover controls. Together the nodes are
	 * the structured output handed to the step's agent.
	 */
	let {
		stepTitle,
		fields,
		onchange,
		onforeach,
		readonly = false
	}: {
		stepTitle: string;
		fields: OutputFieldDraft[];
		onchange: (fields: OutputFieldDraft[] | null) => void;
		/** Fan out over a list output: a for-each after the step (IMM-3184). */
		onforeach?: (fieldId: string) => void;
		/** For reading only (IMM-3189): names as text, no toolbar, no ghost node. */
		readonly?: boolean;
	} = $props();

	let editing: string | null = $state(null);
	/**
	 * The node last pressed: its toolbar stays open until a press lands outside the outputs. A touch screen has no
	 * hover, and a tapped button may not take focus (iOS), so hover and focus alone would hide the toolbar mid-tap.
	 */
	let selected: string | null = $state(null);
	let root: HTMLUListElement | undefined = $state();

	/**
	 * Pressing a toolbar button or the ghost keeps focus where it is. Otherwise the press blurs the field being edited,
	 * which saves it and re-renders, the layout shifts, and the click lands beside the button it was meant for.
	 */
	const keepFocus = (e: PointerEvent) => e.preventDefault();

	function outside(e: PointerEvent) {
		if (root && e.target instanceof Node && !root.contains(e.target)) selected = null;
	}
	let draft = $state('');
	let input: HTMLInputElement | undefined = $state();

	const nameOf = (f: OutputFieldDraft) => f.label || 'Unnamed output';
	const markOf = (t: OutputType) => OUTPUT_TYPES.find((o) => o.value === t)?.mark ?? '';
	const labelOf = (t: OutputType) => OUTPUT_TYPES.find((o) => o.value === t)?.label ?? '';

	/** What is left once a node goes: null when none is, so the step is back to just succeeding or failing. */
	const without = (id: string) => {
		const left = fields.filter((f) => f.id !== id);
		return left.length > 0 ? left : null;
	};

	async function edit(f: OutputFieldDraft) {
		if (readonly) return;
		draft = f.label;
		editing = f.id;
		await tick();
		input?.focus();
		input?.select();
	}

	/** Add a node and start naming it. */
	export async function add() {
		const f = newField();
		onchange([...fields, f]);
		await tick();
		await edit(f);
	}

	function commit() {
		if (editing === null) return;
		const id = editing;
		editing = null;
		const label = draft.trim();
		const f = fields.find((x) => x.id === id);
		if (!f) return;
		// A node that never got a name is dropped; a named one keeps its name when emptied.
		if (label === '') {
			if (f.label === '') onchange(without(id));
			return;
		}
		if (label !== f.label) onchange(fields.map((x) => (x.id === id ? { ...x, label } : x)));
	}

	function cancel() {
		const id = editing;
		editing = null;
		if (id && fields.find((f) => f.id === id)?.label === '') onchange(without(id));
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			cancel();
		}
	}

	// A step that just got its first output node: start naming it.
	onMount(() => {
		if (fields.length === 1 && fields[0].label === '') edit(fields[0]);
	});

	function retype(id: string, type: OutputType) {
		onchange(fields.map((f) => (f.id === id ? { ...f, type } : f)));
	}
</script>

<svelte:window onpointerdown={outside} />

<ul class="outputs" aria-label="Outputs of {stepTitle}" data-testid="output-nodes" bind:this={root}>
	{#each fields as f (f.id)}
		<li class="node" class:selected={selected === f.id} data-testid="output-node" data-type={f.type} onpointerdown={() => (selected = f.id)}>
			<span class="mark" title={labelOf(f.type)} aria-hidden="true">{markOf(f.type)}</span>
			{#if readonly}
				<span class="name text" class:unset={!f.label}>{nameOf(f)}</span>
			{:else if editing === f.id}
				<input bind:this={input} bind:value={draft} class="name input" size={Math.max(8, draft.length + 1)} aria-label="Output name" placeholder="Name" onkeydown={key} onblur={commit} />
			{:else}
				<button type="button" class="name editable" class:unset={!f.label} aria-label="Edit output: {nameOf(f)}, {labelOf(f.type)}" onclick={() => edit(f)}>{nameOf(f)}</button>
			{/if}
			{#if !readonly}
			<div class="tools" role="toolbar" aria-label="Output {nameOf(f)}">
				{#each OUTPUT_TYPES as t (t.value)}
					<button type="button" class="tool" onpointerdown={keepFocus} aria-pressed={f.type === t.value} aria-label="{t.label} output" onclick={() => retype(f.id, t.value)}>{t.label}</button>
				{/each}
				{#if f.type === 'list' && onforeach}
					<button type="button" class="tool foreach" onpointerdown={keepFocus} aria-label="For each item of {nameOf(f)}" title="Run steps once for each item of this list" onclick={() => onforeach(f.id)}>⟳ For each</button>
				{/if}
				<button type="button" class="tool remove" onpointerdown={keepFocus} aria-label="Remove output {nameOf(f)}" onclick={() => onchange(without(f.id))}>
					<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
				</button>
			</div>
			{/if}
		</li>
	{/each}
	{#if !readonly}
	<li class="ghost-slot">
		<button type="button" class="ghost-node" onpointerdown={keepFocus} aria-label="Add an output to {stepTitle}" onclick={add}>+</button>
	</li>
	{/if}
</ul>

<style>
	/* The output colour (--wf-output) is set by the graph; amber by default. The tabs hang from the card's bottom
	   edge: same border and surface as the card, no top border, rounded below. */
	.outputs {
		position: relative;
		display: flex;
		flex-wrap: wrap;
		justify-content: center;
		gap: 0.25rem;
		margin: -1px 0.75rem 0;
		padding: 0;
		list-style: none;
	}

	.node {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 0.25rem;
		max-width: 100%;
		padding: 0.125rem 0.375rem 0.2rem 0.5rem;
		border: 1px solid var(--divider);
		border-top: 2px solid var(--wf-output, var(--tone-amber));
		border-radius: 0 0 var(--radius-xs) var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		font-size: var(--text-s);
		box-shadow: 0 1px 2px var(--shadow);
	}

	.mark {
		color: var(--wf-output, var(--tone-amber));
		font-family: var(--font-mono);
		font-size: 0.85em;
		font-weight: var(--font-semibold);
		white-space: nowrap;
	}

	.editable,
	.input {
		box-sizing: border-box;
		min-width: 0;
		margin: 0;
		padding: 0.1rem 0.25rem;
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		overflow-wrap: anywhere;
	}

	.editable {
		cursor: text;
		text-align: left;
	}

	/* A read-only name (IMM-3189). */
	.text {
		padding: 0.1rem 0.25rem;
		overflow-wrap: anywhere;
	}

	.editable.unset,
	.text.unset {
		color: var(--ink-dim);
	}

	.editable:hover,
	.editable:focus-visible {
		border-color: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		outline: none;
	}

	.input {
		field-sizing: content;
		min-width: 4rem;
		border-color: var(--wf-output, var(--tone-amber));
		background: var(--page);
	}

	/* The node's toolbar floats below it, shown on hover or focus. */
	.tools {
		position: absolute;
		top: calc(100% + 0.25rem);
		left: 50%;
		z-index: 3;
		display: flex;
		gap: 0.125rem;
		padding: 0.125rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 2px 8px var(--shadow);
		transform: translateX(-50%);
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
		white-space: nowrap;
	}

	/* A bridge over the gap between the node and its toolbar, so moving down to it keeps the node hovered. */
	.tools::after {
		content: '';
		position: absolute;
		bottom: 100%;
		left: 0;
		right: 0;
		height: 0.375rem;
	}

	.node.selected .tools,
	.node:hover .tools,
	.node:focus-within .tools {
		opacity: 1;
		pointer-events: auto;
	}

	.tool {
		display: grid;
		place-items: center;
		min-width: 1.5rem;
		height: 1.5rem;
		padding: 0 0.375rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: 0.85em;
		cursor: pointer;
	}

	.tool:hover,
	.tool:focus-visible {
		background: var(--hover);
	}

	.tool[aria-pressed='true'] {
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 18%, transparent);
		color: var(--wf-output, var(--tone-amber));
		font-weight: var(--font-semibold);
	}

	.tool.foreach {
		color: var(--wf-foreach, var(--tone-teal));
		font-weight: var(--font-semibold);
	}

	.tool.remove:hover,
	.tool.remove:focus-visible {
		color: var(--red);
	}

	/* The ghost tab sits just past the last tab, out of the row's flow, so it never wraps or shifts the tabs; it
	   shows with the step's other hover controls. */
	.ghost-slot {
		position: absolute;
		top: 0;
		left: 100%;
		margin-left: 0.25rem;
	}

	.ghost-node {
		min-width: 1.75rem;
		padding: 0.25rem 0.5rem 0.3rem;
		font-size: var(--text-s);
		border: 1px dashed color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		border-top: 0;
		border-radius: 0 0 var(--radius-xs) var(--radius-xs);
		background: var(--page);
		color: var(--wf-output, var(--tone-amber));
		font-family: inherit;
		font-weight: var(--font-semibold);
		line-height: 1.4;
		cursor: pointer;
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
	}

	:global(.step:hover) .ghost-node,
	:global(.step:focus-within) .ghost-node,
	:global(.step.active) .ghost-node {
		opacity: 1;
		pointer-events: auto;
	}

	.ghost-node:hover,
	.ghost-node:focus-visible {
		border-style: solid;
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 10%, var(--page));
	}
</style>
