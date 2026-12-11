<script lang="ts">
	import { tick } from 'svelte';
	import { autosize } from './autosize';
	import Outcomes from './Outcomes.svelte';
	import { addField as withField, addOutcome as withOutcome, UNTITLED, type StepChange, type StepNode } from './flow';

	/**
	 * One step in the new editor (IMM-3184). Everything is edited in place:
	 * hovering (or focusing) the card shows its actions (more, delete), the
	 * title outlines on hover and turns into a text field on click, and the
	 * prompt does the same as a multi-line field that sizes itself to its text,
	 * and shows its first lines only while it is not being edited. A touch
	 * screen has no hover, so tapping the card selects it and shows the actions
	 * until something outside it is tapped.
	 *
	 * By default a step just does its task and succeeds or fails. A ghost + Field
	 * under it (on hover or tap, or Add a field in its menu) adds a field; its
	 * outputs then sit in a section joined to the card's bottom edge: its
	 * fields, or its outcomes (Add an outcome), each with fields of its own
	 * (IMM-3196).
	 */
	let {
		step,
		onchange,
		ondelete,
		ondragstart,
		onforeach,
		onrepeat,
		readonly = false
	}: {
		step: StepNode;
		onchange: (change: StepChange) => void;
		ondelete: () => void;
		/** A press on the grip: starts a drag at once (a touch screen drags from here, IMM-3184). */
		ondragstart?: (e: PointerEvent) => void;
		/** Fan out over one of its list outputs. */
		onforeach?: (fieldId: string) => void;
		/** Wrap it in a new Repeat container (IMM-3194); unset where it may not repeat. */
		onrepeat?: () => void;
		/** For reading only (IMM-3189): plain text, no actions, no ghost output. */
		readonly?: boolean;
	} = $props();

	let editing: 'title' | 'prompt' | null = $state(null);
	let draft = $state('');
	let menuOpen = $state(false);
	let selected = $state(false);
	let root: HTMLDivElement | undefined = $state();
	let titleInput: HTMLInputElement | undefined = $state();
	let promptInput: HTMLTextAreaElement | undefined = $state();

	async function edit(field: 'title' | 'prompt') {
		if (readonly) return;
		draft = step[field];
		editing = field;
		await tick();
		const el = field === 'title' ? titleInput : promptInput;
		el?.focus();
		el?.setSelectionRange(el.value.length, el.value.length);
	}

	function commit() {
		if (editing === null) return;
		const field = editing;
		editing = null;
		const value = field === 'title' ? draft.trim() || step.title : draft.replace(/\s+$/, '');
		if (value !== step[field]) onchange({ [field]: value });
	}

	function cancel() {
		editing = null;
	}

	function titleKey(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			cancel();
		}
	}

	function promptKey(e: KeyboardEvent) {
		// Enter adds a line; Ctrl or Cmd with Enter saves, as does leaving the field.
		if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
			e.preventDefault();
			commit();
		} else if (e.key === 'Escape') {
			e.preventDefault();
			cancel();
		}
	}

	function menuKey(e: KeyboardEvent) {
		if (e.key === 'Escape') menuOpen = false;
	}

	/** Pressing an action or the ghost keeps focus where it is, so saving a field being edited does not shift the layout under the press. */
	const keepFocus = (e: PointerEvent) => e.preventDefault();

	/** A press outside the card deselects it and closes its menu. */
	function outside(e: PointerEvent) {
		if (root && e.target instanceof Node && !root.contains(e.target)) {
			selected = false;
			menuOpen = false;
		}
	}

	const empty = $derived(step.prompt.trim() === '');

	let outputs: Outcomes | undefined = $state();
	const hasOutputs = $derived(step.outcomes.length > 0);

	/** Add a field (to the last outcome, or the implicit one) and start naming it. */
	function addField() {
		menuOpen = false;
		if (outputs) outputs.addField();
		else onchange({ outcomes: withField([], null) });
	}

	/** Add an outcome and start naming it (IMM-3196). */
	function addOutcome() {
		menuOpen = false;
		if (outputs) outputs.addOutcome();
		else onchange({ outcomes: withOutcome([]) });
	}

	/** IMM-3194: wrap the step in a Repeat. */
	function repeat() {
		menuOpen = false;
		onrepeat?.();
	}

	function removeOutputs() {
		menuOpen = false;
		onchange({ outcomes: [] });
	}
</script>

<svelte:window onpointerdown={outside} />

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="step" class:active={selected || editing !== null || menuOpen} bind:this={root} onpointerdown={() => (selected = true)}>
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="card" class:empty class:joined={hasOutputs} class:active={selected || editing !== null || menuOpen} data-testid="step-card" onkeydown={menuKey} onpointerdown={() => (selected = true)}>
	{#if !readonly}
	<div class="actions" data-testid="step-actions">
		{#if ondragstart}
			<button type="button" class="icon grip" aria-label="Drag {step.title} to group or move it" onpointerdown={ondragstart}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="6" cy="4" r="1.3" /><circle cx="10" cy="4" r="1.3" /><circle cx="6" cy="8" r="1.3" /><circle cx="10" cy="8" r="1.3" /><circle cx="6" cy="12" r="1.3" /><circle cx="10" cy="12" r="1.3" /></svg>
			</button>
		{/if}
		<div class="menu-wrap">
			<button type="button" class="icon" onpointerdown={keepFocus} aria-label="More actions for {step.title}" aria-haspopup="menu" aria-expanded={menuOpen} onclick={() => (menuOpen = !menuOpen)}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="3" cy="8" r="1.5" /><circle cx="8" cy="8" r="1.5" /><circle cx="13" cy="8" r="1.5" /></svg>
			</button>
			{#if menuOpen}
				<div class="menu" role="menu" aria-label="More actions">
					<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={addField}>Add a field</button>
					<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={addOutcome}>Add an outcome</button>
					{#if onrepeat}
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={repeat}>Repeat</button>
					{/if}
					{#if hasOutputs}
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={removeOutputs}>Remove all outputs</button>
					{/if}
				</div>
			{/if}
		</div>
		<button type="button" class="icon delete" onpointerdown={keepFocus} aria-label="Delete {step.title}" onclick={ondelete}>
			<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
		</button>
	</div>
	{/if}

	{#if readonly}
	<p class="title text">{step.title || UNTITLED}</p>
	<p class="prompt text" class:placeholder={empty}><span class="clamp" data-testid="prompt-text">{empty ? 'No prompt' : step.prompt}</span></p>
	{:else}
	{#if editing === 'title'}
		<input bind:this={titleInput} bind:value={draft} class="title field" aria-label="Step title" onkeydown={titleKey} onblur={commit} />
	{:else}
		<button type="button" class="title editable" aria-label="Edit title: {step.title}" onclick={() => edit('title')}>{step.title || UNTITLED}</button>
	{/if}

	{#if editing === 'prompt'}
		<textarea bind:this={promptInput} bind:value={draft} class="prompt field" rows="1" aria-label="Step prompt" placeholder="What should this step do?" use:autosize onkeydown={promptKey} onblur={commit}></textarea>
	{:else}
		<button type="button" class="prompt editable" class:placeholder={empty} aria-label={empty ? 'Add a prompt' : 'Edit prompt'} onclick={() => edit('prompt')}><span class="clamp" data-testid="prompt-text">{empty ? 'Add a prompt…' : step.prompt}</span></button>
	{/if}
	{/if}

	{#if !hasOutputs && !readonly}
		<!-- The ghost output node: shown with the actions, it turns the step into a structured output step. -->
		<div class="ghost-wrap">
			<button type="button" class="ghost-output" onpointerdown={keepFocus} aria-label="Add a field to {step.title}" onclick={addField}>+ Field</button>
		</div>
	{/if}
</div>

{#if hasOutputs}
	<Outcomes bind:this={outputs} {readonly} stepTitle={step.title} outcomes={step.outcomes} onchange={(outcomes) => onchange({ outcomes })} {onforeach} />
{/if}
</div>

<style>
	/* A step is as wide as its title and its outputs need, within a minimum and a maximum (set by the graph). */
	.step {
		box-sizing: border-box;
		width: max-content;
		min-width: var(--node-min, 11rem);
		max-width: var(--node-max, 24rem);
	}

	/* A step: a raised card with the step colour down its left edge (--wf-step, set by the graph). */
	.card {
		position: relative;
		display: grid;
		gap: 0.35rem;
		box-sizing: border-box;
		width: auto;
		padding: 0.75rem 0.75rem 0.75rem 0.875rem;
		border: 1px solid var(--divider);
		border-left: 4px solid var(--wf-step, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 1px 2px var(--shadow);
	}

	/* Joined to its outputs below (IMM-3196): square bottom corners, so the two read as one. */
	.card.joined {
		border-bottom-left-radius: 0;
		border-bottom-right-radius: 0;
	}

	/* Not set up yet: dashed, and the colour muted until it has a prompt. */
	.card.empty {
		border-style: dashed;
		border-left-style: solid;
		border-left-color: color-mix(in srgb, var(--wf-step, var(--tone-blue)) 35%, transparent);
		box-shadow: none;
	}

	/* The actions float above the card's top right corner, shown on hover or while anything in the card has focus. */
	.actions {
		position: absolute;
		top: 0;
		right: 0.5rem;
		transform: translateY(-50%);
		z-index: 1;
		display: flex;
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

	.card:hover .actions,
	.card:focus-within .actions,
	.card.active .actions {
		opacity: 1;
		pointer-events: auto;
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

	.menu-wrap {
		position: relative;
	}

	.menu {
		position: absolute;
		top: calc(100% + 0.25rem);
		right: 0;
		z-index: 2;
		min-width: 10rem;
		padding: 0.25rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		box-shadow: 0 6px 20px var(--shadow);
	}

	.menu-item {
		display: block;
		width: 100%;
		padding: 0.375rem 0.5rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--text-s);
		text-align: left;
		white-space: nowrap;
		cursor: pointer;
	}

	.menu-item:hover,
	.menu-item:focus-visible {
		background: var(--hover);
	}

	/* The ghost output tab hangs from the card's bottom edge (in the gap before the next row), shown with the
	   actions. It is part of the card, so moving the pointer down onto it keeps the card hovered. */
	.ghost-wrap {
		position: absolute;
		top: 100%;
		left: 50%;
		z-index: 1;
		transform: translateX(-50%);
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
	}

	.card:hover .ghost-wrap,
	.card:focus-within .ghost-wrap,
	.card.active .ghost-wrap {
		opacity: 1;
		pointer-events: auto;
	}

	/* Like an output tab: hanging from the card's bottom edge. */
	.ghost-output {
		padding: 0.125rem 0.625rem 0.2rem;
		border: 1px dashed color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		border-top: 0;
		border-radius: 0 0 var(--radius-xs) var(--radius-xs);
		background: var(--page);
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		white-space: nowrap;
		cursor: pointer;
	}

	.ghost-output:hover,
	.ghost-output:focus-visible {
		border-style: solid;
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 10%, var(--page));
	}

	/* Read mode: plain text that shows an outline on hover, so it reads as editable. */
	.editable {
		display: block;
		width: 100%;
		margin: 0;
		padding: 0.25rem 0.375rem;
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: text;
	}

	.editable:hover,
	.editable:focus-visible {
		border-color: color-mix(in srgb, var(--wf-step, var(--tone-blue)) 55%, transparent);
		background: color-mix(in srgb, var(--wf-step, var(--tone-blue)) 5%, transparent);
		outline: none;
	}

	.field {
		display: block;
		box-sizing: border-box;
		width: 100%;
		margin: 0;
		padding: 0.25rem 0.375rem;
		border: 1px solid var(--wf-step, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--page);
		color: inherit;
		font: inherit;
	}

	.title {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	/* The title field grows with what is typed, so the step widens to fit it. */
	input.title {
		field-sizing: content;
		width: auto;
		min-width: 100%;
	}

	/* The prompt takes the width the title and outputs give the step; it never widens it. */
	.prompt {
		contain: inline-size;
		font-size: var(--text-s);
		line-height: 1.4;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	textarea.prompt {
		resize: none;
		field-sizing: content;
		min-height: calc(1.4em + 0.5rem + 2px);
	}

	/* Read mode shows the prompt's first three lines, then an ellipsis; editing shows it all. */
	.clamp {
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		overflow: hidden;
	}

	/* Read-only text sits where the editable buttons would (IMM-3189). */
	.text {
		margin: 0;
		padding: 0.25rem 0.375rem;
		border: 1px solid transparent;
	}

	.prompt.placeholder {
		color: var(--ink-dim);
	}
</style>
