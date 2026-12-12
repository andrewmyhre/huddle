<script lang="ts" module>
	import type { GraphWarning } from '$lib/api/workflowLinks';
	import type { ValueOption } from '$lib/workflowValues';
	import type { OutputDraft } from './outputs';

	/** IMM-3234: one workflow variable as the panel lists it. */
	export interface VariableRow {
		name: string;
		/** The promoting step's editor id, and its title. */
		stepId: string;
		/** IMM-3234: the promoted field's editor id, which keys the row (a name may clash while being edited). */
		fieldId: string;
		step: string;
		/** The field's label. */
		field: string;
		/** The field's description as the server holds it ('' for none). */
		description: string;
		/** The for-each whose body holds the step, or null at the top level. */
		forEach: string | null;
	}

	/** IMM-3246: the workflow's declared outputs, listed under the variables (OutputsList). */
	export interface OutputsHelp {
		list: OutputDraft[];
		sources: ValueOption[];
		problems: (string | null)[];
		warnings?: GraphWarning[];
		onchange: (outputs: OutputDraft[]) => void;
	}

	/** Where the panel's collapsed state is kept, per browser (IMM-3199). IMM-3209: a phone's is not kept, so it never sets the desktop's. */
	export const COLLAPSED_KEY = 'huddle.workflowEditor.inputsCollapsed';

	/** Best effort, as the save journal: a browser that blocks site storage just starts expanded. */
	function storage(): Pick<Storage, 'getItem' | 'setItem' | 'removeItem'> | null {
		try {
			return globalThis.localStorage ?? null;
		} catch {
			return null;
		}
	}

	export function readCollapsed(): boolean {
		try {
			return storage()?.getItem(COLLAPSED_KEY) === '1';
		} catch {
			return false;
		}
	}

	function storeCollapsed(collapsed: boolean) {
		try {
			if (collapsed) storage()?.setItem(COLLAPSED_KEY, '1');
			else storage()?.removeItem(COLLAPSED_KEY);
		} catch {
			// Full or blocked: it is expanded again next time.
		}
	}
</script>

<script lang="ts">
	import { getContext, tick, untrack } from 'svelte';
	import { autosize } from './autosize';
	import { NAMING, type Naming, type Unnamed } from './history';
	import { labelFromName, MAX_INPUT_DESCRIPTION, MAX_INPUTS, nameProblem, newInput, type InputDraft } from './inputs';
	import { isInputName, slugName } from './prompts';
	import { inputClashWords } from './variables';
	import OutputsList from './OutputsList.svelte';


	/**
	 * The workflow's inputs, in the new editor's floating panel (IMM-3199; IMM-3209, owner 2026-12-11). Expanded, each
	 * input shows its name and its description, each edited in place on a click (Enter or leaving saves, Escape cancels; a
	 * description saves on Enter too, Shift+Enter adds a line), a Required checkbox and a small remove shown on
	 * hover, focus or a tap. A name is sanitized as it is committed (IMM-3209: "Customer email" is customer_email; one
	 * another input has or the server would refuse turns red and stays). The name is the only identifier shown: the
	 * label the server needs is set from it on a rename. A "+ Input" ghost adds one, required, and starts naming it. An
	 * input no step's prompt mentions is dimmed as unused; it is never removed for that, as a calling workflow's for-each
	 * may pass it.
	 *
	 * Collapsed (IMM-3209), it lists each input's name on one compact line; the state is remembered per browser. On a
	 * phone (`phone`, IMM-3209, owner 2026-12-11) it starts collapsed to a small pill, "Inputs N" and the toggle with no
	 * names, so it does not cover the graph; the whole pill expands it, and a phone's choice is not remembered. Read-only
	 * shows the inputs with nothing to edit.
	 *
	 * IMM-3234: under the inputs, a Variables heading lists each workflow variable (a step's output promoted on its
	 * card): its name in the inputs' monospace, the step and field it comes from (a press finds the step on the graph),
	 * the field's description and, for a body step, the for-each it belongs to; all read-only. Collapsed, the names
	 * only, as the inputs; none in a phone's pill. An input may not take a variable's name (the server's words).
	 *
	 * IMM-3246: under the variables, the workflow's declared outputs (OutputsList), collapsed and expanded as the inputs.
	 */
	let {
		inputs,
		used,
		onchange,
		readonly = false,
		startCollapsed = false,
		phone = false,
		placeholders = new Set(),
		note = '',
		variables = [],
		onlocate,
		outputs
	}: {
		inputs: InputDraft[];
		/** The input names some step's prompt mentions. */
		used: Set<string>;
		/** IMM-3199: every `{{name}}` the step prompts write: renaming onto one no input declares is refused. */
		placeholders?: Set<string>;
		/** IMM-3199: a short hint shown under the inputs, such as a parent's for-each to update after a rename. */
		note?: string;
		/**
		 * The whole new list; `rename` when a named input took a new name, so the page rewrites the prompts. IMM-3201:
		 * `unnamed` marks an input added and not yet named, or its undoing, so the add and its name are one undo entry.
		 */
		onchange: (inputs: InputDraft[], rename?: { from: string; to: string }, unnamed?: Unnamed) => void;
		readonly?: boolean;
		/** IMM-3209: start collapsed whatever this browser remembers (a phone). */
		startCollapsed?: boolean;
		/** IMM-3209: a phone: starts collapsed to a pill with no names, and the collapsed state is not stored. */
		phone?: boolean;
		/** IMM-3234: the workflow's variables, in flow order. */
		variables?: VariableRow[];
		/** IMM-3234: a variable's step pressed: show it on the graph. */
		onlocate?: (stepId: string) => void;
		/** IMM-3246: the outputs, under the variables; absent, no outputs section. */
		outputs?: OutputsHelp;
	} = $props();

	type Part = 'name' | 'description';
	let editing: { part: Part; id: string } | null = $state(null);
	/** The input last pressed: its remove stays shown until a press lands outside the panel (as Outcomes, IMM-3187). */
	let selected: string | null = $state(null);
	let collapsed = $state(untrack(() => startCollapsed || phone) || readCollapsed());
	/** IMM-3209: collapsed on a phone: the pill, with no list of names. */
	const pill = $derived(phone && collapsed);
	let root: HTMLElement | undefined = $state();
	let draft = $state('');
	/** Why the name being edited was refused: the field turns red and this is its accessible description. */
	let clash = $state('');
	let field: HTMLInputElement | HTMLTextAreaElement | undefined = $state();
	const uid = $props.id();

	/** Pressing Required, remove or the ghost keeps focus where it is, so a name being edited does not save under the press. */
	const keepFocus = (e: PointerEvent) => e.preventDefault();

	function outside(e: PointerEvent) {
		if (root && e.target instanceof Node && !root.contains(e.target)) selected = null;
	}

	const nameOf = (i: InputDraft) => i.name || 'Unnamed input';
	const isEditing = (part: Part, id: string) => editing?.part === part && editing.id === id;
	const full = $derived(inputs.length >= MAX_INPUTS);

	function toggle() {
		collapsed = !collapsed;
		// IMM-3209: a phone always starts collapsed, so collapsing there must not make the desktop start collapsed.
		if (!phone) storeCollapsed(collapsed);
	}

	async function edit(part: Part, i: InputDraft) {
		if (readonly) return;
		// IMM-3201: what was being edited is finished first, not left half done.
		if (editing && !isEditing(part, i.id)) commit(true);
		if (!inputs.some((x) => x.id === i.id)) return;
		i = inputs.find((x) => x.id === i.id)!;
		draft = part === 'name' ? i.name : i.description;
		clash = '';
		selected = i.id;
		editing = { part, id: i.id };
		await tick();
		field?.focus();
		if (part === 'description') field?.setSelectionRange(field.value.length, field.value.length);
		else field?.select();
	}

	/** Add an input, required, and start naming it. The 21st cannot be added. */
	export async function addInput() {
		if (readonly || full) return;
		collapsed = false;
		// IMM-3201: a name being edited is committed first, so it is its own undo entry, not part of this add.
		commit(true);
		const i = newInput();
		send([...inputs, i], 'add');
		await tick();
		await edit('name', i);
	}

	const without = (id: string) => inputs.filter((i) => i.id !== id);
	const update = (id: string, change: Partial<InputDraft>) => inputs.map((i) => (i.id === id ? { ...i, ...change } : i));
	/** IMM-3201: an input added and not yet named: changes to it are part of its add. */
	const blank = (id: string) => inputs.find((i) => i.id === id)?.name === '';
	/** IMM-3201: the page's registry of the name in progress, and whether a change of this panel's own is being sent. */
	const naming = getContext<Naming | undefined>(NAMING);
	let sending = false;

	/** IMM-3201: every change goes through here; `unnamed` marks it as part of an unnamed input's add. */
	function send(next: InputDraft[], unnamed?: Unnamed, rename?: { from: string; to: string }) {
		sending = true;
		try {
			if (unnamed) onchange(next, rename, unnamed);
			else if (rename) onchange(next, rename);
			else onchange(next);
		} finally {
			sending = false;
		}
	}

	/**
	 * IMM-3201: while an added input is named, the page may ask for its name to be finished before another edit (a step
	 * dragged or deleted, a group's mode changed), so the add and its name are one undo entry before that edit. A change
	 * the panel sends itself is not another edit: it finishes its own name first where it must.
	 */
	$effect(() => {
		if (!naming || readonly || editing === null || editing.part !== 'name' || !blank(editing.id)) return;
		return naming.hold(() => {
			if (!sending) commit(true);
		});
	});

	/** IMM-3201: Required on an input: part of the add of the one being named; on another, its name in progress is finished first. */
	function toggleRequired(id: string) {
		if (editing && editing.id !== id) commit(true);
		const cur = inputs.find((i) => i.id === id);
		if (!cur) return;
		send(update(id, { required: !cur.required }), blank(id) ? 'add' : undefined);
	}

	/** IMM-3201: removes an input. The one being edited is cancelled first (dropped if unnamed); another's name in progress is finished first. */
	function remove(id: string) {
		if (editing?.id === id) cancel();
		else commit(true);
		if (!inputs.some((i) => i.id === id)) return;
		send(without(id), blank(id) ? 'drop' : undefined);
	}

	function commit(leaving = false) {
		if (editing === null) return;
		const { part, id } = editing;
		const cur = inputs.find((i) => i.id === id);
		if (!cur) {
			editing = null;
			return;
		}
		if (part === 'name') {
			// IMM-3209: sanitized as the one-tap prompt fix does: "Customer email" is customer_email; nothing left cancels.
			// A name the server already accepts is kept as typed, so a stored `a__b` or `name_` is not renamed by a click.
			const typed = draft.trim();
			const name = isInputName(typed) ? typed : slugName(draft);
			// IMM-3209: text that sanitizes to nothing ("日本語", "!!!") is refused as a clash is, not silently dropped.
			if (name === '' && typed !== '') clash = 'Use letters a to z or digits';
			else clash = name === '' ? '' : nameProblem(inputs, id, name, cur.name === '' ? undefined : placeholders);
			// IMM-3234: nor a variable's name, as the server refuses it.
			const owner = variables.find((v) => v.name === name);
			if (!clash && owner && name !== cur.name) clash = inputClashWords(name, owner.step);
			if (clash) {
				if (leaving) cancel();
				// The refused name as it would be saved, so what clashes is what is shown.
				else if (name !== '') draft = name;
				return;
			}
			editing = null;
			// One left blank: one that never got a name is dropped; a named one keeps its name.
			if (name === '') {
				if (cur.name === '') send(without(id), 'drop');
				return;
			}
			if (name === cur.name) return;
			// IMM-3209: no label in the editor: a new name sets it (the server needs one). A label set by hand elsewhere
			// (the classic editor) is kept until the input is renamed.
			send(update(id, { name, label: labelFromName(name) }), undefined, cur.name === '' ? undefined : { from: cur.name, to: name });
			return;
		}
		editing = null;
		const description = draft.replace(/\s+$/, '').slice(0, MAX_INPUT_DESCRIPTION);
		if (description !== cur.description) send(update(id, { description }));
	}

	function cancel() {
		if (editing === null) return;
		const { part, id } = editing;
		editing = null;
		clash = '';
		if (part === 'name' && inputs.find((i) => i.id === id)?.name === '') send(without(id), 'drop');
	}

	function key(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			// IMM-3199: the Escape cancels the edit only.
			e.preventDefault();
			e.stopPropagation();
			cancel();
		}
	}

	function descriptionKey(e: KeyboardEvent) {
		// IMM-3275: Enter saves, as does leaving the field (Ctrl or Cmd with it too); Shift+Enter adds a line.
		if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			cancel();
		}
	}
</script>

<svelte:window onpointerdown={outside} />

<aside class="inputs-panel" class:collapsed class:pill aria-label="Inputs" data-testid="inputs-panel" bind:this={root}>
	<header class="panel-head">
		<h2>Inputs</h2>
		<span class="count" aria-hidden="true">{inputs.length}</span>
		<button type="button" class="collapse" aria-expanded={!collapsed} aria-controls="{uid}-list" aria-label={collapsed ? `Expand inputs (${inputs.length})` : 'Collapse inputs'} onclick={toggle}>
			<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d={collapsed ? 'M4 6l4 4 4-4' : 'M4 10l4-4 4 4'} stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
		</button>
	</header>
	{#if inputs.length === 0 && (readonly || collapsed) && !pill}
		<p class="empty">No inputs.</p>
	{/if}
	{#if collapsed}
		<!-- IMM-3209: collapsed, one compact line per input: its name; none in a phone's pill. -->
		{#if inputs.length > 0 && !pill}
			<ul id="{uid}-list" class="list compact" aria-label="Workflow inputs">
				{#each inputs as i (i.id)}
					<li class="input" class:unused={i.name !== '' && !used.has(i.name)} data-testid="input-row"><span class="name input-name text">{nameOf(i)}</span></li>
				{/each}
			</ul>
		{/if}
	{:else}
		{#if inputs.length > 0}
			<ul id="{uid}-list" class="list" aria-label="Workflow inputs">
				{#each inputs as i (i.id)}
					{@const unused = i.name !== '' && !used.has(i.name)}
					<li class="input" class:selected={selected === i.id} class:unused data-testid="input-row" onpointerdown={() => (selected = i.id)}>
						<div class="line">
							{#if readonly}
								<span class="name input-name text">{nameOf(i)}</span>
							{:else if isEditing('name', i.id)}
								<input bind:this={field} bind:value={draft} class="name input-name edit" size={Math.max(8, draft.length + 1)} maxlength="60" autocapitalize="none" autocomplete="off" spellcheck="false" aria-label="Input name" aria-invalid={clash !== ''} aria-describedby="{uid}-clash" placeholder="name" oninput={() => (clash = '')} onkeydown={key} onblur={() => commit(true)} />
								<span id="{uid}-clash" class="visually-hidden" aria-live="polite">{clash}</span>
							{:else}
								<button type="button" class="name input-name editable" class:unset={!i.name} aria-label="Edit input name: {nameOf(i)}" onclick={() => edit('name', i)}>{nameOf(i)}</button>
							{/if}
							{#if unused}<span class="mark unused-mark" title="No step's prompt uses this input">unused</span>{/if}
							{#if readonly}
								{#if i.required}<span class="mark">required</span>{/if}
							{:else}
								<!-- IMM-3209: Required is a checkbox on the row; the press keeps focus, so a name being edited does not save under it. -->
								<label class="required" onpointerdown={keepFocus}>
									<input type="checkbox" checked={i.required} aria-label="Required: {nameOf(i)}" onchange={() => toggleRequired(i.id)} />
									<span aria-hidden="true">Required</span>
								</label>
								<button type="button" class="remove" onpointerdown={keepFocus} aria-label="Remove input {nameOf(i)}" onclick={() => remove(i.id)}>
									<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
								</button>
							{/if}
						</div>
						{#if readonly}
							{#if i.description}<p class="description text">{i.description}</p>{/if}
						{:else if isEditing('description', i.id)}
							<textarea bind:this={field} bind:value={draft} class="description edit" rows="1" maxlength={MAX_INPUT_DESCRIPTION} aria-label="Input description" placeholder="Help for whoever starts a run" use:autosize onkeydown={descriptionKey} onblur={() => commit()}></textarea>
						{:else}
							<button type="button" class="description editable" class:unset={!i.description} aria-label="Edit description of {nameOf(i)}" onclick={() => edit('description', i)}>{i.description || 'Add a description'}</button>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
		{#if !readonly}
			<button type="button" class="ghost" onpointerdown={keepFocus} disabled={full} aria-label="Add an input" title={full ? `A workflow takes at most ${MAX_INPUTS} inputs` : undefined} onclick={addInput}>+ Input</button>
			{#if full}<p class="note">A workflow takes at most {MAX_INPUTS} inputs.</p>{/if}
		{/if}
	{/if}
	{#if note}<p class="note" role="status" data-testid="inputs-note">{note}</p>{/if}
	{#if !pill && (variables.length > 0 || !collapsed)}
		<!-- IMM-3234: the workflow's variables, read-only, under the inputs. -->
		<section class="variables" aria-labelledby="{uid}-vars" data-testid="variables-list">
			<h2 id="{uid}-vars" class="vars-head">Variables <span class="count" aria-hidden="true">{variables.length}</span></h2>
			{#if variables.length === 0}
				<p class="empty">No variables. Make a step’s output a variable to read it in later steps as {`{{name}}`}.</p>
			{:else if collapsed}
				<ul class="list compact" aria-label="Workflow variables">
					{#each variables as v (v.fieldId)}
						<li class="input" data-testid="variable-row"><span class="name input-name var-name text">{v.name}</span></li>
					{/each}
				</ul>
			{:else}
				<ul class="list" aria-label="Workflow variables">
					{#each variables as v (v.fieldId)}
						<li class="input" data-testid="variable-row">
							<div class="line"><span class="name input-name var-name text">{v.name}</span></div>
							<button type="button" class="var-source" aria-label="Show step {v.step}, where {v.name} comes from" onclick={() => onlocate?.(v.stepId)}>
								from {v.step} · {v.field}
							</button>
							{#if v.forEach}<p class="mark var-scope">in the body of {v.forEach}</p>{/if}
							{#if v.description}<p class="description text">{v.description}</p>{/if}
						</li>
					{/each}
				</ul>
			{/if}
		</section>
	{/if}
	{#if outputs && !pill && (outputs.list.length > 0 || !collapsed)}
		<!-- IMM-3246: the workflow's declared outputs, under the variables. -->
		<OutputsList outputs={outputs.list} sources={outputs.sources} problems={outputs.problems} warnings={outputs.warnings} {collapsed} {readonly} onchange={outputs.onchange} />
	{/if}
</aside>

<style>
	/* The input colour (--wf-input) may be set by a theme; green (Start's colour, where inputs enter) by default. The
	   look follows an output field's. IMM-3209: the page's floating panel draws the border and the shadow. */
	.inputs-panel {
		box-sizing: border-box;
		display: flex;
		flex-direction: column;
		gap: 0.1875rem;
		width: 18rem;
		max-width: 100%;
		min-width: 0;
		min-height: 0;
		padding: 0.1875rem 0.375rem 0.375rem;
		overflow: auto;
		background: var(--surface-raised);
		color: var(--ink);
		font-size: var(--text-s);
	}

	/* IMM-3209: collapsed, only as wide as its names need, within reason. */
	.inputs-panel.collapsed {
		width: auto;
		min-width: 9rem;
		max-width: 14rem;
	}

	.panel-head {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
	}

	/* IMM-3209: a phone's pill: one short line, and a tap anywhere on it expands it. */
	.inputs-panel.pill {
		min-width: 0;
		padding: 0.1875rem 0.375rem;
	}

	.pill .panel-head {
		position: relative;
	}

	.pill .collapse::after {
		content: '';
		position: absolute;
		inset: 0;
	}

	h2 {
		margin: 0;
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
	}

	.count {
		color: var(--ink-dim);
		font-size: 0.85em;
	}

	.collapse {
		display: grid;
		place-items: center;
		width: 1.5rem;
		height: 1.5rem;
		margin-left: auto;
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.collapse:hover,
	.collapse:focus-visible {
		background: var(--hover);
		color: var(--ink);
	}

	.empty,
	.note {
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

	.input {
		display: grid;
		gap: 0.0625rem;
		min-width: 0;
	}

	/* Unused: no step's prompt mentions it. Dimmed, its controls still whole. */
	.input.unused .name,
	.input.unused .mark,
	.input.unused .description {
		opacity: 0.6;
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
		color: var(--ink-dim);
		font-size: 0.8em;
		white-space: nowrap;
	}

	.unused-mark {
		font-style: italic;
	}

	.description.text {
		margin: 0;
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

	.text {
		padding: 0.1rem 0.1875rem;
		overflow-wrap: anywhere;
	}

	.editable.unset {
		color: var(--ink-dim);
	}

	/* IMM-3209 (owner 2026-12-11): an input's name looks the same collapsed, expanded, editing and read-only: monospace,
	   semibold, green. After .editable and .edit, whose `font: inherit` would otherwise win. */
	.input-name {
		color: var(--wf-input, var(--tone-green));
		font-family: var(--font-mono);
		font-size: 1em;
		font-weight: var(--font-semibold);
	}

	.description.editable {
		color: var(--ink-dim);
		font-size: 0.9em;
		white-space: pre-wrap;
	}

	/* IMM-3209: the muted prompt of an input with no description. */
	.description.editable.unset {
		font-style: italic;
		opacity: 0.7;
	}

	.editable:hover,
	.editable:focus-visible {
		border-color: color-mix(in srgb, var(--wf-input, var(--tone-green)) 60%, transparent);
		outline: none;
	}

	.edit {
		min-width: 4rem;
		border-color: var(--wf-input, var(--tone-green));
		background: var(--page);
		color: var(--ink);
	}

	input.name.edit {
		field-sizing: content;
		max-width: 100%;
		color: var(--ink);
	}

	textarea.edit {
		width: 100%;
		resize: none;
		field-sizing: content;
		font-size: 0.9em;
	}

	/* A name refused (IMM-3199, as Outcomes): red, with the reason only for a screen reader. */
	.edit[aria-invalid='true'] {
		border-color: var(--red);
		color: var(--red);
	}

	/* IMM-3209: Required, a checkbox on the row. */
	.required {
		display: inline-flex;
		align-items: center;
		gap: 0.2rem;
		margin-left: auto;
		color: var(--ink-dim);
		font-size: 0.8em;
		white-space: nowrap;
		cursor: pointer;
	}

	.required input {
		margin: 0;
		accent-color: var(--wf-input, var(--tone-green));
	}

	/* IMM-3209: remove, small, shown on hover, focus or a tap. */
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

	/* Hidden, it takes no press: a first tap on a phone shows it, a second removes. */
	.input.selected .remove,
	.input:hover .remove,
	.input:focus-within .remove {
		opacity: 1;
		pointer-events: auto;
	}

	.remove:hover,
	.remove:focus-visible {
		background: var(--hover);
		color: var(--red);
	}

	.ghost {
		align-self: flex-start;
		padding: 0.05rem 0.1875rem;
		border: 1px dashed transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--wf-input, var(--tone-green));
		font: inherit;
		font-size: 0.85em;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.ghost:hover:not(:disabled),
	.ghost:focus-visible {
		border-color: color-mix(in srgb, var(--wf-input, var(--tone-green)) 60%, transparent);
		outline: none;
	}

	/* IMM-3234: the variables, under the inputs: names in the inputs' monospace, in the variable colour. */
	.variables {
		display: grid;
		gap: 0.1875rem;
		margin-top: 0.1875rem;
		padding-top: var(--space-xxs);
		border-top: 1px solid var(--divider);
	}

	.vars-head {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
	}

	.input-name.var-name {
		color: var(--wf-variable);
	}

	.var-source {
		justify-self: start;
		margin: 0;
		padding: 0.05rem 0.1875rem;
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		font: inherit;
		font-size: 0.9em;
		text-align: left;
		overflow-wrap: anywhere;
		cursor: pointer;
	}

	.var-source:hover,
	.var-source:focus-visible {
		border-color: color-mix(in srgb, var(--wf-variable) 60%, transparent);
		color: var(--ink);
		outline: none;
	}

	.var-scope {
		margin: 0;
		padding: 0 0.1875rem;
	}

	@media (pointer: coarse) {
		.var-source {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}
	}

	.ghost:disabled {
		color: var(--ink-dim);
		cursor: not-allowed;
	}
</style>
