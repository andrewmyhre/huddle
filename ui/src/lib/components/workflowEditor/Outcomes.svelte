<script lang="ts">
	import { getContext, onMount, tick } from 'svelte';
	import { addField as withField, addOutcome as withOutcome, isListField, newField, newOutcome, newSubField, OUTPUT_TYPES, SUB_FIELD_TYPES, tidyOutcomes, typeMark, UNTITLED, type Outcome, type OutputFieldDraft, type OutputType, type RepeatRoute, type SubFieldDraft, type SubFieldType, type Then, type ThenChoice } from './flow';
	import { conditionProblem, MAX_FIELD_DESCRIPTION, MAX_FIELD_LABEL, MAX_OUTPUT_FIELDS, OBJECT_EMPTY, OBJECT_FULL } from './fieldRules';
	import { autosize } from './autosize';
	import { clearOf, panelOffset } from './panelPosition';
	import { scrollParent } from './autoscroll';
	import { routeKey } from './branches';
	import OutputNode from './OutputNode.svelte';
	import { NAMING, type Naming, type Unnamed } from './history';

	/**
	 * A step's outputs as outcomes (IMM-3196): one section joined to the step card's bottom edge, as wide as the card,
	 * so it reads as part of the step. The agent picks exactly one outcome per run, so each named outcome is a row that
	 * reads as an exit ("→ Approved"), with its own fields beneath it. A step with no named outcome has one implicit
	 * outcome, drawn as just its fields with no header.
	 *
	 * Outcome and field names are edited in place like the step's title: click or tap to edit, Enter or leaving the
	 * field saves, Escape cancels, and a new one left unnamed is dropped. Hovering, focusing or tapping a field shows
	 * its toolbar (Text, Number, List, For each on a list, remove). Ghosts, shown with the step's other hover
	 * controls, add a field under an outcome's fields (+ field) and an outcome at the bottom (+ Output, IMM-3250). Adding a
	 * second outcome names the implicit one Done; removing back to a lone Done makes it implicit again.
	 *
	 * IMM-3230: an approval gate uses it twice. `mode` answers draws its answers: named outcomes with no fields (a gate's
	 * fields are shared; the server refuses one naming an answer), + Answer to add one, and no remove on the last one,
	 * since a gate always has one. `mode` fields draws its shared fields as an implicit outcome, with no + Outcome, and
	 * `reserved` refuses a name with a reason shown under it (a gate's comment).
	 *
	 * IMM-3237: with `thens`, each named outcome (or answer) may lead somewhere of its own: Next, End, or a row entry of
	 * the step's scope to go to or loop back to. IMM-3250: the outputs sit side by side in a row along the card's
	 * bottom edge, centred as a group; each is a column of its label, its fields, then a circular node (OutputNode) on
	 * the bottom edge, where its connector starts and whose menu picks its target; `stepId` keys its
	 * route, so FlowGraph draws its branch from the node. The word is Output in the editor (Answer for a gate's), though
	 * the model still calls them outcomes. With `own`, the step's own (Any) route is a node too: the implicit output's,
	 * unlabelled, or beside named outputs a subtle "Other" node (IMM-3273): the built-in catch-all for when the agent picks
	 * none of the named outputs, always there when the step can route its own output, going to Next unless set, and
	 * not removable.
	 *
	 * IMM-3234: with `variables`, each field's toolbar has Make variable, a toggle that promotes the field to a workflow
	 * variable later steps read as `{{name}}`. A promoted field shows its `{{name}}` beside its type. The toggle is
	 * disabled on a yielding step, saying why; a name the server would refuse (an input's, another step's variable,
	 * a reserved one) is refused in place, in its words.
	 *
	 * IMM-3245: the types are Text, Number, Yes/no and Object, each optionally a list (IMM-3274). An object shows how many fields its
	 * objects have ("3 fields"); pressing it expands them in place under the field, where each is named in place, given a
	 * type from a small menu and removed, and "+ field" adds one up to the server's 20. A field's description is what
	 * the agent reads: Describe in its toolbar, or a press on the description shown under it, edits it in place (Enter
	 * or leaving saves, Shift+Enter adds a line, Escape cancels), as an input's description is edited.
	 *
	 * IMM-3244: on a prompt step (`mode` outcomes) a named output's condition, the text telling the agent when to pick it,
	 * shows as a small "if ..." line under its label. A press on it edits it in place, as a description is (emptied, it is
	 * cleared); "if" in the label's menu adds one. Over the server's 1000 characters or with a NUL it is kept, shown red with
	 * the server's words, and saving pauses until it is fixed. A gate's or Workflow step's answers keep theirs, unshown: the
	 * engine reads a condition only on a prompt step.
	 */
	let {
		stepTitle,
		outcomes,
		onchange,
		onforeach,
		readonly = false,
		mode = 'outcomes',
		reserved,
		keepOne = true,
		thens,
		onthen,
		stepId,
		own = false,
		ownThen,
		ownThens,
		repeatRoute,
		variables
	}: {
		stepTitle: string;
		outcomes: Outcome[];
		/** IMM-3201: `unnamed` marks an add not yet named, or its undoing, so the page keeps the add and its name as one undo entry. */
		onchange: (outcomes: Outcome[], unnamed?: Unnamed) => void;
		/** Fan out over a list field: a for-each after the step (IMM-3184). */
		onforeach?: (fieldId: string) => void;
		/** For reading only (IMM-3189): names as text, no toolbars, no ghosts. */
		readonly?: boolean;
		/** IMM-3230: a prompt step's outcomes, or a gate's answers or shared fields (see above). */
		mode?: 'outcomes' | 'answers' | 'fields';
		/** IMM-3230: why a field may not take a name, shown under it, or ''. */
		reserved?: (label: string, id: string) => string;
		/** IMM-3227: in answers mode, whether the last answer stays (a gate's); a Workflow step may have none. */
		keepOne?: boolean;
		/** IMM-3237: where a named outcome may lead (flow.ts thenChoices); no select when unset or empty. */
		thens?: ThenChoice[];
		/** IMM-3237: a named outcome's target picked; IMM-3250: null the step's own (Any) route. */
		onthen?: (outcomeId: string | null, then: Then) => void;
		/** IMM-3238: the step's id, which keys each outcome's route (branches.ts routeKey). */
		stepId?: string;
		/** IMM-3250: whether the step's own (Any) route is drawn as a node here (not a gate's). */
		own?: boolean;
		/** IMM-3250: the step's own target; unset is Next. */
		ownThen?: Then;
		/** IMM-3250: where the own route may lead (flow.ts thenChoices, empty where it may not), unset when unknown. */
		ownThens?: ThenChoice[];
		/** IMM-3250: on a Repeat's last step, its first step (id and words) and the until answer: the Repeat routes the nodes. */
		repeatRoute?: RepeatRoute;
		/**
		 * IMM-3234: the promote toggle: each field's name, why it may not be a variable ('' when it may), why none of
		 * the step's may ('' unless it yields), and whether a field has been saved. No toggle when unset.
		 */
		variables?: { name: (fieldId: string) => string; problem: (fieldId: string) => string; blocked: string; saved?: (fieldId: string) => boolean };
	} = $props();

	/** IMM-3234: a promotion just refused, with the server's words, shown under its field until the next edit. */
	let varRefused: { id: string; text: string } | null = $state(null);

	/** IMM-3230: what an outcome is called here. */
	const OTHER_HINT = 'Other: when the agent picks none of the named outputs';
	const noun = $derived(mode === 'answers' ? 'answer' : 'output');
	/** IMM-3244: whether named outputs show and edit their conditions (a prompt step's only). */
	const conditions = $derived(mode === 'outcomes');
	const Noun = $derived(mode === 'answers' ? 'Answer' : 'Output');
	/** IMM-3250: output nodes, none for a gate's shared fields. */
	const nodes = $derived(mode !== 'fields');
	const named = $derived(outcomes.some((o) => o.label !== null));
	/** IMM-3273: "Other" is built in: shown whenever the step has a named output and may route its own (no choices means it may not). */
	const showOther = $derived(own && named && (ownThens === undefined || ownThens.length > 0));
	const title = $derived(stepTitle || UNTITLED);
	/** IMM-3250: a named output's choices: its own when the step may route them, else (unknown) none said. */
	const choicesOf = (o: Outcome) => (o.label === null ? (own ? ownThens : undefined) : thens);
	const thenOf = (o: Outcome) => (o.label === null ? ownThen : o.then);
	const nodeName = (o: Outcome) => (o.label === null ? `Output of ${title}` : `Output ${outcomeName(o)}`);
	/** IMM-3250: on a Repeat's last step, the until answer leaves and every other output goes back to the first step. */
	const repeatOf = (o: Outcome | null) => (!repeatRoute ? undefined : o !== null && o.label !== null && o.id === repeatRoute.until ? ('leave' as const) : { back: repeatRoute.first, name: repeatRoute.name });
	const routeOf = (o: Outcome) => (stepId === undefined ? undefined : routeKey(stepId, o.label === null ? null : o.id));
	/** IMM-3250: the columns in the row: each output, and "other" when shown. Past 3, the card may grow wider (see the CSS). */
	const cols = $derived(outcomes.length + (nodes && showOther ? 1 : 0));

	/** IMM-3250: how far under the card the lines from the next-step nodes meet, on their way down the centre to the next step. */
	const MERGE = 6;
	let mergeEl: SVGSVGElement | undefined = $state();
	/** IMM-3250: the merge lines (an SVG path in the merge's own box, which starts at the section's bottom edge), or ''. */
	let merge = $state('');

	/**
	 * IMM-3250: from each node that goes on to the next step, a line down to MERGE under the card, then across to the
	 * card's centre, where the line into the next step starts. Measured, since the columns are as wide as their contents.
	 */
	function measureMerge() {
		if (!root || !mergeEl) {
			merge = '';
			return;
		}
		const at = mergeEl.getBoundingClientRect();
		const box = root.getBoundingClientRect();
		const cx = (box.left + box.right) / 2 - at.left;
		const all = [...root.querySelectorAll<HTMLElement>('[data-testid="output-node"]')].map((el) => {
			const r = el.getBoundingClientRect();
			return { x: (r.left + r.right) / 2 - at.left, y: r.bottom - at.top, next: el.dataset.thenKind === 'next' };
		});
		// A row that wrapped (more outputs than fit) leaves some nodes above others: only the bottom line's are drawn, so
		// no line crosses the labels below them.
		const foot = Math.max(...all.map((p) => p.y));
		const pts = all.filter((p) => p.next && p.y >= foot - 2);
		if (pts.length === 0) {
			merge = '';
			return;
		}
		const lo = Math.min(cx, ...pts.map((p) => p.x));
		const hi = Math.max(cx, ...pts.map((p) => p.x));
		merge = pts.map((p) => `M${p.x} ${p.y}V${MERGE}`).join('') + (hi - lo > 0.5 ? `M${lo} ${MERGE}H${hi}` : '');
	}

	$effect(() => {
		void outcomes;
		void ownThen;
		void showOther;
		void thens;
		void repeatRoute;
		void readonly;
		let live = true;
		tick().then(() => live && measureMerge());
		return () => {
			live = false;
		};
	});

	onMount(() => {
		if (typeof ResizeObserver === 'undefined' || !root) return;
		const ro = new ResizeObserver(() => measureMerge());
		ro.observe(root);
		return () => ro.disconnect();
	});

	/** IMM-3230: a gate keeps at least one answer, so its last has no remove. */
	const removable = $derived(mode !== 'answers' || !keepOne || outcomes.filter((o) => o.label !== null).length > 1);
	/** IMM-3230: the reason the field name being edited is refused, shown under it. */
	let refused = $state('');

	/** IMM-3245: also a field's description, or one of a list of objects' fields (`sub`) or its description (`subdesc`), by id. */
	type Editing = { kind: 'field' | 'outcome' | 'description' | 'sub' | 'subdesc' | 'condition'; id: string };
	let editing: Editing | null = $state(null);
	/**
	 * The field or outcome last pressed: its toolbar stays open until a press lands outside the outputs (IMM-3187). A
	 * touch screen has no hover, and a tapped button may not take focus (iOS), so hover and focus alone would hide the
	 * toolbar mid-tap.
	 */
	let selected: string | null = $state(null);
	let root: HTMLElement | undefined = $state();
	let draft = $state('');
	/**
	 * Why the name being edited was refused (IMM-3196): another field or outcome of the step already has it. Not shown:
	 * the input turns red, and this is its accessible description, announced politely.
	 */
	let clash = $state('');
	const uid = $props.id();
	let input: HTMLInputElement | HTMLTextAreaElement | undefined = $state();
	/** IMM-3245: the lists of objects whose fields are shown, by field id. */
	let open: string[] = $state([]);
	/** IMM-3245: a list of objects whose 21st field was refused, with the server's words shown under its fields. */
	let subRefused: string | null = $state(null);

	/**
	 * Pressing a toolbar button or a ghost keeps focus where it is (IMM-3187). Otherwise the press blurs the name being
	 * edited, which saves it and re-renders, the layout shifts, and the click lands beside the button it was meant for.
	 */
	const keepFocus = (e: PointerEvent) => e.preventDefault();

	/**
	 * IMM-3270: a field's panel is centred on its step and kept inside it, inside the graph's scroll box and clear of the
	 * editor's floating right-hand panel (the toolbar over the graph's top-right corner). Placed when a field is entered,
	 * focused or pressed (the panel is measured as it is about to show), and again for the selected field, which keeps its
	 * panel open, when the step changes width or the window is resized.
	 */
	function place(row: HTMLElement) {
		const tools = row.querySelector<HTMLElement>(':scope > .tools');
		const box = row.closest<HTMLElement>('.step') ?? row.closest<HTMLElement>('.outcomes');
		if (!tools || !box) return;
		tools.style.left = '0px';
		const b = box.getBoundingClientRect();
		const r = row.getBoundingClientRect();
		const scroller = scrollParent(row);
		const page = scroller === document.scrollingElement || scroller === document.documentElement || scroller === document.body;
		const s = page ? null : scroller.getBoundingClientRect();
		const view = s ? { left: Math.max(0, s.left), right: Math.min(document.documentElement.clientWidth || window.innerWidth, s.right) } : { left: 0, right: document.documentElement.clientWidth || window.innerWidth };
		const o = document.querySelector<HTMLElement>('[data-testid="editor-panel"]')?.getBoundingClientRect();
		const top = r.bottom;
		const fits = clearOf(view, o ? { left: o.left, right: o.right, top: o.top, bottom: o.bottom } : null, { top, bottom: top + tools.offsetHeight });
		tools.style.left = `${panelOffset(r.left, tools.offsetWidth, { left: b.left, right: b.right }, fits)}px`;
	}

	const placeTools = (e: Event) => place(e.currentTarget as HTMLElement);
	const placeSelected = () => {
		if (selected && root) {
			const row = root.querySelector<HTMLElement>('.field.selected');
			if (row) place(row);
		}
	};

	// The selected field's panel stays open, so it is placed again when its field, the list or the step changes.
	$effect(() => {
		void selected;
		void outcomes;
		void draft;
		let live = true;
		tick().then(() => live && placeSelected());
		return () => {
			live = false;
		};
	});

	$effect(() => {
		if (typeof ResizeObserver === 'undefined' || !root) return;
		const step = root.closest<HTMLElement>('.step');
		if (!step) return;
		const ro = new ResizeObserver(placeSelected);
		ro.observe(step);
		return () => ro.disconnect();
	});

	function outside(e: PointerEvent) {
		if (root && e.target instanceof Node && !root.contains(e.target)) selected = null;
	}

	const nameOf = (f: OutputFieldDraft) => f.label || 'Unnamed field';
	const outcomeName = (o: Outcome) => o.label || `Unnamed ${noun}`;
	/** IMM-3274: a list shows its type's glyph in brackets: `[Aa]` is a list of text. */
	const markOf = (t: OutputType, list?: boolean) => typeMark(t, list);
	const labelOf = (t: OutputType, list?: boolean) => {
		const label = OUTPUT_TYPES.find((o) => o.value === t)?.label ?? '';
		return list ? `${label} list` : label;
	};
	/** What an object's fields belong to: each item of a list of objects, or the object itself. */
	const itemOf = (f: OutputFieldDraft) => (f.list ? `each ${nameOf(f)} item` : nameOf(f));
	const isEditing = (kind: Editing['kind'], id: string) => editing?.kind === kind && editing.id === id;

	/** IMM-3201: the page's registry of the name in progress, and whether a change of this component's own is being sent. */
	const naming = getContext<Naming | undefined>(NAMING);
	let sending = false;

	/**
	 * Every change to the outcomes goes through here, so a lone Done with fields is implicit whatever the edit (IMM-3196), unless it is a saved answer (IMM-3197).
	 * IMM-3201: returns the outcomes sent, so a change made right after one (a name finished first) builds on it.
	 */
	function change(next: Outcome[], unnamed?: Unnamed): Outcome[] {
		const tidy = tidyOutcomes(next);
		sending = true;
		try {
			if (unnamed) onchange(tidy, unnamed);
			else onchange(tidy);
		} finally {
			sending = false;
		}
		return tidy;
	}
	const mapFields = (fn: (fields: OutputFieldDraft[]) => OutputFieldDraft[], from = outcomes) => from.map((o) => ({ ...o, fields: fn(o.fields) }));
	const withoutField = (id: string, from = outcomes) => mapFields((fs) => fs.filter((f) => f.id !== id), from);
	const withoutOutcome = (id: string, from = outcomes) => from.filter((o) => o.id !== id);
	const findField = (id: string, from = outcomes) => from.flatMap((o) => o.fields).find((f) => f.id === id);
	/** IMM-3245: a list of objects' field by id, and the field holding it. */
	const findSub = (id: string, from = outcomes): { field: OutputFieldDraft; sub: SubFieldDraft } | undefined => {
		for (const f of from.flatMap((o) => o.fields)) {
			const sub = f.fields?.find((x) => x.id === id);
			if (sub) return { field: f, sub };
		}
		return undefined;
	};
	/** IMM-3245: the outcomes with one list of objects' fields changed. */
	const mapSubs = (fieldId: string, fn: (subs: SubFieldDraft[]) => SubFieldDraft[], from = outcomes) => mapFields((fs) => fs.map((f) => (f.id === fieldId ? { ...f, fields: fn(f.fields ?? []) } : f)), from);
	/** IMM-3245: the outcomes with one list of objects' field changed. */
	const updateSub = (id: string, patch: Partial<SubFieldDraft>, from = outcomes) => {
		const at = findSub(id, from);
		return at ? mapSubs(at.field.id, (ss) => ss.map((x) => (x.id === id ? { ...x, ...patch } : x)), from) : from;
	};
	const withoutSub = (id: string, from = outcomes) => {
		const at = findSub(id, from);
		return at ? mapSubs(at.field.id, (ss) => ss.filter((x) => x.id !== id), from) : from;
	};
	/** IMM-3201: a field or outcome added and not yet named: changes to it are part of its add. IMM-3245: or a list of objects' field. */
	const blank = (id: string, from = outcomes) => findField(id, from)?.label === '' || from.find((o) => o.id === id)?.label === '' || findSub(id, from)?.sub.label === '';

	/**
	 * IMM-3201: while an added field or outcome is named, the page may ask for its name to be finished before another
	 * edit (a drag, a step deleted, a menu action), so the add and its name are one undo entry before that edit. A change
	 * this component sends itself is not another edit: it finishes its own name first where it must.
	 */
	$effect(() => {
		if (!naming || readonly || editing === null || !blank(editing.id)) return;
		return naming.hold(() => {
			if (!sending) commit(true);
		});
	});

	async function edit(kind: Editing['kind'], id: string, label: string) {
		if (readonly) return;
		varRefused = null;
		// IMM-3201: a name being edited elsewhere in the outputs is finished first, not left behind half done.
		if (editing && !isEditing(kind, id)) commit(true);
		draft = label;
		clash = '';
		refused = '';
		editing = { kind, id };
		await tick();
		input?.focus();
		// IMM-3245: a description is added to, so the caret goes to its end; a name is replaced, so it is selected.
		if (kind === 'description' || kind === 'subdesc' || kind === 'condition') input?.setSelectionRange(input.value.length, input.value.length);
		else input?.select();
	}

	/** Add a field to an outcome (null: the last) and start naming it. */
	export async function addField(outcomeId: string | null = null) {
		// IMM-3201: a name being edited is committed first, so it is its own undo entry, not part of this add.
		const base = commit(true);
		const f = newField();
		change(withField(base, outcomeId, f), 'add');
		await tick();
		await edit('field', f.id, '');
	}

	/** Add an outcome (the implicit one becomes Done) and start naming it. */
	export async function addOutcome() {
		const base = commit(true);
		const o = newOutcome();
		change(withOutcome(base, o), 'add');
		await tick();
		await edit('outcome', o.id, '');
	}

	const same = (a: string | null, b: string) => a !== null && a.trim().toLowerCase() === b.toLowerCase();

	/**
	 * Names are unique within a step, case-insensitively (IMM-3196, as the server requires, IMM-3195): a field's among
	 * all its fields across outcomes, an outcome's among its outcomes. A clash is refused in place: the input turns red
	 * and Enter keeps editing; leaving the input cancels, as Escape does, so nothing is left half-edited.
	 */
	function taken(kind: Editing['kind'], id: string, label: string): string {
		if (label === '') return '';
		if (kind === 'field') return outcomes.some((o) => o.fields.some((f) => f.id !== id && same(f.label, label))) ? 'Another field of this step is called that' : '';
		return outcomes.some((o) => o.id !== id && same(o.label, label)) ? `Another ${noun} of this step is called that` : '';
	}

	/** Saves the name being edited (`leaving`: cancels it when refused). IMM-3201: returns the outcomes after it. */
	function commit(leaving = false): Outcome[] {
		if (editing === null) return outcomes;
		const { kind, id } = editing;
		// IMM-3245: a description keeps its lines, less trailing space; the server's 500 characters is the box's cap.
		if (kind === 'description' || kind === 'subdesc') {
			editing = null;
			// IMM-3244: cut by code points, as the server counts, so an emoji is never split.
			const description = Array.from(draft.replace(/\s+$/, '')).slice(0, MAX_FIELD_DESCRIPTION).join('');
			const cur = kind === 'description' ? findField(id) : findSub(id)?.sub;
			if (!cur || description === (cur.description ?? '')) return outcomes;
			return change(kind === 'description' ? mapFields((fs) => fs.map((x) => (x.id === id ? { ...x, description } : x))) : updateSub(id, { description }));
		}
		// IMM-3244: an output's condition, trimmed as the server stores it; emptied, it is cleared. One the server would
		// refuse is kept, so nothing typed is lost, and saving pauses on it.
		if (kind === 'condition') {
			editing = null;
			const condition = draft.trim();
			const o = outcomes.find((x) => x.id === id);
			if (!o || condition === (o.condition ?? '')) return outcomes;
			return change(outcomes.map((x) => (x.id === id ? { ...x, condition } : x)));
		}
		// IMM-3245: a list of objects' field: unique in its object, a blank new one dropped, a named one kept when emptied.
		if (kind === 'sub') {
			const at = findSub(id);
			const label = draft.trim();
			clash = at && label !== '' && at.field.fields!.some((x) => x.id !== id && same(x.label, label)) ? `Another field of ${nameOf(at.field)} is called that` : '';
			if (clash) return leaving ? cancel() : outcomes;
			editing = null;
			if (!at) return outcomes;
			if (label === '') return at.sub.label === '' ? change(withoutSub(id), 'drop') : outcomes;
			return label !== at.sub.label ? change(updateSub(id, { label })) : outcomes;
		}
		const label = draft.trim();
		clash = taken(kind, id, label);
		// IMM-3230: a name the step may not use (a gate's comment) is refused as a clash is, with its reason shown.
		refused = kind === 'field' && !clash && label !== '' && reserved ? reserved(label, id) : '';
		if (refused) clash = refused;
		if (clash) return leaving ? cancel() : outcomes;
		editing = null;
		if (kind === 'field') {
			const f = findField(id);
			if (!f) return outcomes;
			// A field that never got a name is dropped; a named one keeps its name when emptied.
			if (label === '') return f.label === '' ? change(withoutField(id), 'drop') : outcomes;
			return label !== f.label ? change(mapFields((fs) => fs.map((x) => (x.id === id ? { ...x, label } : x)))) : outcomes;
		}
		const o = outcomes.find((x) => x.id === id);
		if (!o) return outcomes;
		if (label === '') return o.label === '' ? change(withoutOutcome(id), 'drop') : outcomes;
		return label !== o.label ? change(outcomes.map((x) => (x.id === id ? { ...x, label } : x))) : outcomes;
	}

	/** Drops the edit (and the item, if it never got a name). IMM-3201: returns the outcomes after it. */
	function cancel(): Outcome[] {
		if (editing === null) return outcomes;
		const { kind, id } = editing;
		editing = null;
		clash = '';
		refused = '';
		if (kind === 'field' && findField(id)?.label === '') return change(withoutField(id), 'drop');
		if (kind === 'sub' && findSub(id)?.sub.label === '') return change(withoutSub(id), 'drop');
		if (kind === 'outcome' && outcomes.find((o) => o.id === id)?.label === '') return change(withoutOutcome(id), 'drop');
		return outcomes;
	}

	/**
	 * IMM-3201: removes a field or outcome. The one being named is cancelled first; a name in progress on another is
	 * finished first, as its own edit, and the removal builds on what that left.
	 */
	function remove(kind: Editing['kind'], id: string) {
		// IMM-3230: a gate's last answer stays.
		if (kind === 'outcome' && !removable) return;
		const base = isEditing(kind, id) ? cancel() : commit(true);
		const present = kind === 'field' ? findField(id, base) !== undefined : base.some((o) => o.id === id);
		if (!present) return;
		change(kind === 'field' ? withoutField(id, base) : withoutOutcome(id, base), blank(id, base) ? 'drop' : undefined);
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

	/** IMM-3275: in a description Enter saves, as leaving does (Ctrl or Cmd with it too); Shift+Enter adds a line. */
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

	const isOpen = (id: string) => open.includes(id);
	/** IMM-3245: shows or hides a list of objects' fields; a name in progress is finished first. */
	function toggleOpen(id: string) {
		if (editing) commit(true);
		subRefused = null;
		open = isOpen(id) ? open.filter((x) => x !== id) : [...open, id];
	}
	/** IMM-3245: "3 fields", what a list of objects' summary reads. */
	const countWords = (n: number) => (n === 0 ? 'no fields' : n === 1 ? '1 field' : `${n} fields`);
	const subName = (s: SubFieldDraft) => s.label || 'Unnamed field';
	/** IMM-3245: the server's words as a sentence. */
	const sentence = (words: string) => `${words[0].toUpperCase()}${words.slice(1)}.`;

	/** IMM-3245: adds a field to a list of objects' objects and starts naming it; past the server's 20 it is refused, saying why. */
	export async function addSub(fieldId: string) {
		const base = commit(true);
		const f = findField(fieldId, base);
		if (!f) return;
		if ((f.fields ?? []).length >= MAX_OUTPUT_FIELDS) {
			subRefused = fieldId;
			return;
		}
		subRefused = null;
		if (!isOpen(fieldId)) open = [...open, fieldId];
		const s = newSubField();
		change(mapSubs(fieldId, (ss) => [...ss, s], base), 'add');
		await tick();
		await edit('sub', s.id, '');
	}

	/** IMM-3245: removes a list of objects' field; the one being named is cancelled first, another name finished first. */
	function removeSub(id: string) {
		subRefused = null;
		const base = isEditing('sub', id) ? cancel() : commit(true);
		if (!findSub(id, base)) return;
		change(withoutSub(id, base), blank(id, base) ? 'drop' : undefined);
	}

	/** IMM-3245: a list of objects' field's type; retyping the one being named is part of its add. */
	function relistSub(id: string, list: boolean) {
		const base = editing && editing.id !== id ? commit(true) : outcomes;
		const at = findSub(id, base);
		if (!at || !!at.sub.list === list) return;
		change(updateSub(id, { list }, base), blank(id, base) ? 'add' : undefined);
	}
	function retypeSub(id: string, type: SubFieldType) {
		const base = editing && editing.id !== id ? commit(true) : outcomes;
		const at = findSub(id, base);
		if (!at || at.sub.type === type) return;
		change(updateSub(id, { type }, base), blank(id, base) ? 'add' : undefined);
	}

	// A step that just got its first output (a field, or a new outcome, IMM-3196): start naming it.
	onMount(() => {
		const unnamed = outcomes.find((o) => o.label === '');
		const fields = outcomes.flatMap((o) => o.fields);
		if (unnamed) edit('outcome', unnamed.id, '');
		else if (fields.length === 1 && fields[0].label === '') edit('field', fields[0].id, '');
	});

	/** IMM-3234: promotes a field to a variable, or stops; a promotion the server would refuse is refused here, saying why. */
	function toggleVariable(id: string) {
		const base = editing && editing.id !== id ? commit(true) : outcomes;
		const f = findField(id, base);
		if (!f || !variables) return;
		if (!f.variable) {
			if (variables.blocked) return;
			const why = variables.problem(id);
			if (why) {
				varRefused = { id, text: why };
				return;
			}
		}
		varRefused = null;
		change(mapFields((fs) => fs.map((x) => (x.id !== id ? x : x.variable ? withoutVariable(x) : { ...x, variable: true })), base));
	}

	/** IMM-3234: a field no longer a variable; one never saved drops its pinned name too, so it follows its label again. */
	const withoutVariable = (f: OutputFieldDraft): OutputFieldDraft => {
		const { variable: _variable, ...rest } = f;
		if (variables?.saved?.(f.id)) return rest;
		const { name: _name, ...unpinned } = rest;
		return unpinned;
	};

	/** IMM-3274: any type is a list or not; the toggle keeps the type and the object's fields. */
	function relist(id: string) {
		const base = editing && editing.id !== id ? commit(true) : outcomes;
		const f = findField(id, base);
		if (f === undefined) return;
		change(
			mapFields((fs) => fs.map((x) => (x.id === id ? (x.list ? (({ list: _list, ...rest }) => rest)(x) : { ...x, list: true }) : x)), base),
			blank(id, base) ? 'add' : undefined
		);
	}

	function retype(id: string, type: OutputType) {
		// IMM-3201: retyping the field being named is part of its add; retyping another finishes that name first.
		const base = editing && editing.id !== id ? commit(true) : outcomes;
		if (findField(id, base) === undefined) return;
		// IMM-3245: a field made a list of objects shows its objects' fields, so the first one can be added at once.
		if (type === 'object' && !isOpen(id)) open = [...open, id];
		change(
			mapFields((fs) => fs.map((f) => (f.id === id ? { ...f, type } : f)), base),
			blank(id, base) ? 'add' : undefined
		);
	}
</script>

<svelte:window onpointerdown={outside} onresize={placeSelected} />

<section class="outcomes" class:answers={mode === 'answers'} aria-label="{mode === 'answers' ? 'Answers' : mode === 'fields' ? 'Values to fill in' : 'Outputs'} of {stepTitle}" data-testid={mode === 'outcomes' ? 'outcomes' : `gate-${mode}`} bind:this={root}>
	{#if mode === 'fields'}<p class="caption">The person fills in</p>{/if}
	<!-- IMM-3250: the outputs side by side along the card's bottom edge, each its label, its fields, then its node. -->
	<div class="cols" class:wide={cols > 3}>
		{#each outcomes as o (o.id)}
			<div class="outcome" class:named={o.label !== null} role="group" aria-label={o.label === null ? `Fields of ${stepTitle}` : `${Noun} ${outcomeName(o)}`} data-testid="outcome">
				{#if o.label !== null}
					<!-- svelte-ignore a11y_no_static_element_interactions -->
					<div class="head" class:selected={selected === o.id} onpointerdown={() => (selected = o.id)}>
						{#if readonly}
							<span class="label text" class:unset={!o.label}>{outcomeName(o)}</span>
						{:else if isEditing('outcome', o.id)}
							<input bind:this={input} bind:value={draft} class="label input" size={Math.max(8, draft.length + 1)} aria-label="{Noun} name" aria-invalid={clash !== ''} aria-describedby="{uid}-clash" placeholder={Noun} oninput={() => (clash = '')} onkeydown={key} onblur={() => commit(true)} />
							<span id="{uid}-clash" class="visually-hidden" aria-live="polite">{clash}</span>
						{:else}
							<button type="button" class="label editable" class:unset={!o.label} aria-label="Edit {noun}: {outcomeName(o)}" onclick={() => edit('outcome', o.id, o.label ?? '')}>{outcomeName(o)}</button>
						{/if}
						{#if !readonly && (removable || (conditions && !o.condition && !isEditing('condition', o.id)))}
							<span class="head-tools">
								{#if conditions && !o.condition && !isEditing('condition', o.id)}
									<!-- IMM-3244: add when the agent should pick this output, edited in place under the label. -->
									<button type="button" class="tool" onpointerdown={keepFocus} aria-label="Add when to pick {outcomeName(o)}" title="When the agent should pick this output" onclick={() => edit('condition', o.id, '')}>if…</button>
								{/if}
								{#if removable}
									<button type="button" class="tool remove" onpointerdown={keepFocus} aria-label="Remove {noun} {outcomeName(o)}" onclick={() => remove('outcome', o.id)}>
										<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
									</button>
								{/if}
							</span>
						{/if}
					</div>
					{#if conditions && (o.condition || isEditing('condition', o.id))}
						<!-- IMM-3244: the output's condition, a small "if ..." line under its label. -->
						{#if isEditing('condition', o.id)}
							{@const bad = conditionProblem(draft)}
							<textarea bind:this={input} bind:value={draft} class="condition input" rows="1" aria-label="When to pick {outcomeName(o)}" aria-invalid={bad !== ''} aria-describedby="{uid}-condition" placeholder="When should the agent pick this?" use:autosize onkeydown={descriptionKey} onblur={() => commit(true)}></textarea>
							<p id="{uid}-condition" class="refused condition-problem" role="alert">{bad ? sentence(bad) : ''}</p>
						{:else if o.condition}
							{@const bad = conditionProblem(o.condition)}
							{#if readonly}
								<p class="condition text" title={o.condition} data-testid="condition"><span class="if">if</span> {o.condition}</p>
							{:else}
								<button type="button" class="condition editable" class:invalid={bad !== ''} aria-label="Edit when to pick {outcomeName(o)}: {o.condition}" title={o.condition} data-testid="condition" onclick={() => edit('condition', o.id, o.condition ?? '')}><span class="if">if</span> {o.condition}</button>
							{/if}
							{#if bad}<p class="refused condition-problem" role="alert">{sentence(bad)}</p>{/if}
						{/if}
					{/if}
				{/if}
				{#if o.fields.length > 0}
					<ul class="fields" aria-label="Fields">
						{#each o.fields as f (f.id)}
							<li class="field" class:selected={selected === f.id} data-testid="output-field" data-type={f.type} onpointerenter={placeTools} onfocusin={placeTools} onpointerdown={(e) => { selected = f.id; placeTools(e); }}>
								{#if readonly}
									<span class="name text" class:unset={!f.label} title={nameOf(f)}>{nameOf(f)}</span>
								{:else if isEditing('field', f.id)}
									<input bind:this={input} bind:value={draft} class="name input" size={Math.max(8, draft.length + 1)} aria-label="Field name" aria-invalid={clash !== ''} aria-describedby="{uid}-clash" placeholder="Name" oninput={() => (clash = '')} onkeydown={key} onblur={() => commit(true)} />
									<span id="{uid}-clash" class="visually-hidden" aria-live="polite">{clash}</span>
									{#if refused}<span class="refused" role="alert">{refused}</span>{/if}
								{:else}
									<button type="button" class="name editable" class:unset={!f.label} aria-label="Edit field: {nameOf(f)}, {labelOf(f.type, f.list)}" title={nameOf(f)} onclick={() => edit('field', f.id, f.label)}>{nameOf(f)}</button>
								{/if}
								<span class="sep" aria-hidden="true">·</span>
								<span class="mark" title={labelOf(f.type, f.list)} aria-hidden="true">{markOf(f.type, f.list)}</span>
								{#if f.type === 'object'}
									<!-- IMM-3245: how many fields its objects have; a press shows them in place, under the field. -->
									<button type="button" class="subs-toggle" class:unset={(f.fields ?? []).length === 0} onpointerdown={keepFocus} aria-expanded={isOpen(f.id)} aria-controls="{uid}-more-{f.id}" aria-label="Fields of {itemOf(f)}: {countWords((f.fields ?? []).length)}" onclick={() => toggleOpen(f.id)}>{countWords((f.fields ?? []).length)}</button>
								{/if}
								{#if f.variable && variables}
									<!-- IMM-3234: a promoted field reads as the variable later steps use. IMM-3244: a yes/no one renders true or false. -->
									{@const vname = variables.name(f.id)}
									<span class="var-mark" data-testid="variable-mark" title="Variable: later steps read it as {`{{${vname}}}`}{f.type === 'yes_no' ? ', which renders true or false' : ''}">{`{{${vname}}}`}</span>
								{/if}
								{#if varRefused?.id === f.id}<span class="refused" role="alert">{varRefused.text}</span>{/if}
								{#if !readonly}
									<div class="tools" role="toolbar" aria-label="Field {nameOf(f)}">
										{#each OUTPUT_TYPES as t (t.value)}
											<button type="button" class="tool" onpointerdown={keepFocus} aria-pressed={f.type === t.value} aria-label="{t.label} field" title={t.label} onclick={() => retype(f.id, t.value)}>{t.short ?? t.label}</button>
										{/each}
										<!-- IMM-3274: any type is a list or not. -->
										<button type="button" class="tool list" onpointerdown={keepFocus} aria-pressed={f.list === true} aria-label="Make {nameOf(f)} a list" title={f.list ? 'A list: press to make it a single value' : 'Make a list of this type'} onclick={() => relist(f.id)}>List</button>
										<!-- IMM-3191: a named outcome's list is missing when another outcome is chosen, so no for-each over it. -->
										{#if isListField(f) && o.label === null && onforeach}
											<button type="button" class="tool foreach" onpointerdown={keepFocus} aria-label="For each item of {nameOf(f)}" title="Run a workflow once for each item of this list" onclick={() => onforeach(f.id)}>⟳ For each</button>
										{/if}
										{#if variables}
											<!-- IMM-3234: promote to a workflow variable; disabled on a yielding step, saying why. -->
											{@const off = !f.variable && variables.blocked !== ''}
											<button
												type="button"
												class="tool variable"
												onpointerdown={keepFocus}
												aria-pressed={f.variable === true}
												aria-disabled={off || undefined}
												aria-label="Make {nameOf(f)} a variable"
												title={off ? variables.blocked : f.variable ? 'A variable: later steps read it by its name. Press to stop.' : 'Make a variable: later steps read it as {{name}}'}
												onclick={() => !off && toggleVariable(f.id)}>Make variable</button>
										{/if}
										{#if !f.description}
											<!-- IMM-3245: what the agent reads about the field, edited in place under it. -->
											<button type="button" class="tool" onpointerdown={keepFocus} aria-label="Describe {nameOf(f)}" title="What the agent should put in this field" onclick={() => edit('description', f.id, '')}>Describe</button>
										{/if}
										<button type="button" class="tool remove" onpointerdown={keepFocus} aria-label="Remove field {nameOf(f)}" onclick={() => remove('field', f.id)}>
											<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
										</button>
									</div>
								{/if}
							</li>
							{#if f.description || isEditing('description', f.id) || (f.type === 'object' && isOpen(f.id))}
								<!-- IMM-3245: under the field, its description and a list of objects' fields, when shown. -->
								<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
								<li class="more" id="{uid}-more-{f.id}" data-testid="field-more" aria-label="More of {nameOf(f)}" onpointerdown={() => (selected = null)}>
									{#if isEditing('description', f.id)}
										<textarea bind:this={input} bind:value={draft} class="description input" rows="1" maxlength={MAX_FIELD_DESCRIPTION} aria-label="Description of {nameOf(f)}" placeholder="What the agent should put here" use:autosize onkeydown={descriptionKey} onblur={() => commit(true)}></textarea>
									{:else if f.description}
										{#if readonly}
											<p class="description text">{f.description}</p>
										{:else}
											<button type="button" class="description editable" aria-label="Edit description of {nameOf(f)}" onclick={() => edit('description', f.id, f.description ?? '')}>{f.description}</button>
										{/if}
									{/if}
									{#if f.type === 'object' && isOpen(f.id)}
										{@const subs = f.fields ?? []}
										<div class="subs" role="group" aria-label="Fields of {itemOf(f)}" data-testid="sub-fields">
											{#if subs.length === 0}<p class="subs-empty">{sentence(OBJECT_EMPTY)}</p>{/if}
											<ul class="sub-list">
												{#each subs as x (x.id)}
													<li class="sub" data-testid="sub-field" data-type={x.type} data-list={x.list === true}>
														<div class="sub-row">
															{#if readonly}
																<span class="sub-name text" class:unset={!x.label}>{subName(x)}</span>
															{:else if isEditing('sub', x.id)}
																<input bind:this={input} bind:value={draft} class="sub-name input" maxlength={MAX_FIELD_LABEL} aria-label="Name of a field of {itemOf(f)}" aria-invalid={clash !== ''} aria-describedby="{uid}-clash" placeholder="Name" oninput={() => (clash = '')} onkeydown={key} onblur={() => commit(true)} />
																<span id="{uid}-clash" class="visually-hidden" aria-live="polite">{clash}</span>
															{:else}
																<button type="button" class="sub-name editable" class:unset={!x.label} aria-label="Edit field of {itemOf(f)}: {subName(x)}" title={subName(x)} onclick={() => edit('sub', x.id, x.label)}>{subName(x)}</button>
															{/if}
															<select class="sub-type" aria-label="Type of {subName(x)}" value={x.type} disabled={readonly} onchange={(e) => retypeSub(x.id, e.currentTarget.value as SubFieldType)}>
																{#each SUB_FIELD_TYPES as t (t.value)}
																	<option value={t.value}>{t.mark} {t.label}</option>
																{/each}
															</select>
															<label class="sub-list" title="A list of this type">
																<input type="checkbox" aria-label="List: {subName(x)}" checked={x.list === true} disabled={readonly} onchange={(e) => relistSub(x.id, e.currentTarget.checked)} />
																List
															</label>
															{#if !readonly}
																{#if !x.description && !isEditing('subdesc', x.id)}
																	<button type="button" class="sub-tool" onpointerdown={keepFocus} aria-label="Describe {subName(x)}" title="What the agent should put in this field" onclick={() => edit('subdesc', x.id, '')}>
																		<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M3 4h10M3 8h10M3 12h6" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
																	</button>
																{/if}
																<button type="button" class="sub-tool remove" onpointerdown={keepFocus} aria-label="Remove {subName(x)} from {itemOf(f)}" onclick={() => removeSub(x.id)}>
																	<svg viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M4 4l8 8M12 4l-8 8" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" fill="none" /></svg>
																</button>
															{/if}
														</div>
														{#if isEditing('subdesc', x.id)}
															<textarea bind:this={input} bind:value={draft} class="description input" rows="1" maxlength={MAX_FIELD_DESCRIPTION} aria-label="Description of {subName(x)}" placeholder="What the agent should put here" use:autosize onkeydown={descriptionKey} onblur={() => commit(true)}></textarea>
														{:else if x.description}
															{#if readonly}
																<p class="description text">{x.description}</p>
															{:else}
																<button type="button" class="description editable" aria-label="Edit description of {subName(x)}" onclick={() => edit('subdesc', x.id, x.description ?? '')}>{x.description}</button>
															{/if}
														{/if}
													</li>
												{/each}
											</ul>
											{#if !readonly}
												{@const full = subs.length >= MAX_OUTPUT_FIELDS}
												<button type="button" class="sub-add" onpointerdown={keepFocus} aria-disabled={full || undefined} aria-label="Add a field to {itemOf(f)}" title={full ? sentence(OBJECT_FULL) : undefined} onclick={() => addSub(f.id)}>+ field</button>
												{#if subRefused === f.id}<p class="refused" role="alert">{sentence(OBJECT_FULL)}</p>{/if}
											{/if}
										</div>
									{/if}
								</li>
							{/if}
						{/each}
					</ul>
				{/if}
				{#if !readonly && mode !== 'answers'}
					<button type="button" class="ghost ghost-field" onpointerdown={keepFocus} aria-label={o.label === null ? `Add a field to ${stepTitle}` : `Add a field to output ${outcomeName(o)}`} onclick={() => addField(o.id)}>+ field</button>
				{/if}
				{#if nodes && (o.label !== null || own)}
					<!-- IMM-3250: the output's node, under its label and fields: where its connector starts, and its target menu. -->
					<div class="node-row" data-testid="output-port">
						<OutputNode name={nodeName(o)} value={thenOf(o)} choices={choicesOf(o)} {readonly} route={routeOf(o)} repeat={repeatOf(o)} onthen={onthen ? (t) => onthen(o.label === null ? null : o.id, t) : undefined} />
					</div>
				{/if}
			</div>
		{/each}
		{#if nodes && showOther}
			<!-- IMM-3250: the step's own (Any) route beside named outputs: any other answer, a missing one, or none. One more
			     column at the end of the row. -->
			<div class="outcome other" role="group" aria-label="Other output of {title}" title={OTHER_HINT} data-testid="other-output">
				<p class="other-label">Other</p>
				<div class="node-row" data-testid="output-port">
					<OutputNode name="Other output of {title}" description={OTHER_HINT} value={ownThen} choices={ownThens} {readonly} subtle route={stepId === undefined ? undefined : routeKey(stepId, null)} repeat={repeatOf(null)} onthen={onthen ? (t) => onthen(null, t) : undefined} />
				</div>
			</div>
		{/if}
	</div>
	{#if nodes}
		<!-- IMM-3250: the lines from each node that goes on to the next step, merging under the card's centre. -->
		<svg class="merge" aria-hidden="true" data-testid="output-merge" bind:this={mergeEl}>{#if merge}<path d={merge} />{/if}</svg>
	{/if}
	{#if !readonly && mode !== 'fields'}
		<div class="ghost-outcome-wrap">
			<button type="button" class="ghost ghost-outcome" onpointerdown={keepFocus} aria-label="Add an {noun} to {stepTitle}" onclick={addOutcome}>+ {Noun}</button>
		</div>
	{/if}
</section>

<style>
	/* The output colour (--wf-output) is set by the graph; amber by default. The section is joined to the card's bottom
	   edge (the card's bottom border is its top), with the output colour down its left edge as the card has the step's. */
	.outcomes {
		position: relative;
		box-sizing: border-box;
		margin-top: -1px;
		border: 1px solid var(--divider);
		border-left: 3px solid var(--wf-output, var(--tone-amber));
		border-radius: 0 0 var(--radius-xs) var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		font-size: var(--text-s);
		box-shadow: 0 1px 2px var(--shadow);
	}

	/* IMM-3250: the outputs side by side, spread across the card and centred as a group. A card with more than three
	   columns may grow wider than the graph's usual maximum, so 4 to 6 outputs stay on one row with every node on the
	   bottom edge; past that the row wraps. On a phone the card keeps the maximum and the columns narrow instead. */
	.cols {
		display: flex;
		flex-wrap: wrap;
		justify-content: center;
		align-items: stretch;
		column-gap: 0.1875rem;
	}

	:global(.step:has(.outcomes > .cols.wide)) {
		max-width: max(var(--node-max, 24rem), 44rem);
	}

	/* IMM-3250: one output's column: its label, its fields and its node, stacked and centred. The node is pushed to the
	   column's foot, so every node in the row sits on the same line along the bottom edge. */
	.outcome {
		display: flex;
		flex: 1 1 0;
		flex-direction: column;
		align-items: center;
		box-sizing: border-box;
		min-width: 7rem;
		max-width: 100%;
		padding: 0.1875rem 0.1875rem 0;
	}

	/* On a phone the columns are narrower, so 6 outputs still fit one row on a 390px screen. */
	@media (max-width: 40rem) {
		:global(.step:has(.outcomes > .cols.wide)) {
			max-width: var(--node-max, 24rem);
		}

		.outcome {
			min-width: 3.5rem;
		}
	}

	/* IMM-3230: a gate's answers have no + field under them, so each keeps its own bottom space. */
	.answers .outcome {
		padding-bottom: 0.1875rem;
	}

	/* IMM-3230: what a gate's shared fields are, above them. */
	.caption {
		margin: 0;
		padding: 0.1875rem 0.375rem 0;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	/* IMM-3230: why a field name is refused (a gate's comment), under the name being edited. */
	.refused {
		color: var(--red);
		font-size: var(--text-s);
	}

	/* IMM-3250: a named output's label, centred over its fields and its node, in the output colour. */
	.head {
		position: relative;
		display: flex;
		align-items: center;
		justify-content: center;
		gap: 0.1875rem;
		max-width: 100%;
		color: var(--wf-output, var(--tone-amber));
		font-weight: var(--font-semibold);
	}

	/* IMM-3250: the remove X follows the label in the flow (its place kept while hidden), so it never covers a long one. */
	.head-tools {
		flex-shrink: 0;
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
	}

	.head.selected .head-tools,
	.head:hover .head-tools,
	.head:focus-within .head-tools {
		opacity: 1;
		pointer-events: auto;
	}

	/* IMM-3244: an output's condition, one quiet line under its label (the whole text in its title), or its box. */
	.condition {
		display: block;
		box-sizing: border-box;
		max-width: 100%;
		color: var(--ink-dim);
		font-size: 0.85em;
		font-weight: normal;
		text-align: center;
	}

	.condition:not(.input) {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.condition.text {
		margin: 0;
	}

	.condition.input {
		width: 100%;
		resize: none;
		color: var(--ink);
		text-align: left;
	}

	.condition.invalid {
		color: var(--red);
	}

	.condition .if {
		color: var(--wf-output, var(--tone-amber));
		font-style: italic;
	}

	.condition-problem {
		flex-basis: auto;
		max-width: 100%;
		margin: 0;
		text-align: center;
	}

	.condition-problem:empty {
		display: none;
	}

	/* IMM-3250: an output's fields. IMM-3271: left aligned in one grid, so each row's name, type mark, count and
	   variable mark line up in columns down the list (rows are subgrids of it). */
	.fields {
		display: grid;
		grid-template-columns: minmax(0, max-content) auto auto auto auto;
		justify-content: start;
		justify-items: start;
		column-gap: 0.1875rem;
		width: 100%;
		max-width: 100%;
		min-width: 0;
		gap: 0.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.field {
		position: relative;
		display: grid;
		grid-template-columns: subgrid;
		grid-column: 1 / -1;
		align-items: center;
		justify-items: start;
		min-width: 0;
		max-width: 100%;
	}

	.field > .name {
		grid-column: 1;
	}

	.field > .sep {
		grid-column: 2;
	}

	.field > .mark {
		grid-column: 3;
	}

	.field > .subs-toggle {
		grid-column: 4;
	}

	.field > .var-mark {
		grid-column: 5;
	}

	/* The field's cells share row 1 and a refusal is its own row under them, so it cannot push the later cells onto new rows. */
	.field > .name,
	.field > .sep,
	.field > .mark,
	.field > .subs-toggle,
	.field > .var-mark {
		grid-row: 1;
	}

	.field > .refused {
		grid-column: 1 / -1;
		grid-row: 2;
	}

	/* IMM-3250: a field's name and its type glyph never part: a name too long for its column ends in an ellipsis (its
	   full name in its title). */
	.field > .name:not(.input) {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.sep {
		color: var(--ink-dim);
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

	/* A read-only name (IMM-3189). */
	.text {
		padding: 0.1rem 0.1875rem;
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
		color: var(--ink);
	}

	/* A name refused as taken (IMM-3196): red, with the reason only for a screen reader. */
	.input[aria-invalid='true'] {
		border-color: var(--red);
		color: var(--red);
	}

	/* A field's toolbar floats below it, shown on hover, focus or a tap. IMM-3270: placeTools sets its left, centring it on the step. */
	.tools {
		position: absolute;
		top: calc(100% + 0.125rem);
		left: 0;
		z-index: 3;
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
		white-space: nowrap;
	}

	/* A bridge over the gap between the field and its toolbar, so moving down to it keeps the field hovered. */
	.tools::after {
		content: '';
		position: absolute;
		bottom: 100%;
		left: 0;
		right: 0;
		height: 0.25rem;
	}

	.field.selected .tools,
	.field:hover .tools,
	.field:focus-within .tools {
		opacity: 1;
		pointer-events: auto;
	}

	.tool {
		display: grid;
		place-items: center;
		min-width: 1.5rem;
		height: 1.5rem;
		padding: 0 var(--space-xxs);
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink);
		font: inherit;
		font-size: 0.85em;
		font-weight: normal;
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

	/* IMM-3234: a promoted field's {{name}}, and its toggle, in the variable colour. */
	.var-mark {
		color: var(--wf-variable);
		font-family: var(--font-mono);
		font-size: 0.85em;
		white-space: nowrap;
	}

	.tool.variable[aria-pressed='true'] {
		background: color-mix(in srgb, var(--wf-variable) 9%, transparent);
		color: var(--wf-variable);
	}

	.tool.variable[aria-disabled='true'] {
		color: var(--ink-dim);
		cursor: not-allowed;
	}

	@media (pointer: coarse) {
		.tool.variable {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}

		/* IMM-3245: every toolbar button is a full touch target, so the toolbar wraps, centred under its field, within
		   the screen (seven or more buttons on a 390px phone). */
		.tool {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}

		.tools {
			flex-wrap: wrap;
			justify-content: center;
			width: max-content;
			max-width: min(20rem, calc(100vw - 2rem));
			white-space: normal;
		}
	}

	/* IMM-3245: a list of objects' "3 fields", a quiet button after its type glyph. */
	.subs-toggle {
		margin: 0;
		padding: 0 0.1875rem;
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink-dim);
		font: inherit;
		font-size: 0.85em;
		text-decoration: underline dotted;
		white-space: nowrap;
		cursor: pointer;
	}

	.subs-toggle.unset {
		color: var(--red);
	}

	.subs-toggle:hover,
	.subs-toggle:focus-visible,
	.subs-toggle[aria-expanded='true'] {
		border-color: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		outline: none;
	}

	/* IMM-3245: a field's description and a list of objects' fields, under it across its column. */
	.more {
		box-sizing: border-box;
		grid-column: 1 / -1;
		justify-self: stretch;
		min-width: 0;
		padding: 0 0.1875rem 0.125rem;
		text-align: left;
	}

	/* IMM-3245: a column showing a list of objects' fields is wide enough for them; the row wraps around it. */
	.outcome:has(.subs) {
		min-width: min(15rem, 100%);
	}

	.description {
		display: block;
		box-sizing: border-box;
		width: 100%;
		color: var(--ink-dim);
		font-size: 0.85em;
		white-space: pre-wrap;
	}

	.description.text {
		margin: 0;
	}

	.description.input {
		resize: none;
		color: var(--ink);
	}

	.subs {
		display: grid;
		gap: 0.125rem;
		margin-top: 0.125rem;
		padding: 0.1875rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
	}

	.subs-empty {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85em;
	}

	.sub-list {
		display: grid;
		gap: 0.125rem;
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.sub-row {
		display: flex;
		align-items: center;
		gap: 0.1875rem;
		min-width: 0;
	}

	.sub-name {
		flex: 1 1 auto;
		min-width: 0;
	}

	.sub-name:not(.input) {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.sub-list {
		display: inline-flex;
		align-items: center;
		gap: 0.125rem;
		font-size: var(--font-size-s, 0.75rem);
	}
	.sub-type {
		flex: 0 1 auto;
		min-width: 0;
		max-width: 8.5rem;
		height: 1.5rem;
		padding: 0 0.125rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		color: var(--ink);
		font: inherit;
		font-size: 0.85em;
	}

	.sub-tool {
		display: grid;
		flex-shrink: 0;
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

	.sub-tool:hover,
	.sub-tool:focus-visible {
		background: var(--hover);
		color: var(--ink);
	}

	.sub-tool.remove:hover,
	.sub-tool.remove:focus-visible {
		color: var(--red);
	}

	.sub-add {
		justify-self: start;
		padding: 0.05rem 0.1875rem;
		border: 1px dashed color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		font-size: 0.85em;
		font-weight: var(--font-semibold);
		cursor: pointer;
	}

	.sub-add[aria-disabled='true'] {
		color: var(--ink-dim);
		cursor: not-allowed;
	}

	/* IMM-3245: the new controls are full touch targets on a touch screen. IMM-3244: and the names and conditions pressed
	   to edit them. */
	@media (pointer: coarse) {
		.subs-toggle,
		.sub-type,
		.sub-tool,
		.sub-add,
		.description.editable,
		.sub-name.editable,
		.name.editable,
		.condition.editable {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}

		.sub-tool {
			width: var(--touch, 44px);
			height: var(--touch, 44px);
		}

		.sub-type {
			height: var(--touch, 44px);
		}
	}

	.tool.foreach {
		color: var(--wf-foreach, var(--tone-teal));
		font-weight: var(--font-semibold);
	}

	.tool.remove:hover,
	.tool.remove:focus-visible {
		color: var(--red);
	}

	/* The ghosts show with the step's other hover controls (or once it is tapped). + field keeps its line under the
	   fields while hidden, so showing it never shifts the layout; + Outcome hangs from the section's bottom edge. */
	.ghost {
		color: var(--wf-output, var(--tone-amber));
		font: inherit;
		font-size: 0.85em;
		font-weight: var(--font-semibold);
		white-space: nowrap;
		cursor: pointer;
		opacity: 0;
		pointer-events: none;
		transition: opacity 120ms ease;
	}

	.ghost-field {
		display: block;
		margin: 0 auto 0.125rem;
		padding: 0.05rem 0.1875rem;
		border: 1px dashed transparent;
		border-radius: var(--radius-xs);
		background: transparent;
	}

	/* IMM-3250: + Output hangs from the section's bottom edge on the right, clear of the centred node. */
	.ghost-outcome-wrap {
		position: absolute;
		top: 100%;
		right: 0.5rem;
		z-index: 1;
		display: flex;
		gap: 0.1875rem;
	}

	/* IMM-3250: the node, centred at the foot of its column on the section's bottom edge, where its connector starts.
	   Where no lanes are drawn, its target as text sits above it, so the node stays centred. */
	.node-row {
		display: flex;
		justify-content: center;
		margin-top: auto;
		padding: 0.125rem 0 0.0625rem;
	}

	.node-row :global(.port) {
		flex-direction: column-reverse;
	}

	.node-row :global(.target) {
		white-space: normal;
		text-align: center;
	}

	/* IMM-3250: the merge lines, drawn from the section's bottom edge down into the gap before the next step. */
	.merge {
		position: absolute;
		top: 100%;
		left: 0;
		width: 100%;
		height: 1px;
		overflow: visible;
		pointer-events: none;
	}

	.merge path {
		fill: none;
		stroke: var(--line, var(--border));
		stroke-width: 2;
		stroke-linejoin: round;
	}

	/* IMM-3250: the step's own route beside named outputs, labelled quietly. */
	.other-label {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85em;
		font-style: italic;
		text-align: center;
	}

	/* Like a tab hanging from the section's bottom edge. */
	.ghost-outcome {
		padding: 0.125rem var(--space-s) 0.2rem;
		border: 1px dashed color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		border-top: 0;
		border-radius: 0 0 var(--radius-xs) var(--radius-xs);
		background: var(--page);
	}

	:global(.step:hover) .ghost,
	:global(.step:focus-within) .ghost,
	:global(.step.active) .ghost {
		opacity: 1;
		pointer-events: auto;
	}

	.ghost-field:hover,
	.ghost-field:focus-visible {
		border-color: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 60%, transparent);
		outline: none;
	}

	.ghost-outcome:hover,
	.ghost-outcome:focus-visible {
		border-style: solid;
		background: color-mix(in srgb, var(--wf-output, var(--tone-amber)) 10%, var(--page));
	}
</style>
