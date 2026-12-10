<script lang="ts">
	import { tick } from 'svelte';
	import ValuePicker from './ValuePicker.svelte';
	import { suggestionsOf, templateOf, type ValueOption } from '$lib/workflowValues';
	import { applySuggestion, filterSuggestions, findOpenPlaceholder, unknownPlaceholders, type OpenPlaceholder, type PromptSuggestion } from '$lib/promptPlaceholders';

	/**
	 * A step's prompt box (IMM-3180). Typing `{{` opens a list of the variables the prompt may use; choosing one
	 * inserts `{{name}}`. The list is `suggestions`, so more kinds of variable can be added by extending it. A
	 * `{{name}}` that is not in the list is flagged under the field, since the engine leaves it as written.
	 *
	 * An ARIA combobox on the textarea: `aria-autocomplete="list"`, `aria-controls` the listbox and
	 * `aria-activedescendant` the highlighted option, so focus stays in the text. The list sits under the field.
	 *
	 * `values` (IMM-3178) is what is available at the step, from `availableValues`. It feeds the `{{` list and an
	 * "Insert value" menu under the field, which puts the chosen `{{...}}` at the caret, so a value is picked and
	 * never typed. `suggestions` still works alone for a caller with a plain list.
	 */
	let {
		id,
		value = $bindable(''),
		suggestions: given,
		values,
		rows = 5,
		maxlength,
		disabled = false
	}: { id: string; value?: string; suggestions?: PromptSuggestion[]; values?: ValueOption[]; rows?: number; maxlength?: number; disabled?: boolean } = $props();

	const suggestions = $derived(given ?? suggestionsOf(values ?? []));
	let focused = false;
	let area: HTMLTextAreaElement | undefined = $state();
	let span = $state<OpenPlaceholder | null>(null);
	let active = $state(0);
	/** Escape closes the list until the next edit or caret move. */
	let dismissed = $state(false);

	const matches = $derived(span ? filterSuggestions(suggestions, span.filter) : []);
	const open = $derived(!dismissed && span !== null && matches.length > 0);
	const listID = $derived(`${id}-suggestions`);
	const optionID = (i: number) => `${id}-option-${i}`;
	const unknown = $derived(unknownPlaceholders(value, suggestions.map((s) => s.name)));
	const warnID = $derived(`${id}-unknown`);

	function track(reset: boolean) {
		if (!area) return;
		const before = span;
		span = area.selectionStart === area.selectionEnd ? findOpenPlaceholder(area.value, area.selectionStart) : null;
		if (reset || span?.start !== before?.start) {
			dismissed = false;
			active = 0;
		}
	}
	// Keep the highlight inside a list that shrank as the filter narrowed.
	$effect(() => {
		if (active >= matches.length) active = Math.max(0, matches.length - 1);
	});

	async function pick(s: PromptSuggestion) {
		if (!area || !span) return;
		const next = applySuggestion(area.value, span, s.name);
		if (maxlength !== undefined && next.text.length > maxlength) return;
		// setRangeText plus an input event, not an assignment to value, keeps the field's own edit flow.
		area.focus();
		area.setRangeText(`{{${s.name}}}`, span.start, span.end, 'end');
		span = null;
		area.dispatchEvent(new Event('input', { bubbles: true }));
		await tick();
		area.setSelectionRange(next.caret, next.caret);
	}

	/** Writes `{{path}}` over the selection (or at the end when the field was never focused) and puts the caret after it. */
	async function insert(o: ValueOption) {
		if (!area) return;
		const text = templateOf(o);
		// Where the caret was when the field lost focus; at the end if it was never focused.
		const from = focused ? area.selectionStart : area.value.length;
		const to = focused ? area.selectionEnd : area.value.length;
		if (maxlength !== undefined && area.value.length - (to - from) + text.length > maxlength) return;
		area.setRangeText(text, from, to, 'end');
		area.dispatchEvent(new Event('input', { bubbles: true }));
		await tick();
		area.focus();
		area.setSelectionRange(from + text.length, from + text.length);
	}

	function onkeydown(e: KeyboardEvent) {
		if (e.isComposing || e.keyCode === 229) return;
		if (!open) return;
		if (e.key === 'ArrowDown') {
			active = (active + 1) % matches.length;
		} else if (e.key === 'ArrowUp') {
			active = (active - 1 + matches.length) % matches.length;
		} else if (e.key === 'Enter' || e.key === 'Tab') {
			void pick(matches[active]);
		} else if (e.key === 'Escape') {
			// Closes only the list: a dialog around the field keeps listening for its own Escape.
			dismissed = true;
			e.stopPropagation();
		} else {
			return;
		}
		e.preventDefault();
	}
</script>

<div class="prompt-field">
	<textarea
		{id}
		{rows}
		{maxlength}
		{disabled}
		bind:this={area}
		bind:value
		role="combobox"
		aria-autocomplete="list"
		aria-haspopup="listbox"
		aria-expanded={open}
		aria-controls={listID}
		aria-activedescendant={open ? optionID(active) : undefined}
		aria-describedby={unknown.length > 0 ? warnID : undefined}
		oninput={() => track(true)}
		onclick={() => track(true)}
		onkeyup={(e) => {
			if (e.key !== 'Escape') track(false);
		}}
		{onkeydown}
		onfocus={() => (focused = true)}
		onblur={() => (span = null)}
	></textarea>
	<ul id={listID} class="suggestions" role="listbox" aria-label="Variables" hidden={!open}>
		{#if open}
			{#each matches as s, i (s.name)}
				<!-- Pointer down keeps focus in the text, so a tap or click picks without closing the keyboard. -->
				<li
					id={optionID(i)}
					role="option"
					aria-selected={i === active}
					class:active={i === active}
					onpointerdown={(e) => e.preventDefault()}
					onclick={() => pick(s)}
					onkeydown={null}
				>
					<span class="head"><span class="label">{s.label}</span> <code>{`{{${s.name}}}`}</code>{#if s.kind} <span class="kind">{s.kind}</span>{/if}</span>
					{#if s.description}<span class="desc">{s.description}</span>{/if}
				</li>
			{/each}
		{/if}
	</ul>
	{#if values !== undefined}
		<ValuePicker id="{id}-insert" mode="insert" options={values} {disabled} placeholder="Insert value…" label="Insert value" onpick={insert} />
	{/if}
	<p class="sr-only" role="status">{open ? `${matches.length} ${matches.length === 1 ? 'variable' : 'variables'} available` : ''}</p>
	{#if unknown.length > 0}
		<p class="warning" id={warnID}>
			{unknown.length === 1 ? 'No input is named' : 'No inputs are named'}
			{#each unknown as n, i (n)}{i > 0 ? ', ' : ' '}<code>{`{{${n}}}`}</code>{/each}. The run leaves {unknown.length === 1 ? 'it' : 'them'} as written.
		</p>
	{/if}
</div>

<style>
	.prompt-field {
		position: relative;
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		font-weight: normal;
	}
	textarea {
		font: inherit;
		min-height: 44px;
		max-width: 40rem;
		width: 100%;
		box-sizing: border-box;
		resize: vertical;
	}
	.suggestions {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 20;
		box-sizing: border-box;
		width: 100%;
		max-width: 40rem;
		max-height: 14rem;
		overflow-y: auto;
		margin: 0;
		padding: 0;
		list-style: none;
		background: var(--surface-raised);
		color: inherit;
		border: 1px solid var(--ink-dim, currentColor);
		border-radius: 4px;
		box-shadow: var(--shadow-card);
	}
	.suggestions[hidden] {
		display: none;
	}
	li {
		display: grid;
		gap: 0.1rem;
		min-height: 44px;
		padding: 0.4rem 0.6rem;
		box-sizing: border-box;
		cursor: pointer;
	}
	li.active {
		outline: 2px solid currentColor;
		outline-offset: -2px;
		background: color-mix(in srgb, currentColor 10%, transparent);
	}
	.label {
		font-weight: var(--font-semibold, 600);
	}
	.desc,
	.kind {
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}
	.warning {
		margin: 0;
		color: var(--tone-amber);
		font-size: 0.85rem;
	}
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		margin: -1px;
		padding: 0;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
