<script lang="ts" module>
	/** Where the panel's collapsed state is kept, per browser (IMM-3199). */
	export const COLLAPSED_KEY = 'huddle.workflowEditor.inputsCollapsed';

	/** Best effort, as the save journal: a browser that blocks site storage just starts open. */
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
			// Full or blocked: it is open again next time.
		}
	}
</script>

<script lang="ts">
	import { getContext, tick, untrack } from 'svelte';
	import { autosize } from './autosize';
	import { NAMING, type Naming, type Unnamed } from './history';
	import { labelFromName, MAX_INPUT_DESCRIPTION, MAX_INPUT_LABEL, MAX_INPUTS, nameProblem, newInput, type InputDraft } from './inputs';

	/**
	 * The workflow's inputs, listed discreetly on the side of the new editor (IMM-3199, owner 2026-12-11). Each input
	 * reads and behaves like an output field of a step (Outcomes.svelte): its name is edited in place (Enter or leaving
	 * saves, Escape cancels, a name another input has or the server would refuse turns red and stays), and hovering,
	 * focusing or tapping it shows a small toolbar: its label, Required, its description, remove. A "+ Input" ghost adds
	 * one, required, and starts naming it. An input no step's prompt mentions is dimmed as unused; it is never removed
	 * for that, as a calling workflow's for-each may pass it.
	 *
	 * Beside the graph it collapses to a narrow rail, remembered per browser; on a phone the page shows it as a sheet
	 * and passes `collapsible={false}`. Read-only shows the inputs with nothing to edit.
	 */
	let {
		inputs,
		used,
		onchange,
		readonly = false,
		collapsible = true,
		placeholders = new Set(),
		note = ''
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
		collapsible?: boolean;
	} = $props();

	type Part = 'name' | 'label' | 'description';
	let editing: { part: Part; id: string } | null = $state(null);
	/** The input last pressed: its toolbar stays open until a press lands outside the panel (as Outcomes, IMM-3187). */
	let selected: string | null = $state(null);
	let collapsed = $state(untrack(() => collapsible) && readCollapsed());
	let root: HTMLElement | undefined = $state();
	let draft = $state('');
	/** Why the name being edited was refused: the field turns red and this is its accessible description. */
	let clash = $state('');
	let field: HTMLInputElement | HTMLTextAreaElement | undefined = $state();
	const uid = $props.id();

	/** Pressing a toolbar button or the ghost keeps focus where it is, so a name being edited does not save under the press. */
	const keepFocus = (e: PointerEvent) => e.preventDefault();

	function outside(e: PointerEvent) {
		if (root && e.target instanceof Node && !root.contains(e.target)) selected = null;
	}

	const nameOf = (i: InputDraft) => i.name || 'Unnamed input';
	const labelOf = (i: InputDraft) => i.label.trim() || labelFromName(i.name);
	const isEditing = (part: Part, id: string) => editing?.part === part && editing.id === id;
	const full = $derived(inputs.length >= MAX_INPUTS);

	function toggle() {
		collapsed = !collapsed;
		storeCollapsed(collapsed);
	}

	async function edit(part: Part, i: InputDraft) {
		if (readonly) return;
		// IMM-3201: the Label and Description buttons keep focus: what was being edited is finished first, not left half done.
		if (editing && !isEditing(part, i.id)) commit(true);
		if (!inputs.some((x) => x.id === i.id)) return;
		i = inputs.find((x) => x.id === i.id)!;
		draft = part === 'name' ? i.name : part === 'label' ? labelOf(i) : i.description;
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
			const name = draft.trim();
			clash = name === '' ? '' : nameProblem(inputs, id, name, cur.name === '' ? undefined : placeholders);
			if (clash) {
				if (leaving) cancel();
				return;
			}
			editing = null;
			// One that never got a name is dropped; a named one keeps its name when emptied.
			if (name === '') {
				if (cur.name === '') send(without(id), 'drop');
				return;
			}
			if (name === cur.name) return;
			// The label follows the name until it is set to something else.
			const label = cur.label.trim() === '' || cur.label === labelFromName(cur.name) ? labelFromName(name) : cur.label;
			send(update(id, { name, label }), undefined, cur.name === '' ? undefined : { from: cur.name, to: name });
			return;
		}
		editing = null;
		if (part === 'label') {
			// An emptied label is the name's again: the server needs one.
			const label = draft.trim().slice(0, MAX_INPUT_LABEL) || labelFromName(cur.name);
			if (label !== cur.label) send(update(id, { label }));
			return;
		}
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
			// IMM-3199: the Escape cancels the edit only; the phone's sheet around the panel stays open.
			e.preventDefault();
			e.stopPropagation();
			cancel();
		}
	}

	function descriptionKey(e: KeyboardEvent) {
		// Enter adds a line, as in a prompt; Ctrl or Cmd with Enter saves, as does leaving the field.
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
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

<aside class="inputs-panel" class:collapsed class:sheet={!collapsible} aria-label="Inputs" data-testid="inputs-panel" bind:this={root}>
	{#if collapsed}
		<button type="button" class="rail" aria-expanded="false" aria-label="Show inputs ({inputs.length})" onclick={toggle}>
			<span class="rail-label">Inputs</span>
			<span class="count">{inputs.length}</span>
		</button>
	{:else}
		<header class="panel-head">
			<h2>Inputs</h2>
			<span class="count" aria-hidden="true">{inputs.length}</span>
			{#if collapsible}
				<button type="button" class="collapse" aria-expanded="true" aria-label="Collapse inputs" onclick={toggle}>
					<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M6 4l4 4-4 4" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
				</button>
			{/if}
		</header>
		{#if inputs.length === 0 && readonly}
			<p class="empty">No inputs.</p>
		{/if}
		{#if inputs.length > 0}
			<ul class="list" aria-label="Workflow inputs">
				{#each inputs as i (i.id)}
					{@const unused = i.name !== '' && !used.has(i.name)}
					<li class="input" class:selected={selected === i.id} class:unused data-testid="input-row" onpointerdown={() => (selected = i.id)}>
						<div class="line">
							{#if readonly}
								<span class="name text">{nameOf(i)}</span>
							{:else if isEditing('name', i.id)}
								<input bind:this={field} bind:value={draft} class="name edit" size={Math.max(8, draft.length + 1)} maxlength="60" autocapitalize="none" autocomplete="off" spellcheck="false" aria-label="Input name" aria-invalid={clash !== ''} aria-describedby="{uid}-clash" placeholder="name" oninput={() => (clash = '')} onkeydown={key} onblur={() => commit(true)} />
								<span id="{uid}-clash" class="visually-hidden" aria-live="polite">{clash}</span>
							{:else}
								<button type="button" class="name editable" class:unset={!i.name} aria-label="Edit input name: {nameOf(i)}" onclick={() => edit('name', i)}>{nameOf(i)}</button>
							{/if}
							{#if i.required}<span class="mark" title="Required">required</span>{/if}
							{#if unused}<span class="mark unused-mark" title="No step's prompt uses this input">unused</span>{/if}
						</div>
						{#if isEditing('label', i.id)}
							<input bind:this={field} bind:value={draft} class="label edit" maxlength={MAX_INPUT_LABEL} aria-label="Input label" placeholder={labelFromName(i.name)} onkeydown={key} onblur={() => commit()} />
						{:else if i.name}
							<span class="label text">{labelOf(i)}</span>
						{/if}
						{#if isEditing('description', i.id)}
							<textarea bind:this={field} bind:value={draft} class="description edit" rows="1" maxlength={MAX_INPUT_DESCRIPTION} aria-label="Input description" placeholder="Help for whoever starts a run" use:autosize onkeydown={descriptionKey} onblur={() => commit()}></textarea>
						{:else if i.description}
							<p class="description text">{i.description}</p>
						{/if}
						{#if !readonly}
							<div class="tools" role="toolbar" aria-label="Input {nameOf(i)}">
								<button type="button" class="tool" onpointerdown={keepFocus} aria-label="Edit label of {nameOf(i)}" onclick={() => edit('label', i)}>Label</button>
								<button type="button" class="tool" onpointerdown={keepFocus} aria-pressed={i.required} aria-label="Required: {nameOf(i)}" onclick={() => toggleRequired(i.id)}>Required</button>
								<button type="button" class="tool" onpointerdown={keepFocus} aria-label="Edit description of {nameOf(i)}" onclick={() => edit('description', i)}>Description</button>
								<button type="button" class="tool remove" onpointerdown={keepFocus} aria-label="Remove input {nameOf(i)}" onclick={() => remove(i.id)}>
									<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
								</button>
							</div>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
		{#if !readonly}
			<button type="button" class="ghost" onpointerdown={keepFocus} disabled={full} aria-label="Add an input" title={full ? `A workflow takes at most ${MAX_INPUTS} inputs` : undefined} onclick={addInput}>+ Input</button>
			{#if full}<p class="note">A workflow takes at most {MAX_INPUTS} inputs.</p>{/if}
		{/if}
		{#if note}<p class="note" role="status" data-testid="inputs-note">{note}</p>{/if}
	{/if}
</aside>

<style>
	/* The input colour (--wf-input) may be set by a theme; green (Start's colour, where inputs enter) by default. The look follows an output field's. */
	.inputs-panel {
		box-sizing: border-box;
		display: flex;
		flex-direction: column;
		gap: 0.25rem;
		width: 15rem;
		min-width: 0;
		max-height: 100%;
		padding: 0.5rem;
		overflow: auto;
		border-left: 1px solid var(--divider);
		background: var(--surface-raised);
		color: var(--ink);
		font-size: var(--text-s);
	}

	.inputs-panel.collapsed {
		width: auto;
		padding: 0;
	}

	/* On a phone the sheet is as wide as the screen. */
	.inputs-panel.sheet {
		width: 100%;
		border-left: 0;
	}

	.rail {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 0.5rem;
		height: 100%;
		min-width: 2rem;
		padding: 0.75rem 0.25rem;
		border: 0;
		background: transparent;
		color: var(--ink-dim);
		font: inherit;
		cursor: pointer;
	}

	.rail:hover,
	.rail:focus-visible {
		background: var(--hover);
		color: var(--ink);
	}

	.rail-label {
		writing-mode: vertical-rl;
		font-weight: var(--font-semibold);
	}

	.panel-head {
		display: flex;
		align-items: center;
		gap: 0.375rem;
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
		gap: 0.25rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.input {
		position: relative;
		display: grid;
		gap: 0.0625rem;
		min-width: 0;
	}

	/* Unused: no step's prompt mentions it. Dimmed, its toolbar still whole. */
	.input.unused .line,
	.input.unused .label,
	.input.unused .description {
		opacity: 0.6;
	}

	.line {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem;
		min-width: 0;
	}

	.name {
		color: var(--wf-input, var(--tone-green));
		font-family: var(--font-mono);
		font-weight: var(--font-semibold);
	}

	.mark {
		color: var(--ink-dim);
		font-size: 0.8em;
		white-space: nowrap;
	}

	.unused-mark {
		font-style: italic;
	}

	.label.text,
	.description.text {
		margin: 0;
		padding: 0 0.25rem;
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.description.text {
		font-size: 0.9em;
		white-space: pre-wrap;
	}

	.editable,
	.edit {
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

	.text {
		padding: 0.1rem 0.25rem;
		overflow-wrap: anywhere;
	}

	.editable.unset {
		color: var(--ink-dim);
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
		color: var(--ink);
	}

	textarea.edit {
		width: 100%;
		resize: none;
		field-sizing: content;
	}

	/* A name refused (IMM-3199, as Outcomes): red, with the reason only for a screen reader. */
	.edit[aria-invalid='true'] {
		border-color: var(--red);
		color: var(--red);
	}

	/* The toolbar floats below the input, shown on hover, focus or a tap. */
	.tools {
		position: absolute;
		top: calc(100% + 0.125rem);
		left: 0;
		z-index: 3;
		display: flex;
		flex-wrap: wrap;
		gap: 0.125rem;
		padding: 0.125rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 2px 8px var(--shadow);
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
	}

	/* A bridge over the gap between the input and its toolbar, so moving down to it keeps the input hovered. */
	.tools::after {
		content: '';
		position: absolute;
		bottom: 100%;
		left: 0;
		right: 0;
		height: 0.25rem;
	}

	.input.selected .tools,
	.input:hover .tools,
	.input:focus-within .tools {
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
		color: var(--ink);
		font: inherit;
		font-size: 0.85em;
		cursor: pointer;
	}

	.tool:hover,
	.tool:focus-visible {
		background: var(--hover);
	}

	.tool[aria-pressed='true'] {
		background: color-mix(in srgb, var(--wf-input, var(--tone-green)) 18%, transparent);
		color: var(--wf-input, var(--tone-green));
		font-weight: var(--font-semibold);
	}

	.tool.remove:hover,
	.tool.remove:focus-visible {
		color: var(--red);
	}

	.ghost {
		align-self: flex-start;
		padding: 0.05rem 0.25rem;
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

	.ghost:disabled {
		color: var(--ink-dim);
		cursor: not-allowed;
	}
</style>
