<script lang="ts">
	import { onMount, tick } from 'svelte';
	import { FIELD_TYPES } from '$lib/api/outputFields';
	import { newField, type OutputFieldDraft } from './flow';

	/**
	 * A step's structured output (IMM-3184): a node attached under the step,
	 * listing the fields the step must return. A field's label is edited in
	 * place like a step's title; its type is a small picker; a field's remove
	 * and the node's remove (back to a step that just succeeds or fails) show on
	 * hover or focus.
	 */
	let { stepTitle, fields, onchange }: { stepTitle: string; fields: OutputFieldDraft[]; onchange: (fields: OutputFieldDraft[] | null) => void } = $props();

	let editing: string | null = $state(null);
	let draft = $state('');
	let inputs: Record<string, HTMLInputElement | undefined> = $state({});

	async function edit(f: OutputFieldDraft) {
		draft = f.label;
		editing = f.id;
		await tick();
		inputs[f.id]?.focus();
		inputs[f.id]?.select();
	}

	function commit() {
		if (editing === null) return;
		const id = editing;
		editing = null;
		const label = draft.trim();
		if (label !== fields.find((f) => f.id === id)?.label) onchange(fields.map((f) => (f.id === id ? { ...f, label } : f)));
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			editing = null;
		}
	}

	async function add() {
		const f = newField();
		onchange([...fields, f]);
		await tick();
		edit(f);
	}

	function remove(id: string) {
		const left = fields.filter((f) => f.id !== id);
		onchange(left.length > 0 ? left : null);
	}

	// A step just made a structured output step has one unnamed field: start naming it.
	onMount(() => {
		if (fields.length === 1 && fields[0].label === '') edit(fields[0]);
	});

	function retype(id: string, type: string) {
		onchange(fields.map((f) => (f.id === id ? { ...f, type: type as OutputFieldDraft['type'] } : f)));
	}
</script>

<section class="output" aria-label="Structured output of {stepTitle}" data-testid="output-node">
	<header>
		<span class="heading">Structured output</span>
		<button type="button" class="icon remove-output" aria-label="Remove structured output from {stepTitle}" onclick={() => onchange(null)}>
			<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
		</button>
	</header>
	<ul class="fields">
		{#each fields as f (f.id)}
			<li class="field" data-testid="output-field">
				{#if editing === f.id}
					<input bind:this={inputs[f.id]} bind:value={draft} class="label input" aria-label="Field name" placeholder="Field name" onkeydown={key} onblur={commit} />
				{:else}
					<button type="button" class="label editable" class:unset={!f.label} aria-label="Edit field name: {f.label || 'Untitled field'}" onclick={() => edit(f)}>{f.label || 'Untitled field'}</button>
				{/if}
				<select class="type" aria-label="Type of {f.label || 'Untitled field'}" value={f.type} onchange={(e) => retype(f.id, e.currentTarget.value)}>
					{#each FIELD_TYPES as t (t.value)}<option value={t.value}>{t.label}</option>{/each}
				</select>
				<button type="button" class="icon remove-field" aria-label="Remove field {f.label || 'Untitled field'}" onclick={() => remove(f.id)}>
					<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
				</button>
			</li>
		{/each}
	</ul>
	<button type="button" class="add-field" onclick={add}>+ Add field</button>
</section>

<style>
	/* The output colour (--wf-output) is set by the graph; amber by default. */
	.output {
		position: relative;
		box-sizing: border-box;
		width: 100%;
		margin-top: 0.75rem;
		padding: 0.5rem 0.5rem 0.375rem 0.75rem;
		border: 1px solid color-mix(in srgb, var(--wf-output, var(--tone-amber)) 45%, transparent);
		border-left: 4px solid var(--wf-output, var(--tone-amber));
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 7%, var(--page));
		color: var(--ink);
	}

	/* The short line joining the output to its step. */
	.output::before {
		content: '';
		position: absolute;
		left: 50%;
		bottom: 100%;
		height: 0.75rem;
		border-left: 2px dotted var(--wf-output, var(--tone-amber));
		transform: translateX(-1px);
	}

	header {
		display: flex;
		align-items: center;
		justify-content: space-between;
	}

	.heading {
		color: var(--wf-output, var(--tone-amber));
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
	}

	.fields {
		display: grid;
		gap: 0.125rem;
		margin: 0.25rem 0;
		padding: 0;
		list-style: none;
	}

	.field {
		display: grid;
		grid-template-columns: minmax(0, 1fr) auto 1.5rem;
		align-items: center;
		gap: 0.375rem;
		font-size: var(--text-s);
	}

	.editable,
	.input {
		box-sizing: border-box;
		width: 100%;
		margin: 0;
		padding: 0.2rem 0.375rem;
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		overflow-wrap: anywhere;
	}

	.editable {
		cursor: text;
	}

	.editable.unset {
		color: var(--ink-dim);
	}

	.editable:hover,
	.editable:focus-visible {
		border-color: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 55%, transparent);
		outline: none;
	}

	.input {
		border-color: var(--wf-output, var(--tone-amber));
		background: var(--page);
	}

	.type {
		padding: 0.15rem 0.25rem;
		border: 1px solid color-mix(in srgb, var(--wf-output, var(--tone-amber)) 35%, transparent);
		border-radius: 999px;
		background: var(--page);
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		font-size: 0.8em;
		font-weight: var(--font-semibold);
	}

	.icon {
		display: grid;
		place-items: center;
		width: 1.5rem;
		height: 1.5rem;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.icon:hover,
	.icon:focus-visible {
		background: var(--hover);
		color: var(--red);
	}

	/* Removes show on hover or focus, like a step's actions. */
	.remove-field,
	.remove-output {
		opacity: 0;
	}

	.field:hover .remove-field,
	.field:focus-within .remove-field,
	.output:hover .remove-output,
	.output:focus-within .remove-output {
		opacity: 1;
	}

	.add-field {
		padding: 0.2rem 0.375rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.add-field:hover,
	.add-field:focus-visible {
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 12%, transparent);
	}

	@media (hover: none) {
		.remove-field,
		.remove-output {
			opacity: 1;
		}
	}
</style>
