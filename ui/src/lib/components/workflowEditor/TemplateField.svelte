<script lang="ts">
	import { getContext, tick } from 'svelte';
	import PromptField from '../PromptField.svelte';
	import type { ValueOption } from '$lib/workflowValues';
	import { classify, parsePrompt, PROMPT_HELP, type PlaceholderKind, type PromptHelp } from './prompts';
	import { MAX_MAP_VALUE, mapValueProblem } from './inputMap';

	/**
	 * IMM-3227: one template value (an input mapping's), as the step prompt reads it: while not being edited each
	 * `{{placeholder}}` is a chip, an input, a value the step can see (an earlier step's, or in a for-each body the item's)
	 * or red; click or tap to edit it in a PromptField, whose `{{` list and Insert value offer `values`. Leaving the field
	 * or Enter commits a change, Escape puts it back. A value the server would refuse is said under it.
	 */
	let {
		id,
		label,
		value,
		values,
		readonly = false,
		placeholder = 'Not mapped',
		onchange
	}: {
		id: string;
		/** What the value is for, for a screen reader (the input it maps). */
		label: string;
		value: string;
		values: ValueOption[];
		readonly?: boolean;
		placeholder?: string;
		onchange: (value: string) => void;
	} = $props();

	let editing = $state(false);
	let draft = $state('');
	let wrap: HTMLDivElement | undefined = $state();
	let view: HTMLButtonElement | undefined = $state();

	// IMM-3234: every variable's name, as the step prompt has it (StepCard), so one this value can't read says so.
	const help = getContext<PromptHelp | undefined>(PROMPT_HELP);
	const allVariables = $derived(help?.variableNames?.() ?? new Set<string>());
	const scope = $derived({ inputs: values.filter((v) => v.source === 'input').map((v) => v.path), values, variables: allVariables });
	const parts = $derived(
		parsePrompt(value).map((p) => {
			if (!('raw' in p)) return p;
			const kind: PlaceholderKind = classify(p.token, scope);
			// A mapping never declares an input, so a name no input has is as unknown as a step's value nobody has.
			return { ...p, kind: kind === 'new' ? ('unknown' as const) : kind };
		})
	);
	const CHIP: Record<PlaceholderKind, string> = { input: 'input', step: 'value', variable: 'variable', new: 'bad', unknown: 'bad', invalid: 'bad' };
	// IMM-3234: a variable's chip says it is one, and whose output.
	const chipTitle = (kind: PlaceholderKind, token: string) =>
		kind === 'variable'
			? `Variable ${token}: ${values.find((v) => v.source === 'variable' && v.path === token)?.label ?? 'an earlier step’s output'}`
			: kind === 'input'
				? `Input ${token}`
				: kind === 'step'
					? 'A value this step can read'
					: kind === 'invalid'
						? 'Not a value it can read'
						: token.startsWith('steps.')
							? 'No earlier step has this value'
							: allVariables.has(token)
								? `Variable ${token} is set by a step that does not run before this one`
								: `No input is called ${token}`;
	/** IMM-3234: a variable chip says so as text, not by its colour alone, for a screen reader (visually hidden). */
	const chipReason = (kind: PlaceholderKind) => (kind === 'variable' ? '(variable)' : '');
	const problem = $derived(mapValueProblem(editing ? draft : value));

	async function edit() {
		if (readonly) return;
		draft = value;
		editing = true;
		await tick();
		wrap?.querySelector('textarea')?.focus();
	}

	function commit() {
		if (!editing) return;
		editing = false;
		if (draft !== value) onchange(draft);
	}

	/** Enter and Escape leave the field for its view, so focus goes back there rather than to the page. */
	async function back() {
		await tick();
		view?.focus();
	}

	function focusOut(e: FocusEvent) {
		// Focus moving to the Insert value menu stays inside: only leaving the whole field commits.
		if (wrap && e.relatedTarget instanceof Node && wrap.contains(e.relatedTarget)) return;
		commit();
	}

	function key(e: KeyboardEvent) {
		if (e.defaultPrevented) return;
		if (e.key === 'Escape') {
			e.stopPropagation();
			editing = false;
			void back();
		} else if (e.key === 'Enter' && !e.shiftKey && e.target instanceof HTMLTextAreaElement) {
			e.preventDefault();
			commit();
			void back();
		}
	}
</script>

{#if editing}
	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div class="tf-edit" bind:this={wrap} onfocusout={focusOut} onkeydown={key}>
		<PromptField {id} bind:value={draft} {values} rows={2} maxlength={MAX_MAP_VALUE} />
	</div>
{:else if readonly}
	<p class="tf-view" class:unset={value === ''} {id} aria-describedby={problem ? `${id}-problem` : undefined}>{#if value === ''}{placeholder}{:else}{@render chips()}{/if}</p>
{:else}
	<button type="button" class="tf-view editable" class:unset={value === ''} {id} aria-label="{label}: {value === '' ? placeholder : value}. Edit" aria-describedby={problem ? `${id}-problem` : undefined} bind:this={view} onclick={edit}>{#if value === ''}{placeholder}{:else}{@render chips()}{/if}</button>
{/if}
{#if problem}<p class="tf-problem" id="{id}-problem" role={editing ? 'alert' : undefined}>This value {problem}.</p>{/if}

{#snippet chips()}{#each parts as p, i (i)}{#if 'raw' in p}<span class="chip {CHIP[p.kind]}" data-kind={p.kind} title={chipTitle(p.kind, p.token)}>{p.raw}</span>{#if chipReason(p.kind)}<span class="visually-hidden">{` ${chipReason(p.kind)}`}</span>{/if}{:else}{p.text}{/if}{/each}{/snippet}

<style>
	.tf-view {
		display: block;
		box-sizing: border-box;
		width: 100%;
		min-height: 1.75rem;
		margin: 0;
		padding: 0.25rem 0.375rem;
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		text-align: left;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.tf-view.editable {
		border-color: var(--border);
		cursor: text;
	}

	.tf-view.editable:hover,
	.tf-view.editable:focus-visible {
		background: var(--hover);
	}

	.tf-view.unset {
		color: var(--ink-dim);
	}

	/* As the step prompt's chips (IMM-3200). */
	.chip {
		padding: 0 0.25rem;
		border-radius: var(--radius-xs);
		font-family: var(--font-mono);
		font-size: 0.95em;
		white-space: pre-wrap;
	}

	.chip.input {
		background: color-mix(in srgb, var(--wf-input, var(--tone-green)) 14%, transparent);
		color: var(--wf-input, var(--tone-green));
	}

	.chip.value {
		background: color-mix(in srgb, var(--wf-step, var(--tone-blue)) 14%, transparent);
		color: var(--wf-step, var(--tone-blue));
	}

	/* IMM-3234: a workflow variable: indigo, so it reads apart from an input (green) and a step's value (blue), and a
	   dotted underline, so it does not rely on colour alone. */
	.chip.variable {
		text-decoration: underline dotted;
		text-underline-offset: 0.2em;
		background: color-mix(in srgb, var(--wf-variable, color-mix(in srgb, var(--tone-purple) 50%, var(--tone-blue))) 14%, transparent);
		color: var(--wf-variable, color-mix(in srgb, var(--tone-purple) 50%, var(--tone-blue)));
	}

	.chip.bad {
		background: color-mix(in srgb, var(--red) 12%, transparent);
		color: var(--red);
	}

	.tf-problem {
		margin: 0;
		color: var(--red);
		font-size: var(--text-s);
	}
</style>
