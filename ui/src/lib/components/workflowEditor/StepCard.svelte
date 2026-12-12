<script lang="ts">
	import { getContext, tick, type Snippet } from 'svelte';
	import { narrow } from '$lib/narrow.svelte';
	import { elapsed, type CardRun } from './runGraph';
	import { autosize } from './autosize';
	import Outcomes from './Outcomes.svelte';
	import OutputNode from './OutputNode.svelte';
	import YieldMark from './YieldMark.svelte';
	import YieldToggle from './YieldToggle.svelte';
	import StepSettingsPanel from './StepSettings.svelte';
	import StepKindMenu from './StepKindMenu.svelte';
	import { settingsSummary } from './settings';
	import { routeKey } from './branches';
	import type { Unnamed } from './history';
	import { addField as withField, addOutcome as withOutcome, fieldsOf, GATE_COMMENT, isGate, MAX_SHOW_OUTPUTS, promotes, showOutputProblem, YIELD_HINT, UNTITLED, type CardKind, type Outcome, type StepChange, type RepeatRoute, type StepNode, type Then, type ThenChoice } from './flow';
	import { fieldNames, PROMOTE_YIELD_HINT, renamedName, YIELD_PROMOTE_HINT } from './variables';
	import { previewNames } from '$lib/api/outputFields';
	import { MAX_INPUTS } from './inputs';
	import { classify, parsePrompt, PROMPT_HELP, replaceToken, slugName, type PlaceholderKind, type PromptHelp } from './prompts';
	import { suggestionsOf } from '$lib/workflowValues';
	import { applySuggestion, filterSuggestions, findOpenPlaceholder, type OpenPlaceholder, type PromptSuggestion } from '$lib/promptPlaceholders';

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
	 * fields, or its outcomes (Add an output), each with fields of its own
	 * (IMM-3196). IMM-3250: each output ends in a circular node where its
	 * connector starts; a step with no outputs has one, unlabelled, on its
	 * bottom edge: its own (Any) route, to the next step by default.
	 *
	 * IMM-3200: while not being edited, each `{{placeholder}}` in the prompt is a chip: an input, a step's value, or red
	 * when it is not one (with a one-tap fix to a valid input name). Typing `{{` while editing opens a list of what
	 * the prompt may use, as the classic PromptField does. The page supplies what the step can see through the
	 * PROMPT_HELP context, so the graph between them does not carry it.
	 *
	 * IMM-3213: in run mode (`run` set, the card read-only) the card shows its step's state in the run: a progress ring
	 * and the time so far while running, a tick when finished, red with an error mark when failed, muted when
	 * cancelled, a pulse and "Needs answer" while a gate waits, dimmed when not reached; `×n` for a step that ran more
	 * than once. Hovering or focusing it shows `runMenu` beside it (to its left when the right has no room); tapping
	 * pins it, and on a phone opens it as a sheet, which takes focus while open. Not reached has a dashed outline and its
	 * own glyph, so it differs from not started.
	 *
	 * IMM-3230: an approval gate (`step.kind` approval) is the same card with a gate glyph and the label Approval. Its
	 * prompt is the message the person sees (placeholders as a prompt's); under it, the earlier outputs shown beside the
	 * message, picked from the values the step can see or typed, with add and remove. Below the card, the values the
	 * person fills in (shared by every answer, none called comment) and its answers, as outcomes, Approve and Request
	 * changes to start; the last answer can't be removed.
	 *
	 * IMM-3243: a prompt step's menu has Settings, opening its skill, profile and pod limits inline under the prompt
	 * (StepSettings). While closed, a line under the prompt sums up those set ("skill: review · 2 CPU"), and opens them.
	 */
	let {
		step,
		onchange,
		ondelete,
		ondragstart,
		onforeach,
		onrepeat,
		sectionItems,
		onyield,
		repeats = false,
		readonly = false,
		run,
		now = 0,
		runMenu,
		streaming = false,
		thens,
		ownThens,
		repeatRoute,
		onthen,
		onkind
	}: {
		step: StepNode;
		/** IMM-3201: `unnamed` marks an output added and not yet named, or its undoing (one undo entry with its name). */
		onchange: (change: StepChange, unnamed?: Unnamed) => void;
		ondelete: () => void;
		/** A press on the grip: starts a drag at once (a touch screen drags from here, IMM-3184). */
		ondragstart?: (e: PointerEvent) => void;
		/** Fan out over one of its list outputs. */
		onforeach?: (fieldId: string) => void;
		/** Wrap it in a new Repeat container (IMM-3194); unset where it may not repeat. */
		onrepeat?: () => void;
		/** IMM-3259: the section actions its menu offers ("New section here", "Start a section here"); none when unset. */
		sectionItems?: { label: string; run: () => void }[];
		/** IMM-3228: mark it yield or not; unset (no toggle) outside a for-each body. */
		onyield?: (on: boolean) => void;
		/** IMM-3230: the last step of a Repeat, whose answers choose between going round and leaving. Elsewhere a gate's every answer continues. */
		repeats?: boolean;
		/** For reading only (IMM-3189): plain text, no actions, no ghost output. */
		readonly?: boolean;
		/** IMM-3213: the step's state in the run shown (run mode); absent outside run mode or for a step the run does not know. */
		run?: CardRun;
		/** IMM-3213: the time now, ticking while the run is live, for a running step's time so far. */
		now?: number;
		/** IMM-3213: the hover menu's content in run mode, for this step and its state. IMM-3214: and `close`, which closes the menu (or the phone sheet). */
		runMenu?: Snippet<[StepNode, CardRun, () => void]>;
		/** IMM-3214: this step's agent stream is open in the popout: the card is highlighted. */
		streaming?: boolean;
		/** IMM-3237: where each named outcome (or answer) may lead; IMM-3250: its node says no target when unset. */
		thens?: ThenChoice[];
		/**
		 * IMM-3237: where the step's own (Any) output may lead: empty for a step that may not route Any (canRouteAny),
		 * unset when unknown. IMM-3250: shown as an output node, unlabelled, or "other" beside named outputs.
		 */
		ownThens?: ThenChoice[];
		/** IMM-3250: on a Repeat's last step, the Repeat's routing: its nodes go back to the first step or (the until) leave. */
		repeatRoute?: RepeatRoute;
		/** IMM-3237: a target picked: an outcome's, or (null) the step's own. */
		onthen?: (outcomeId: string | null, then: Then) => void;
		/** IMM-3252: switch the step to another kind, from the type selector at its top left; unset (no selector) when read-only or in run mode. */
		onkind?: (kind: CardKind) => void;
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
		if (e.isComposing || e.keyCode === 229) return;
		// IMM-3200: with the `{{` list open, the keys move in it, pick from it, or close it (only it).
		if (listOpen && !(e.key === 'Enter' && (e.metaKey || e.ctrlKey))) {
			let used = true;
			if (e.key === 'ArrowDown') active = (active + 1) % matches.length;
			else if (e.key === 'ArrowUp') active = (active - 1 + matches.length) % matches.length;
			else if (e.key === 'Enter' || e.key === 'Tab') void pick(matches[active]);
			else if (e.key === 'Escape') {
				dismissed = true;
				e.stopPropagation();
			} else used = false;
			if (used) {
				e.preventDefault();
				return;
			}
		}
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
			// IMM-3213: a press in the phone sheet is the card's own.
			if (sheet && e.target instanceof Element && e.target.closest('.run-sheet')) return;
			selected = false;
			menuOpen = false;
		}
	}

	// IMM-3213: the run menu, shown while the pointer is over the card or focus is in it, or pinned by a tap.
	let hovered = $state(false);
	let focused = $state(false);
	let leaveTimer: ReturnType<typeof setTimeout> | undefined;
	const sheet = $derived(runMenu !== undefined && run !== undefined && narrow.current && selected);
	const showMenu = $derived(runMenu !== undefined && run !== undefined && !narrow.current && (hovered || focused || selected));
	function enter(e: PointerEvent) {
		if (e.pointerType !== 'mouse') return;
		clearTimeout(leaveTimer);
		hovered = true;
	}
	function leave(e: PointerEvent) {
		if (e.pointerType !== 'mouse') return;
		clearTimeout(leaveTimer);
		// A short grace, so the pointer can cross onto the menu.
		leaveTimer = setTimeout(() => (hovered = false), 150);
	}
	function focusOut(e: FocusEvent) {
		if (!(e.relatedTarget instanceof Node && root?.contains(e.relatedTarget))) focused = false;
	}
	function runKey(e: KeyboardEvent) {
		if (e.key === 'Escape' && (showMenu || sheet)) {
			selected = false;
			hovered = false;
			focused = false;
		}
	}
	$effect(() => () => clearTimeout(leaveTimer));
	/** IMM-3214: closes the run menu, pinned or not, and the phone sheet: an action in it opened something else (the agent stream). */
	function closeRun() {
		clearTimeout(leaveTimer);
		selected = false;
		hovered = false;
		focused = false;
	}

	/**
	 * A press selects the card, except on the run badge (IMM-3213): its click toggles the menu, so a press that selected
	 * first would have the click close what it just opened. The press still reaches the window, closing other cards.
	 */
	function press(e: PointerEvent) {
		if (e.target instanceof Element && e.target.closest('.run-badge')) return;
		selected = true;
	}

	// IMM-3213: the phone sheet takes focus on its Close button when it opens, and gives it back to the badge when it
	// closes (unless focus has since moved somewhere else on purpose).
	let badge: HTMLButtonElement | undefined = $state();
	let sheetEl: HTMLDivElement | undefined = $state();
	let closeButton: HTMLButtonElement | undefined = $state();
	$effect(() => {
		if (!sheet) return;
		void tick().then(() => closeButton?.focus());
		return () => {
			const at = document.activeElement;
			if (!at || at === document.body || sheetEl?.contains(at)) badge?.focus();
		};
	});

	// IMM-3213: the run menu hangs to the right of the card, or to its left when the right has no room for it (the
	// graph's scroll area, or the window, would clip it).
	let menuEl: HTMLDivElement | undefined = $state();
	let menuLeft = $state(false);
	function clipBounds(el: HTMLElement): { left: number; right: number } {
		let left = 0;
		let right = window.innerWidth;
		for (let p = el.parentElement; p; p = p.parentElement) {
			if (/(auto|scroll|hidden|clip)/.test(getComputedStyle(p).overflowX)) {
				const b = p.getBoundingClientRect();
				left = Math.max(left, b.left);
				right = Math.min(right, b.right);
				break;
			}
		}
		return { left, right };
	}
	$effect(() => {
		if (!showMenu || !menuEl || !root) return;
		const card = root.getBoundingClientRect();
		const width = menuEl.offsetWidth;
		const bounds = clipBounds(root);
		const roomRight = bounds.right - card.right;
		const roomLeft = card.left - bounds.left;
		menuLeft = roomRight < width && roomLeft > roomRight;
	});

	const empty = $derived(step.prompt.trim() === '');
	const gate = $derived(isGate(step));
	/** IMM-3230: what the prompt is called: a gate's is its message. */
	const promptWord = $derived(gate ? 'message' : 'prompt');

	// IMM-3200: what the prompt may use, from the page; with none (a card on its own), nothing is known.
	const help = getContext<PromptHelp | undefined>(PROMPT_HELP);
	const values = $derived(help ? help.values(step.id) : []);
	// IMM-3234: every variable's name, so one this step can't read is flagged rather than taken for a new input.
	const allVariables = $derived(help?.variableNames?.() ?? new Set<string>());
	const scope = $derived({ inputs: values.filter((v) => v.source === 'input').map((v) => v.path), values, variables: allVariables });

	/** The prompt as text and chips; a valid name no input declares is red too (see `undeclared`). */
	const parts = $derived(
		parsePrompt(step.prompt).map((p) => {
			if (!('raw' in p)) return p;
			const kind: PlaceholderKind = classify(p.token, scope);
			return { ...p, kind: kind === 'new' ? ('unknown' as const) : kind };
		})
	);
	const CHIP: Record<PlaceholderKind, string> = { input: 'input', step: 'value', variable: 'variable', new: 'bad', unknown: 'bad', invalid: 'bad' };
	/** IMM-3234: a variable chip's tooltip: which step's output it is. */
	const variableTitle = (token: string) => `Variable ${token}: ${values.find((v) => v.source === 'variable' && v.path === token)?.label ?? 'an earlier step’s output'}`;
	/** IMM-3226: what a for-each's item token is: the item, a field of it, or its place in the list. */
	const itemTitle = (token: string) =>
		token === 'item_index' ? 'The place of the item in the for-each’s list, from 0' : token === 'item' ? 'The for-each’s item this run is for' : token.startsWith('item.') ? `${token.slice(5)} of the for-each’s item` : null;
	const chipTitle = (kind: PlaceholderKind, token: string) =>
		kind === 'input'
			? `Input ${token}`
			: kind === 'variable'
				? variableTitle(token)
				: kind === 'step'
					? (itemTitle(token) ?? `A value of an earlier step`)
					: kind === 'invalid'
						? 'Not an input name'
						: token.startsWith('steps.')
							? 'No earlier step has this value'
							: allVariables.has(token)
								? `Variable ${token} is set by a step that does not run before this one`
								: `No input is called ${token}`;
	/** IMM-3200: a red chip's reason as text, not only in `title`, for a screen reader (visually hidden). IMM-3234: and a variable chip's, so it is not told apart by colour alone. */
	const chipReason = (kind: PlaceholderKind, token: string) =>
		kind === 'variable' ? '(variable)' : kind === 'invalid' ? '(not an input name)' : kind === 'unknown' ? (token.startsWith('steps.') ? '(not an earlier step’s value)' : allVariables.has(token) ? '(a variable this step can’t read)' : '(not an input)') : '';
	/** Each invalid token once, with the name it can become. */
	const fixes = $derived([...new Map(parts.flatMap((p) => ('raw' in p && p.kind === 'invalid' && slugName(p.token) !== '' ? [[p.token, slugName(p.token)] as const] : []))).entries()]);
	/**
	 * Valid names no input declares (IMM-3200). A name is created when the prompt that writes it is committed with a
	 * change, not on an unrelated commit: so it stays undeclared when there was no room (the 20-input cap), or when
	 * its input was since removed, until this prompt is next changed.
	 */
	const undeclared = $derived([...new Set(parts.flatMap((p) => ('raw' in p && p.kind === 'unknown' && !p.token.startsWith('steps.') && !allVariables.has(p.token) ? [p.token] : [])))]);

	/** The one-tap fix: the token becomes the name everywhere in the prompt, which is then committed. */
	function fix(token: string, name: string) {
		onchange({ prompt: replaceToken(step.prompt, token, name) });
	}

	// IMM-3200: the `{{` list, as PromptField (IMM-3180): an ARIA combobox on the textarea, focus stays in the text.
	const suggestions = $derived<PromptSuggestion[]>(editing === 'prompt' ? suggestionsOf(values) : []);
	let span = $state<OpenPlaceholder | null>(null);
	let active = $state(0);
	/** Escape closes the list until the next edit or caret move. */
	let dismissed = $state(false);
	const matches = $derived(span ? filterSuggestions(suggestions, span.filter) : []);
	const listOpen = $derived(editing === 'prompt' && !dismissed && span !== null && matches.length > 0);
	const listID = $derived(`prompt-${step.id}-suggestions`);
	const optionID = (i: number) => `prompt-${step.id}-option-${i}`;

	function track(reset: boolean) {
		if (!promptInput) return;
		const before = span;
		span = promptInput.selectionStart === promptInput.selectionEnd ? findOpenPlaceholder(promptInput.value, promptInput.selectionStart) : null;
		if (reset || span?.start !== before?.start) {
			dismissed = false;
			active = 0;
		}
	}
	$effect(() => {
		if (active >= matches.length) active = Math.max(0, matches.length - 1);
	});

	async function pick(s: PromptSuggestion) {
		if (!promptInput || !span) return;
		const next = applySuggestion(promptInput.value, span, s.name);
		promptInput.focus();
		// setRangeText plus an input event keeps the field's own edit flow; a `}}` after the caret is reused.
		promptInput.setRangeText(`{{${s.name}}}`, span.start, span.end, 'end');
		span = null;
		promptInput.dispatchEvent(new Event('input', { bubbles: true }));
		await tick();
		promptInput.setSelectionRange(next.caret, next.caret);
	}

	function promptBlur() {
		span = null;
		commit();
	}

	let outputs: Outcomes | undefined = $state();
	/** IMM-3230: a gate's shared fields' section. */
	let gateOutputs: Outcomes | undefined = $state();
	// IMM-3230: a gate always has its answers below it.
	const hasOutputs = $derived(step.outcomes.length > 0 || gate);

	/** IMM-3230: a gate's shared fields as one implicit outcome, as the fields section edits them. */
	const gateFieldOutcomes = $derived<Outcome[]>((step.gateFields ?? []).length > 0 ? [{ id: `gate-fields-${step.id}`, label: null, fields: step.gateFields ?? [] }] : []);
	const gateFieldsChange = (outcomes: Outcome[], unnamed?: Unnamed) => onchange({ gateFields: outcomes.flatMap((o) => o.fields) }, unnamed);
	/**
	 * IMM-3230: a gate's output has the person's comment already, so no field may be saved under that name. A saved
	 * field keeps the name it was saved under whatever its label, so that name is checked, not the label's.
	 */
	const reserved = (label: string, id: string) => {
		const field = fieldsOf(step).find((f) => f.id === id);
		// IMM-3234: a variable takes the name of its new label (settleVariables); a pinned name is the one it saves under.
		const renamed = field?.variable && field.label.trim() !== label.trim();
		const name = renamed ? renamedName(step, id, label, savedName) : (field?.name ?? help?.savedName?.(id) ?? previewNames([{ key: 0, name: '', saved: false, label, type: 'text', list: false, description: '' }])[0]);
		if (gate && name === GATE_COMMENT) return 'An approval already keeps the person’s comment: name this field something else.';
		// IMM-3234: renaming a variable is checked as promoting it under the new name, in the server's words.
		return renamed ? (help?.variableProblem?.(step.id, name) ?? '') : '';
	};

	/** IMM-3234: the name a field saves under, so the variable it would be. */
	const savedName = (id: string) => help?.savedName?.(id);
	/**
	 * IMM-3234: the promote toggle on each field: its name, why it may not be a variable ('' when it may, in the server's
	 * words), and on a yielding step why none may. Unset on a card on its own (no page to check against).
	 */
	const variables = $derived(
		help?.variableProblem
			? {
					name: (id: string) => fieldNames(step, savedName).get(id) ?? '',
					problem: (id: string) => help.variableProblem!(step.id, fieldNames(step, savedName).get(id) ?? ''),
					blocked: step.yield ? PROMOTE_YIELD_HINT : '',
					saved: (id: string) => savedName(id) !== undefined
				}
			: undefined
	);

	/** Add a field (to the last outcome, or the implicit one) and start naming it. */
	function addField() {
		menuOpen = false;
		if (gate) {
			// IMM-3230: a gate's fields are shared by its answers.
			if (gateOutputs) gateOutputs.addField();
			else gateFieldsChange(withField([], null), 'add');
			return;
		}
		if (outputs) outputs.addField();
		else onchange({ outcomes: withField([], null) }, 'add');
	}

	/** Add an outcome and start naming it (IMM-3196). */
	function addOutcome() {
		menuOpen = false;
		if (outputs) outputs.addOutcome();
		else onchange({ outcomes: withOutcome([]) }, 'add');
	}

	// IMM-3243: the Settings panel, open under the prompt; a prompt step's only.
	let settingsOpen = $state(false);
	const summary = $derived(gate ? '' : settingsSummary(step.settings));
	let settingsToggle: HTMLButtonElement | undefined = $state();

	async function openSettings() {
		menuOpen = false;
		settingsOpen = true;
		await tick();
		root?.querySelector<HTMLElement>('[data-testid="step-settings"] select, [data-testid="step-settings"] input')?.focus();
	}

	async function closeSettings() {
		settingsOpen = false;
		await tick();
		// Back to the summary, or to the menu button when nothing is set.
		(settingsToggle ?? root?.querySelector<HTMLElement>('[aria-haspopup="menu"]'))?.focus();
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

	// IMM-3230: a gate's shown outputs: the step's earlier outputs to pick from, or a path typed and checked as the server would.
	const shown = $derived(step.showOutputs ?? []);
	// IMM-3234: and the variables the step can read, shown by their bare name.
	const outputChoices = $derived(values.filter((v) => ((v.source === 'step' && /^steps\.[^.]+\.output(\.|$)/.test(v.path)) || v.source === 'variable') && !shown.includes(v.path)));
	let addingShown = $state(false);
	let shownDraft = $state('');
	let shownError = $state('');
	let shownInput: HTMLInputElement | undefined = $state();

	async function startShown() {
		menuOpen = false;
		addingShown = true;
		shownDraft = '';
		shownError = '';
		await tick();
		shownInput?.focus();
	}

	/** IMM-3230: adds a path to the shown outputs, or says why it can't be. */
	function addShown(path: string) {
		const why = showOutputProblem(shown, path);
		if (why) {
			shownError = why;
			return;
		}
		addingShown = false;
		shownError = '';
		onchange({ showOutputs: [...shown, path.trim()] });
	}

	function shownKey(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			addShown(shownDraft);
		} else if (e.key === 'Escape') {
			e.preventDefault();
			addingShown = false;
		}
	}

	const removeShown = (path: string) => onchange({ showOutputs: shown.filter((p) => p !== path) });
	/** IMM-3230: a shown path's label: the value it is, when the step can see it. */
	const shownLabel = (path: string) => {
		const v = values.find((x) => x.path === path);
		return v ? `${v.group}: ${v.label}` : path;
	};
</script>

<!-- IMM-3200: the prompt as text and chips, built as nodes (never as HTML). -->
{#snippet promptParts()}{#each parts as p, i (i)}{#if 'raw' in p}<span class="chip {CHIP[p.kind]}" data-kind={p.kind} title={chipTitle(p.kind, p.token)}>{p.raw}</span>{#if chipReason(p.kind, p.token)}<span class="visually-hidden">{` ${chipReason(p.kind, p.token)}`}</span>{/if}{:else}{p.text}{/if}{/each}{/snippet}

<svelte:window onpointerdown={outside} />

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
	class="step"
	class:active={selected || editing !== null || menuOpen}
	bind:this={root}
	onpointerdown={press}
	onpointerenter={runMenu ? enter : undefined}
	onpointerleave={runMenu ? leave : undefined}
	onfocusin={runMenu ? () => (focused = true) : undefined}
	onfocusout={runMenu ? focusOut : undefined}
	onkeydown={runMenu ? runKey : undefined}>
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="card" class:empty class:gate class:joined={hasOutputs} data-kind={gate ? 'approval' : 'prompt'} class:active={selected || editing !== null || menuOpen} class:in-run={run !== undefined} class:streaming={streaming && run !== undefined} data-streaming={streaming && run !== undefined ? '' : undefined} data-run-state={run?.state} data-testid="step-card" onkeydown={menuKey} onpointerdown={press}>
	{#if run}
		<!-- IMM-3213: the step's state in the run; a button, so a keyboard reaches the run menu too. -->
		<button
			bind:this={badge}
			type="button"
			class="run-badge {run.state}"
			data-testid="run-badge"
			aria-label="{step.title || UNTITLED}: {run.label}{run.rounds > 1 ? `, round ${run.rounds}` : ''}. Show run details"
			aria-expanded={runMenu ? showMenu || sheet : undefined}
			onclick={() => (selected = !selected)}>
			{#if run.state === 'running'}
				<svg class="ring" viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" stroke-opacity="0.25" stroke-width="2" /><path d="M8 2a6 6 0 0 1 6 6" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" /></svg>
				<span class="run-time">{elapsed(run.last?.started_at, undefined, now)}</span>
			{:else if run.state === 'finished'}
				<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M3.5 8.5l3 3 6-7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg>
			{:else if run.state === 'failed'}
				<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><circle cx="8" cy="8" r="6.5" fill="currentColor" /><path class="mark" d="M8 4.5v4.25M8 11v.25" stroke-width="1.8" stroke-linecap="round" /></svg>
			{:else if run.state === 'cancelled'}
				<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><circle cx="8" cy="8" r="6" fill="none" stroke="currentColor" stroke-width="1.6" /><path d="M4 12l8-8" stroke="currentColor" stroke-width="1.6" /></svg>
			{:else if run.state === 'waiting'}
				<span class="needs">Needs answer</span>
			{:else if run.state === 'skipped'}
				<!-- Not reached: an arrow passing over, unlike not started's dotted ring. -->
				<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true" data-testid="run-glyph-skipped"><path d="M2.5 11a5.5 5.5 0 0 1 10-3" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" /><path d="M13 4.5V8.5H9" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" /><path d="M2.5 13.5h11" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-dasharray="1.5 2" /></svg>
			{:else}
				<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><circle cx="8" cy="8" r="5.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-dasharray="2 2.5" /></svg>
			{/if}
			{#if run.rounds > 1}<span class="rounds" data-testid="run-rounds">×{run.rounds}</span>{/if}
		</button>
	{/if}
	{#if !readonly}
	<div class="actions" data-testid="step-actions">
		{#if ondragstart}
			<button type="button" class="icon grip" aria-label="Drag {step.title} to group or move it" onpointerdown={ondragstart}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="6" cy="4" r="1.3" /><circle cx="10" cy="4" r="1.3" /><circle cx="6" cy="8" r="1.3" /><circle cx="10" cy="8" r="1.3" /><circle cx="6" cy="12" r="1.3" /><circle cx="10" cy="12" r="1.3" /></svg>
			</button>
		{/if}
		{#if onyield}
			<!-- IMM-3228: in a for-each body, whether its output joins the for-each's yields. -->
			<YieldToggle on={step.yield === true} name={step.title || UNTITLED} ontoggle={onyield} blocked={!step.yield && promotes(step) ? YIELD_PROMOTE_HINT : ''} />
		{/if}
		<div class="menu-wrap">
			<button type="button" class="icon" onpointerdown={keepFocus} aria-label="More actions for {step.title}" aria-haspopup="menu" aria-expanded={menuOpen} onclick={() => (menuOpen = !menuOpen)}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><circle cx="3" cy="8" r="1.5" /><circle cx="8" cy="8" r="1.5" /><circle cx="13" cy="8" r="1.5" /></svg>
			</button>
			{#if menuOpen}
				<div class="menu" role="menu" aria-label="More actions">
					{#if gate}
						<!-- IMM-3230: a gate's answers, its shared fields and the outputs it shows. -->
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={addOutcome}>Add an answer</button>
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={addField}>Add a field</button>
						{#if shown.length < MAX_SHOW_OUTPUTS}
							<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={startShown}>Show an output</button>
						{/if}
					{:else}
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={addField}>Add a field</button>
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={addOutcome}>Add an output</button>
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={openSettings}>Settings</button>
					{/if}
					{#if onyield}
						<!-- IMM-3269: the Yield switch by name in the menu too, for the step in a for-each body; blocked while it promotes a variable. -->
						{@const yieldBlocked = !step.yield && promotes(step) ? YIELD_PROMOTE_HINT : ''}
						<button type="button" class="menu-item" role="menuitemcheckbox" aria-checked={step.yield === true} aria-disabled={yieldBlocked !== '' || undefined} title={yieldBlocked || YIELD_HINT} data-testid="yield-item" onpointerdown={keepFocus} onclick={() => { if (yieldBlocked === '') { menuOpen = false; onyield(!step.yield); } }}>{step.yield ? 'Stop yielding' : 'Yield'}</button>
					{/if}
					{#if onrepeat}
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={repeat}>Repeat</button>
					{/if}
					{#each sectionItems ?? [] as item (item.label)}
						<!-- IMM-3259 -->
						<button type="button" class="menu-item" role="menuitem" onpointerdown={keepFocus} onclick={() => { menuOpen = false; item.run(); }}>{item.label}</button>
					{/each}
					{#if hasOutputs && !gate}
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

	{#if onkind && !readonly}
		<!-- IMM-3252: the type selector, in place of the kind label. -->
		<div class="kind-row">
			<StepKindMenu kind={gate ? 'approval' : 'prompt'} name={step.title || UNTITLED} stepId={step.id} onpick={onkind} />
			{#if step.yield}<YieldMark />{/if}
		</div>
	{:else if gate}
		<!-- IMM-3230: the gate's kind, so it reads apart from a prompt step at a glance. -->
		<p class="kind" data-testid="step-kind">
			<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M2.5 14V3M13.5 14V3M2.5 5.5h11M2.5 10h11M6.2 5.5v4.5M9.8 5.5v4.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" /></svg>
			Approval
			{#if step.yield}<YieldMark />{/if}
		</p>
	{:else if step.yield}
		<!-- IMM-3228: a prompt step that yields. -->
		<p class="yield-line"><YieldMark /></p>
	{/if}
	{#if readonly}
	<p class="title text">{step.title || UNTITLED}</p>
	<p class="prompt text" class:placeholder={empty}><span class="clamp" data-testid="prompt-text">{#if empty}No {promptWord}{:else}{@render promptParts()}{/if}</span></p>
	{:else}
	{#if editing === 'title'}
		<input bind:this={titleInput} bind:value={draft} class="title field" aria-label="Step title" onkeydown={titleKey} onblur={commit} />
	{:else}
		<button type="button" class="title editable" aria-label="Edit title: {step.title}" onclick={() => edit('title')}>{step.title || UNTITLED}</button>
	{/if}

	{#if editing === 'prompt'}
		<div class="prompt-wrap">
			<textarea
				bind:this={promptInput}
				bind:value={draft}
				class="prompt field"
				rows="1"
				aria-label={gate ? 'Gate message' : 'Step prompt'}
				placeholder={gate ? 'What should the person check before answering?' : 'What should this step do?'}
				role="combobox"
				aria-autocomplete="list"
				aria-haspopup="listbox"
				aria-expanded={listOpen}
				aria-controls={listID}
				aria-activedescendant={listOpen ? optionID(active) : undefined}
				use:autosize
				oninput={() => track(true)}
				onclick={() => track(true)}
				onkeyup={(e) => {
					if (e.key !== 'Escape') track(false);
				}}
				onkeydown={promptKey}
				onblur={promptBlur}
			></textarea>
			<ul id={listID} class="suggestions" role="listbox" aria-label="Values" hidden={!listOpen}>
				{#if listOpen}
					{#each matches as s, i (s.name)}
						<!-- Pointer down keeps focus in the text, so a tap picks without leaving (and saving) the field. -->
						<li id={optionID(i)} role="option" aria-selected={i === active} class:active={i === active} onpointerdown={(e) => e.preventDefault()} onmousedown={(e) => e.preventDefault()} onclick={() => pick(s)} onkeydown={null}>
							<span class="label">{s.label}</span> <code>{`{{${s.name}}}`}</code>
						</li>
					{/each}
				{/if}
			</ul>
			<p class="sr-only" role="status">{listOpen ? `${matches.length} ${matches.length === 1 ? 'value' : 'values'} available` : ''}</p>
		</div>
	{:else}
		<button type="button" class="prompt editable" class:placeholder={empty} aria-label={empty ? `Add a ${promptWord}` : `Edit ${promptWord}`} aria-describedby={empty ? undefined : `prompt-${step.id}-text`} onclick={() => edit('prompt')}><span class="clamp" id="prompt-{step.id}-text" data-testid="prompt-text">{#if empty}Add a {promptWord}…{:else}{@render promptParts()}{/if}</span></button>
		{#each fixes as [token, name] (token)}
			<p class="prompt-note"><code class="chip bad">{`{{${token}}}`}</code> is not an input name. <button type="button" class="fix" onpointerdown={keepFocus} onclick={() => fix(token, name)}>Use {`{{${name}}}`}</button></p>
		{/each}
		{#if undeclared.length > 0}
			<p class="prompt-note">
				No input is called {undeclared.map((n) => `{{${n}}}`).join(', ')}{(help?.inputCount() ?? 0) >= MAX_INPUTS ? `: a workflow takes at most ${MAX_INPUTS} inputs.` : `; edit the ${promptWord} to add it.`}
			</p>
		{/if}
	{/if}
	{/if}

	{#if !gate && settingsOpen && !readonly}
		<StepSettingsPanel id={step.id} settings={step.settings} stepTitle={step.title || UNTITLED} onchange={(settings) => onchange({ settings })} onclose={closeSettings} />
	{:else if summary && readonly}
		<p class="settings-summary text" data-testid="settings-summary">{summary}</p>
	{:else if summary}
		<button bind:this={settingsToggle} type="button" class="settings-summary" data-testid="settings-summary" onpointerdown={keepFocus} aria-label="Settings of {step.title || UNTITLED}: {summary}" onclick={openSettings}>{summary}</button>
	{/if}

	{#if gate && (shown.length > 0 || addingShown)}
		<!-- IMM-3230: the earlier outputs the person sees beside the message. -->
		<div class="shown" role="group" aria-label="Outputs to show" data-testid="gate-shown">
			<p class="shown-head">Shows</p>
			{#if shown.length > 0}
				<ul class="shown-list">
					{#each shown as path (path)}
						<li class="shown-item" data-testid="gate-shown-output">
							<code title={path}>{shownLabel(path)}</code>
							{#if !readonly}
								<button type="button" class="icon shown-remove" onpointerdown={keepFocus} aria-label="Stop showing {path}" onclick={() => removeShown(path)}>
									<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
								</button>
							{/if}
						</li>
					{/each}
				</ul>
			{/if}
			{#if addingShown && !readonly}
				<div class="shown-add">
					{#if outputChoices.length > 0}
						<select aria-label="Pick an output to show" onchange={(e) => e.currentTarget.value && addShown(e.currentTarget.value)}>
							<option value="">Pick an earlier output…</option>
							{#each outputChoices as v (v.path)}<option value={v.path}>{v.group}: {v.label}</option>{/each}
						</select>
					{/if}
					<input bind:this={shownInput} bind:value={shownDraft} class="field shown-path" aria-label="Output path to show" aria-invalid={shownError !== ''} placeholder="steps.build.output.url" oninput={() => (shownError = '')} onkeydown={shownKey} />
					<span class="shown-buttons">
						<button type="button" class="fix" onclick={() => addShown(shownDraft)}>Add</button>
						<button type="button" class="fix" onclick={() => (addingShown = false)}>Cancel</button>
					</span>
					{#if shownError}<p class="shown-error" role="alert">{shownError}</p>{/if}
				</div>
			{/if}
		</div>
	{/if}
	{#if gate && !readonly && !addingShown && shown.length < MAX_SHOW_OUTPUTS}
		<button type="button" class="show-output" onpointerdown={keepFocus} aria-label="Show an output to the person answering {step.title}" onclick={startShown}>+ Output to show</button>
	{/if}

	{#if !hasOutputs && !readonly}
		<!-- The ghost output node: shown with the actions, it turns the step into a structured output step. -->
		<div class="ghost-wrap">
			<button type="button" class="ghost-output" onpointerdown={keepFocus} aria-label="Add a field to {step.title}" onclick={addField}>+ Field</button>
		</div>
	{/if}
	{#if !hasOutputs}
		<!-- IMM-3250: the implicit output: the step's own (Any) route, unlabelled, on the card's bottom edge. -->
		<div class="own-port" data-testid="output-port">
			<OutputNode name="Output of {step.title || UNTITLED}" value={step.then} choices={ownThens} {readonly} route={routeKey(step.id, null)} repeat={repeatRoute ? { back: repeatRoute.first, name: repeatRoute.name } : undefined} onthen={onthen ? (t) => onthen(null, t) : undefined} />
		</div>
	{/if}
</div>

{#if gate}
	<!-- IMM-3230: a gate's shared fields, then its answers as its exits. -->
	{#if gateFieldOutcomes.length > 0}
		<Outcomes bind:this={gateOutputs} {readonly} mode="fields" {reserved} {variables} stepTitle={step.title} outcomes={gateFieldOutcomes} onchange={gateFieldsChange} />
	{/if}
	<Outcomes bind:this={outputs} {readonly} mode="answers" stepTitle={step.title} outcomes={step.outcomes} onchange={(outcomes, unnamed) => onchange({ outcomes }, unnamed)} {thens} stepId={step.id} {onthen} {repeatRoute} />
	{#if !repeats && !thens?.length}
		<!-- IMM-3230: outside a Repeat's until the answer is recorded and the run goes on to the next step whatever it is. IMM-3237: unless each answer says where it goes. -->
		<p class="gate-note" data-testid="gate-continues">Every answer continues to the next step</p>
	{/if}
{:else if hasOutputs}
	<!-- IMM-3237, IMM-3250: the step's own (Any) route is a node here too: the implicit output's, or "other". -->
	<Outcomes bind:this={outputs} {readonly} {reserved} {variables} stepTitle={step.title} outcomes={step.outcomes} onchange={(outcomes, unnamed) => onchange({ outcomes }, unnamed)} {onforeach} {thens} stepId={step.id} {onthen} own ownThen={step.then} {ownThens} {repeatRoute} />
{/if}
{#if showMenu && runMenu && run}
	<!-- IMM-3213: the run menu hangs beside the card; a bridge of padding keeps the hover while the pointer crosses. -->
	<div bind:this={menuEl} class="run-menu" class:left={menuLeft} role="region" aria-label="Run details for {step.title || UNTITLED}">
		<div class="run-menu-panel">{@render runMenu(step, run, closeRun)}</div>
	</div>
{/if}
{#if sheet && runMenu && run}
	<!-- IMM-3213: on a phone a tap opens the same content as a sheet from the bottom. -->
	<div bind:this={sheetEl} class="run-sheet" role="dialog" aria-modal="false" aria-label="Run details for {step.title || UNTITLED}">
		<div class="sheet-bar">
			<span class="sheet-grip" aria-hidden="true"></span>
			<button bind:this={closeButton} type="button" class="icon" aria-label="Close run details" onclick={() => (selected = false)}>
				<svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
			</button>
		</div>
		{@render runMenu(step, run, closeRun)}
	</div>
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

	/* IMM-3213: the run menu sits over what is below, beside the card. */
	.step {
		position: relative;
	}

	/* A step: a raised card with the step colour down its left edge (--wf-step, set by the graph). */
	.card {
		position: relative;
		display: grid;
		gap: var(--space-xxs);
		box-sizing: border-box;
		width: auto;
		padding: 0.5625rem 0.5625rem 0.5625rem 0.625rem;
		border: 1px solid var(--divider);
		border-left: 3px solid var(--wf-step, var(--tone-blue));
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		box-shadow: 0 1px 2px var(--shadow);
	}

	/* IMM-3230: an approval gate: the gate colour down its left edge (--wf-gate, set by the graph). */
	.card.gate {
		border-left-color: var(--wf-gate, var(--tone-orange));
	}

	.card.gate.empty {
		border-left-color: color-mix(in srgb, var(--wf-gate, var(--tone-orange)) 35%, transparent);
	}

	/* IMM-3230: a quiet note under a gate's answers: in a plain row they all continue. */
	.gate-note {
		margin: 0;
		padding: 0.125rem 0.375rem 0;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	/* IMM-3243: the settings that are set, under the prompt; it opens them. */
	.settings-summary {
		justify-self: start;
		max-width: 100%;
		margin: 0;
		padding: 0.125rem var(--space-xxs);
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		font: inherit;
		font-size: var(--text-s);
		text-align: left;
		overflow-wrap: anywhere;
	}

	button.settings-summary {
		cursor: pointer;
	}

	button.settings-summary:hover,
	button.settings-summary:focus-visible {
		background: var(--hover);
	}

	/* IMM-3243: the summary, and the menu's items (Settings among them), take a 44px floor on a touch screen. */
	@media (pointer: coarse) {
		.settings-summary {
			min-height: var(--touch, 44px);
		}

		.menu-item {
			min-height: var(--touch, 44px);
		}
	}

	/* IMM-3228: the yield mark of a prompt step, above its title. */
	.yield-line {
		margin: 0;
		padding: 0 var(--space-xxs);
	}

	/* IMM-3252: the type selector over the title, clear of the hover actions on the right. */
	.kind-row {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		padding-right: 6rem;
	}

	/* IMM-3230: the gate's kind over its title: its glyph and Approval, in the gate colour. */
	.kind {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		margin: 0;
		padding: 0 var(--space-xxs);
		color: var(--wf-gate, var(--tone-orange));
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
	}

	/* IMM-3230: the outputs a gate shows, a compact list under its message. */
	.shown {
		display: grid;
		gap: 0.1875rem;
		padding: 0 var(--space-xxs);
		font-size: var(--text-s);
	}

	.shown-head {
		margin: 0;
		color: var(--ink-dim);
	}

	.shown-list {
		display: flex;
		flex-wrap: wrap;
		gap: 0.1875rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.shown-item {
		display: inline-flex;
		align-items: center;
		gap: 0.125rem;
		max-width: 100%;
		padding: 0 0 0 var(--space-xxs);
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
	}

	.shown-item code {
		font-family: var(--font-mono);
		font-size: 0.95em;
		overflow-wrap: anywhere;
	}

	.shown-remove {
		width: 1.5rem;
		height: 1.5rem;
	}

	.shown-add {
		display: grid;
		gap: 0.1875rem;
	}

	.shown-add select {
		font: inherit;
		max-width: 100%;
	}

	.shown-path {
		font-family: var(--font-mono);
		font-size: var(--text-s);
	}

	.shown-buttons {
		display: flex;
		gap: 0.1875rem;
	}

	.shown-error {
		margin: 0;
		color: var(--red);
	}

	.show-output {
		justify-self: start;
		padding: 0.125rem var(--space-xxs);
		border: 1px dashed transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		font: inherit;
		font-size: var(--text-s);
		cursor: pointer;
	}

	.show-output:hover,
	.show-output:focus-visible {
		border-color: color-mix(in srgb, var(--wf-gate, var(--tone-orange)) 55%, transparent);
		color: var(--wf-gate, var(--tone-orange));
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
		padding: 0.1875rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		box-shadow: 0 4px 12px var(--shadow);
	}

	.menu-item {
		display: block;
		width: 100%;
		padding: var(--space-xxs) 0.375rem;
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

	.menu-item[aria-disabled='true'] {
		cursor: not-allowed;
		opacity: 0.45;
	}

	.menu-item:hover,
	.menu-item:focus-visible {
		background: var(--hover);
	}

	/* The ghost output tab hangs from the card's bottom edge (in the gap before the next row), shown with the
	   actions. It is part of the card, so moving the pointer down onto it keeps the card hovered. IMM-3250: on the
	   right, clear of the output node in the middle. */
	.ghost-wrap {
		position: absolute;
		top: 100%;
		right: 0.75rem;
		z-index: 1;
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

	/* IMM-3250: the implicit output's node, centred on the card's bottom edge, where the connector below starts. */
	.own-port {
		position: absolute;
		left: 50%;
		bottom: 0;
		z-index: 2;
		display: flex;
		transform: translate(-50%, 50%);
	}

	/* Like an output tab: hanging from the card's bottom edge. */
	.ghost-output {
		padding: 0.125rem var(--space-s) 0.2rem;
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
		padding: 0.1875rem var(--space-xxs);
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
		padding: 0.1875rem var(--space-xxs);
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
		padding: 0.1875rem var(--space-xxs);
		border: 1px solid transparent;
	}

	.prompt.placeholder {
		color: var(--ink-dim);
	}

	/* IMM-3200: a placeholder in the read view: an input (the inputs panel's colour), a step's value, or red. */
	.chip {
		padding: 0 0.1875rem;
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
		background: color-mix(in srgb, var(--wf-variable) 9%, transparent);
		color: var(--wf-variable);
	}

	.chip.bad {
		background: color-mix(in srgb, var(--red) 9%, transparent);
		color: var(--red);
	}

	.prompt-note {
		margin: 0;
		padding: 0 var(--space-xxs);
		font-size: var(--text-s);
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.fix {
		min-height: 2rem;
		padding: 0.125rem 0.375rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		font-family: var(--font-mono);
		cursor: pointer;
	}

	.fix:hover,
	.fix:focus-visible {
		background: var(--hover);
	}

	/* IMM-3200: the `{{` list hangs under the prompt field, as PromptField's. */
	.prompt-wrap {
		position: relative;
	}

	.suggestions {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 3;
		box-sizing: border-box;
		min-width: 100%;
		max-width: 24rem;
		max-height: 14rem;
		overflow-y: auto;
		margin: 0.125rem 0 0;
		padding: 0.1875rem;
		list-style: none;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		box-shadow: 0 4px 12px var(--shadow);
		font-size: var(--text-s);
	}

	.suggestions[hidden] {
		display: none;
	}

	.suggestions li {
		min-height: 2.25rem;
		padding: var(--space-xxs) 0.375rem;
		box-sizing: border-box;
		border-radius: var(--radius-xs);
		overflow-wrap: anywhere;
		cursor: pointer;
	}

	.suggestions li.active {
		background: var(--hover);
		outline: 2px solid var(--wf-step, var(--tone-blue));
		outline-offset: -2px;
	}

	.suggestions .label {
		font-weight: var(--font-semibold);
	}

	.suggestions code {
		color: var(--ink-dim);
	}

	/* IMM-3214: the card whose agent stream is open in the popout: a subtle ring outside its own border. */
	.card.streaming {
		outline: 2px solid color-mix(in srgb, var(--accent) 45%, transparent);
		outline-offset: 3px;
	}

	/* IMM-3213: run mode. The card takes its state's tone down its left edge; the badge sits in its top-right corner. */
	.card.in-run {
		--run-tone: var(--ink-dim);
		transition: opacity 160ms ease, border-color 160ms ease;
	}

	.card[data-run-state='running'] {
		--run-tone: var(--tone-blue);
		border-left-color: var(--run-tone);
		box-shadow: 0 0 0 1px color-mix(in srgb, var(--run-tone) 35%, transparent), 0 1px 2px var(--shadow);
	}

	.card[data-run-state='finished'] {
		--run-tone: var(--tone-green);
		border-left-color: var(--run-tone);
	}

	.card[data-run-state='failed'] {
		--run-tone: var(--red);
		border-color: color-mix(in srgb, var(--run-tone) 55%, transparent);
		border-left-color: var(--run-tone);
		background: color-mix(in srgb, var(--run-tone) 6%, var(--surface-raised));
	}

	.card[data-run-state='cancelled'] {
		border-left-color: var(--ink-dim);
		color: var(--ink-dim);
		opacity: 0.75;
	}

	.card[data-run-state='waiting'] {
		--run-tone: var(--tone-amber);
		border-color: color-mix(in srgb, var(--run-tone) 55%, transparent);
		border-left-color: var(--run-tone);
		animation: run-pulse 1.6s ease-in-out infinite;
	}

	.card[data-run-state='pending'],
	.card[data-run-state='skipped'] {
		border-left-color: var(--divider);
		box-shadow: none;
		opacity: 0.55;
	}

	/* Not reached (the flow went another way), set apart from not started: a dashed outline, fainter still. */
	.card[data-run-state='skipped'] {
		border-style: dashed;
		opacity: 0.45;
	}

	/* On the card's top edge, as the actions are while editing, so it never covers the title. */
	.run-badge {
		position: absolute;
		top: 0;
		right: 0.5rem;
		z-index: 1;
		transform: translateY(-50%);
		display: inline-flex;
		align-items: center;
		gap: 0.1875rem;
		min-height: 1.5rem;
		padding: 0.125rem 0.375rem;
		border: 1px solid color-mix(in srgb, var(--run-tone) 40%, transparent);
		border-radius: var(--radius-xs);
		background: color-mix(in srgb, var(--run-tone) 9%, var(--surface-raised));
		color: var(--run-tone);
		font: inherit;
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		white-space: nowrap;
		cursor: pointer;
	}

	.run-badge:hover,
	.run-badge:focus-visible {
		background: color-mix(in srgb, var(--run-tone) 22%, var(--surface-raised));
	}

	.run-badge .mark {
		stroke: var(--surface-raised);
	}

	.run-badge .ring {
		animation: run-spin 900ms linear infinite;
	}

	.run-time {
		font-variant-numeric: tabular-nums;
	}

	.rounds {
		padding-left: 0.1875rem;
		border-left: 1px solid color-mix(in srgb, var(--run-tone) 35%, transparent);
	}

	@keyframes run-spin {
		to {
			transform: rotate(360deg);
		}
	}

	@keyframes run-pulse {
		0%,
		100% {
			box-shadow: 0 0 0 0 color-mix(in srgb, var(--run-tone) 40%, transparent);
		}
		50% {
			box-shadow: 0 0 0 6px color-mix(in srgb, var(--run-tone) 0%, transparent);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.run-badge .ring,
		.card[data-run-state='waiting'] {
			animation: none;
		}
	}

	.run-menu {
		position: absolute;
		top: 0;
		left: 100%;
		z-index: 20;
		padding-left: 0.375rem;
	}

	/* No room on the right: it hangs to the card's left instead. */
	.run-menu.left {
		right: 100%;
		left: auto;
		padding-right: 0.375rem;
		padding-left: 0;
	}

	.run-menu-panel {
		box-sizing: border-box;
		width: 20rem;
		max-width: 80vw;
		max-height: 28rem;
		overflow: auto;
		padding: 0.5625rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		box-shadow: 0 4px 12px var(--shadow);
	}

	.run-sheet {
		position: fixed;
		left: 0;
		right: 0;
		bottom: 0;
		z-index: 60;
		box-sizing: border-box;
		max-height: 75dvh;
		overflow: auto;
		padding: 0.375rem 0.75rem 0.75rem;
		border-top: 1px solid var(--divider);
		border-radius: var(--radius-m) var(--radius-m) 0 0;
		background: var(--page);
		color: var(--ink);
		box-shadow: 0 -6px 24px var(--shadow);
	}

	.sheet-bar {
		display: flex;
		align-items: center;
		justify-content: flex-end;
		position: relative;
		min-height: 2rem;
	}

	.sheet-grip {
		position: absolute;
		left: 50%;
		width: 2.5rem;
		height: 4px;
		transform: translateX(-50%);
		border-radius: 999px;
		background: var(--divider);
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
