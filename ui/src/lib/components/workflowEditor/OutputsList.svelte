<script lang="ts">
	import { tick } from 'svelte';
	import type { GraphWarning } from '$lib/api/workflowLinks';
	import { isOutputName, MAX_OUTPUT_DESCRIPTION, MAX_WORKFLOW_OUTPUTS } from '$lib/api/workflowOutputs';
	import { typeWords, type ValueOption } from '$lib/workflowValues';
	import ValuePicker from '$lib/components/ValuePicker.svelte';
	import { autosize } from './autosize';
	import { labelFromName } from './inputs';
	import { newOutput, outputWarning, type OutputDraft } from './outputs';
	import { slugName } from './prompts';

	/**
	 * IMM-3246: the workflow's declared outputs (IMM-3177), in the floating panel under the inputs and variables. As an
	 * input, each shows its name and description, edited in place on a click (Enter or leaving saves, Escape cancels;
	 * a description saves on Enter too, Shift+Enter adds a line), and a small remove; under them, where it is taken from, chosen from
	 * the top-level steps' answers and fields (never typed), with its type. A name is sanitized as it is committed and
	 * one another output has turns red and stays. What stops an output saving is said under it in the shared rules'
	 * words, and the server's `missing_output_source` warning while it still applies. "+ Output" adds one (at most 20)
	 * and starts naming it. Collapsed, the names only; read-only, nothing to edit.
	 */
	let {
		outputs,
		sources,
		problems,
		warnings = [],
		collapsed = false,
		readonly = false,
		onchange
	}: {
		outputs: OutputDraft[];
		/** What an output may be taken from (outputSources). */
		sources: ValueOption[];
		/** Each output's problem, or null, in order (outputProblems). */
		problems: (string | null)[];
		/** The links read's warnings, for `missing_output_source`. */
		warnings?: GraphWarning[];
		collapsed?: boolean;
		readonly?: boolean;
		/** The whole new list. */
		onchange: (outputs: OutputDraft[]) => void;
	} = $props();

	type Part = 'name' | 'description';
	let editing: { part: Part; id: string } | null = $state(null);
	let selected: string | null = $state(null);
	let draft = $state('');
	let clash = $state('');
	let field: HTMLInputElement | HTMLTextAreaElement | undefined = $state();
	const uid = $props.id();
	const full = $derived(outputs.length >= MAX_WORKFLOW_OUTPUTS);
	const isEditing = (part: Part, id: string) => editing?.part === part && editing.id === id;
	const keepFocus = (e: PointerEvent) => e.preventDefault();
	const update = (id: string, change: Partial<OutputDraft>) => outputs.map((o) => (o.id === id ? { ...o, ...change } : o));
	const typeOf = (from: string) => sources.find((s) => s.path === from)?.type;

	async function edit(part: Part, o: OutputDraft) {
		if (readonly) return;
		if (editing && !isEditing(part, o.id)) commit();
		draft = part === 'name' ? o.name : o.description;
		clash = '';
		selected = o.id;
		editing = { part, id: o.id };
		await tick();
		field?.focus();
		if (part === 'description') field?.setSelectionRange(field.value.length, field.value.length);
		else field?.select();
	}

	async function add() {
		if (readonly || full) return;
		commit();
		const o = newOutput(outputs);
		onchange([...outputs, o]);
		await tick();
		await edit('name', o);
	}

	function remove(id: string) {
		if (editing?.id === id) cancel();
		else commit();
		onchange(outputs.filter((o) => o.id !== id));
	}

	function commit() {
		if (editing === null) return;
		const { part, id } = editing;
		const cur = outputs.find((o) => o.id === id);
		if (!cur) {
			editing = null;
			return;
		}
		if (part === 'name') {
			// As an input's: a name the server takes is kept as typed, anything else sanitized; nothing left cancels.
			const typed = draft.trim();
			const name = isOutputName(typed) ? typed : slugName(draft);
			if (name === '' && typed !== '') clash = 'Use letters a to z or digits';
			else if (name !== cur.name && outputs.some((o) => o.id !== id && o.name === name)) clash = `Another output is already called ${name}.`;
			else clash = '';
			if (clash) {
				if (name !== '') draft = name;
				return;
			}
			editing = null;
			if (name === '' || name === cur.name) return;
			onchange(update(id, { name, label: labelFromName(name) }));
			return;
		}
		editing = null;
		const description = draft.replace(/\s+$/, '').slice(0, MAX_OUTPUT_DESCRIPTION);
		if (description !== cur.description) onchange(update(id, { description }));
	}

	function cancel() {
		editing = null;
		clash = '';
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			cancel();
		}
	}

	function descriptionKey(e: KeyboardEvent) {
		if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			cancel();
		}
	}

	/** A name left with a clash is given up when focus leaves, so the panel never keeps a refused name. */
	function leaveName() {
		commit();
		if (clash) cancel();
	}
</script>

<section class="outputs" aria-labelledby="{uid}-head" data-testid="outputs-list">
	<h2 id="{uid}-head" class="outputs-head">Outputs <span class="count" aria-hidden="true">{outputs.length}</span></h2>
	{#if outputs.length === 0}
		<p class="empty">No outputs. Without any, a run’s output is that of its last step.</p>
	{:else if collapsed}
		<ul class="list compact" aria-label="Workflow outputs">
			{#each outputs as o (o.id)}
				<li class="output" data-testid="output-row"><span class="name output-name text">{o.name}</span></li>
			{/each}
		</ul>
	{:else}
		<ul class="list" aria-label="Workflow outputs">
			{#each outputs as o, i (o.id)}
				{@const problem = problems[i] ?? null}
				{@const warning = outputWarning(warnings, o)}
				{@const type = typeOf(o.from)}
				<li class="output" class:selected={selected === o.id} data-testid="output-row" onpointerdown={() => (selected = o.id)}>
					<div class="line">
						{#if readonly}
							<span class="name output-name text">{o.name}</span>
						{:else if isEditing('name', o.id)}
							<input bind:this={field} bind:value={draft} class="name output-name edit" size={Math.max(8, draft.length + 1)} maxlength="60" autocapitalize="none" autocomplete="off" spellcheck="false" aria-label="Output name" aria-invalid={clash !== ''} aria-describedby="{uid}-clash" placeholder="name" oninput={() => (clash = '')} onkeydown={key} onblur={leaveName} />
							<span id="{uid}-clash" class="visually-hidden" aria-live="polite">{clash}</span>
						{:else}
							<button type="button" class="name output-name editable" aria-label="Edit output name: {o.name}" onclick={() => edit('name', o)}>{o.name}</button>
						{/if}
						{#if type}<span class="mark">{typeWords(type)}</span>{/if}
						{#if !readonly}
							<button type="button" class="remove" onpointerdown={keepFocus} aria-label="Remove output {o.name}" onclick={() => remove(o.id)}>
								<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
							</button>
						{/if}
					</div>
					{#if readonly}
						{#if o.description}<p class="description text">{o.description}</p>{/if}
						<p class="source text">from {sources.find((s) => s.path === o.from)?.label ?? o.from}</p>
					{:else}
						{#if isEditing('description', o.id)}
							<textarea bind:this={field} bind:value={draft} class="description edit" rows="1" maxlength={MAX_OUTPUT_DESCRIPTION} aria-label="Output description" placeholder="What a caller gets" use:autosize onkeydown={descriptionKey} onblur={() => commit()}></textarea>
						{:else}
							<button type="button" class="description editable" class:unset={!o.description} aria-label="Edit description of output {o.name}" onclick={() => edit('description', o)}>{o.description || 'Add a description'}</button>
						{/if}
						<div class="source">
							<ValuePicker options={sources} value={o.from} label="Source of output {o.name}" placeholder="Taken from…" describedby={problem ? `${uid}-problem-${o.id}` : undefined} onpick={(s) => onchange(update(o.id, { from: s.path }))} />
						</div>
					{/if}
					{#if problem && !readonly}<p id="{uid}-problem-{o.id}" class="problem" data-testid="output-problem">{problem}</p>{/if}
					{#if warning}<p class="warning" data-testid="output-warning">{warning}</p>{/if}
				</li>
			{/each}
		</ul>
	{/if}
	{#if !readonly && !collapsed}
		<button type="button" class="ghost" onpointerdown={keepFocus} disabled={full} aria-label="Add an output" title={full ? `A workflow declares at most ${MAX_WORKFLOW_OUTPUTS} outputs` : undefined} onclick={add}>+ Output</button>
		{#if full}<p class="empty">A workflow declares at most {MAX_WORKFLOW_OUTPUTS} outputs.</p>{/if}
	{/if}
</section>

<style>
	/* IMM-3246: under the variables, in the inputs panel's look; names in the graph's output colour. */
	.outputs {
		display: grid;
		gap: 0.1875rem;
		margin-top: 0.1875rem;
		padding-top: var(--space-xxs);
		border-top: 1px solid var(--divider);
	}

	.outputs-head {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		margin: 0;
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
	}

	.count {
		color: var(--ink-dim);
		font-size: 0.85em;
	}

	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.list {
		display: grid;
		gap: var(--space-xxs);
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.list.compact {
		gap: 0;
	}

	.list.compact .name {
		display: block;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.output {
		display: grid;
		gap: 0.0625rem;
		min-width: 0;
	}

	.line {
		display: flex;
		align-items: center;
		gap: 0.1875rem;
		min-width: 0;
	}

	.name {
		min-width: 0;
	}

	.mark {
		margin-left: auto;
		color: var(--ink-dim);
		font-size: 0.8em;
		white-space: nowrap;
	}

	.text {
		margin: 0;
		padding: 0.1rem 0.1875rem;
		overflow-wrap: anywhere;
	}

	.description.text,
	.source.text {
		color: var(--ink-dim);
		font-size: 0.9em;
		white-space: pre-wrap;
	}

	.editable,
	.edit {
		box-sizing: border-box;
		min-width: 0;
		margin: 0;
		padding: 0.1rem 0.1875rem;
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

	.output-name {
		color: var(--wf-output, var(--tone-amber));
		font-family: var(--font-mono);
		font-size: 1em;
		font-weight: var(--font-semibold);
	}

	.description.editable {
		color: var(--ink-dim);
		font-size: 0.9em;
		white-space: pre-wrap;
	}

	.description.editable.unset {
		font-style: italic;
		opacity: 0.7;
	}

	.editable:hover,
	.editable:focus-visible {
		border-color: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		outline: none;
	}

	.edit {
		min-width: 4rem;
		border-color: var(--wf-output, var(--tone-amber));
		background: var(--page);
		color: var(--ink);
	}

	input.name.edit {
		field-sizing: content;
		max-width: 100%;
	}

	textarea.edit {
		width: 100%;
		resize: none;
		field-sizing: content;
		font-size: 0.9em;
	}

	.edit[aria-invalid='true'] {
		border-color: var(--red);
		color: var(--red);
	}

	/* The source menu, compact in the panel; a phone's 44px comes back below. */
	.source :global(.value-picker) {
		min-height: 1.75rem;
		font-size: 0.9em;
	}

	.problem,
	.warning {
		margin: 0;
		padding: 0 0.1875rem;
		font-size: 0.85em;
		overflow-wrap: anywhere;
	}

	.problem {
		color: var(--red);
	}

	.warning {
		color: var(--tone-amber);
	}

	.remove {
		display: grid;
		place-items: center;
		flex: none;
		width: 1.25rem;
		height: 1.25rem;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
	}

	.output.selected .remove,
	.output:hover .remove,
	.output:focus-within .remove {
		opacity: 1;
		pointer-events: auto;
	}

	.remove:hover,
	.remove:focus-visible {
		background: var(--hover);
		color: var(--red);
	}

	.ghost {
		justify-self: start;
		padding: 0.05rem 0.1875rem;
		border: 1px dashed transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		font-size: 0.85em;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.ghost:hover:not(:disabled),
	.ghost:focus-visible {
		border-color: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		outline: none;
	}

	.ghost:disabled {
		color: var(--ink-dim);
		cursor: not-allowed;
	}

	/* IMM-3246: 44px touch targets under a coarse pointer. */
	@media (pointer: coarse) {
		.editable,
		.remove,
		.ghost,
		.source :global(.value-picker) {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}
	}
</style>
