import { availableValues, itemValues, valueTypeOf, type ValueOption, type ValueType } from '$lib/workflowValues';
import { previewNames } from '$lib/api/outputFields';
import { labelFromName, MAX_INPUT_NAME, MAX_INPUTS, newInput, type InputDraft } from './inputs';
import { allRows, bodyOf, fieldsOf, forEachSource, modeOf, rowEntry, rowsIn, scopeOfRow, scopeOfStep, UNTITLED, updateRow, type Flow, type OutputFieldDraft, type OutputType, type Row, type SubFieldType, type Scope } from './flow';
import { asCallForm, slugOf } from './serverFlow';
import { fieldNames as pinnedNames, variablesOf } from './variables';

/**
 * IMM-3200: the placeholders a step's prompt writes, as the new editor reads them. Pure code, so the rules are
 * testable without a DOM. A placeholder is `{{token}}`, with the engine's spaces (Go's `\s`: tab, newline, form feed,
 * carriage return, space; not NBSP) allowed inside the braces. A token is one of:
 * - `input`: a declared input of this workflow;
 * - `step`: a value of an earlier step (`steps.<slug>...`) the editor can see;
 * - `variable` (IMM-3234): a workflow variable the step can read (an earlier step's promoted field);
 * - `new`: a valid input name (`[a-z][a-z0-9_]*`, at most 40) no input declares yet: committing the prompt creates it;
 * - `unknown`: a `steps.` path the editor can't see, or a valid name that could not be created (the 20-input cap);
 * - `invalid`: anything else, such as `{{Customer Name}}`, `{{2x}}` or `{{item.title}}`, which the engine leaves as written.
 * Only `steps.` paths are reserved. `item` and `item_index` are ordinary names: the engine fills in declared inputs only,
 * and a parent's for-each passes its item through its input map to one of this workflow's own inputs (IMM-3200).
 */
export type PlaceholderKind = 'input' | 'step' | 'variable' | 'new' | 'unknown' | 'invalid';

export type PromptPart = { text: string } | { raw: string; token: string; start: number; end: number };

const NAME = /^[a-z][a-z0-9_]*$/;
const SPACE = /^[\t\n\f\r ]+|[\t\n\f\r ]+$/g;
/** A `{{...}}` with no brace inside. The token is what is left once the engine's spaces are trimmed. */
const PLACEHOLDER = /\{\{([^{}]*)\}\}/g;

/** Whether a token is a name an input may take (the server's rule). */
export const isInputName = (token: string): boolean => token.length <= MAX_INPUT_NAME && NAME.test(token);

/** IMM-3200: the prompt split into plain text and placeholders, in order. A `{{}}` with only spaces stays text. */
export function parsePrompt(text: string): PromptPart[] {
	const out: PromptPart[] = [];
	let at = 0;
	for (const m of text.matchAll(PLACEHOLDER)) {
		const token = m[1].replace(SPACE, '');
		if (token === '') continue;
		const start = m.index ?? 0;
		if (start > at) out.push({ text: text.slice(at, start) });
		out.push({ raw: m[0], token, start, end: start + m[0].length });
		at = start + m[0].length;
	}
	if (at < text.length) out.push({ text: text.slice(at) });
	return out;
}

/** Go's unicode.IsSpace, what the server's strings.TrimSpace trims from an expression. */
const GO_SPACE = /^[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+|[\t\n\v\f\r \u0085\u00a0\u1680\u2000-\u200a\u2028\u2029\u202f\u205f\u3000]+$/g;
const PATH_SEGMENT = /^(?:[A-Za-z_][A-Za-z0-9_-]*|[0-9]+)$/;
const STEP_SLUG = /^[a-z0-9_]+$/;
const pathOk = (p: string) => p.split('.').every((seg) => PATH_SEGMENT.test(seg));

/** Whether one expression is one of the server's forms (server parseExpression): an input name, item, item_index, item.<path> or steps.<step>.<path>. */
function expressionOk(e: string): boolean {
	if (e === 'item' || e === 'item_index') return true;
	if (e.startsWith('item.')) return pathOk(e.slice('item.'.length));
	if (e.startsWith('steps.')) {
		const rest = e.slice('steps.'.length);
		const dot = rest.indexOf('.');
		return dot > 0 && STEP_SLUG.test(rest.slice(0, dot)) && rest.slice(dot + 1) !== '' && pathOk(rest.slice(dot + 1));
	}
	return isInputName(e);
}

/**
 * IMM-3230: why a template is not well formed as the server parses one (server parseTemplate), in plain words, or ''
 * when it is. Unlike a prompt, which the engine fills as written, a gate's message is refused by the server when a
 * {{ is never closed or a placeholder is none of its forms. The words follow "The message of “Review” ".
 */
export function templateProblem(text: string): string {
	let s = text;
	for (;;) {
		const open = s.indexOf('{{');
		if (open < 0) return '';
		const rest = s.slice(open + 2);
		const end = rest.indexOf('}}');
		if (end < 0) return 'has a {{ that is never closed. Close it with }}';
		const token = rest.slice(0, end).replace(GO_SPACE, '');
		if (token === '') return 'has an empty {{ }}. Put a name inside or remove it';
		if (!expressionOk(token)) {
			const name = token.startsWith('steps.') ? '' : slugName(token);
			const like = name !== '' && name !== token ? ` (such as {{${name}}})` : '';
			return `uses {{${token}}}, which is not an input name${like} or a value of an earlier step. Fix it`;
		}
		s = rest.slice(end + 2);
	}
}

export interface PromptScope {
	/** The declared input names. */
	inputs: Iterable<string>;
	/** The values the step can see: a `steps.` token is a step value when it is one of these or inside one. */
	values: ValueOption[];
	/** IMM-3234: every variable name of the workflow: one the step can't read is unknown, never a new input. */
	variables?: Iterable<string>;
}

/** IMM-3200: what one placeholder is. `new` is only a state while editing: once committed it is an input or unknown. */
export function classify(token: string, scope: PromptScope): PlaceholderKind {
	if (new Set(scope.inputs).has(token)) return 'input';
	// IMM-3234: an input wins over a variable (the server's precedence); one the step can't read is unknown.
	if (scope.values.some((v) => v.source === 'variable' && v.path === token)) return 'variable';
	if (new Set(scope.variables ?? []).has(token)) return 'unknown';
	if (token.startsWith('steps.')) {
		const known = scope.values.some((v) => v.source === 'step' && (token === v.path || token.startsWith(`${v.path}.`)));
		return known ? 'step' : 'unknown';
	}
	// IMM-3224: in a for-each body, the item's values (ADR 0006 3.4).
	if (scope.values.some((v) => v.source === 'item' && (token === v.path || token.startsWith(`${v.path}.`)))) return 'step';
	if (isInputName(token)) return 'new';
	return 'invalid';
}

/**
 * IMM-3200: the one-tap fix for an invalid token: lowercase, runs of other characters become `_`, `_` trimmed from the
 * ends, a letter in front of a leading digit, cut to 40. '' when nothing is left. IMM-3209: accents are folded first,
 * so "Café crème" is cafe_creme.
 */
export function slugName(token: string): string {
	let s = token
		.normalize('NFD')
		.replace(/\p{M}/gu, '')
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, '_')
		.replace(/^_+|_+$/g, '');
	if (/^[0-9]/.test(s)) s = `v${s}`;
	return s.slice(0, MAX_INPUT_NAME).replace(/_+$/, '');
}

/** IMM-3200: the prompt with every placeholder whose token is `from` written as `{{to}}`. */
export function replaceToken(text: string, from: string, to: string): string {
	return parsePrompt(text)
		.map((p) => ('raw' in p ? (p.token === from ? `{{${to}}}` : p.raw) : p.text))
		.join('');
}

/**
 * IMM-3200: the inputs once a committed prompt is taken in: each valid name it writes that no input declares is added
 * (a `steps.` path is never a valid name), in the order the prompt first writes it, required, its label from its name, while there is
 * room under the 20-input cap. The same list when nothing is added. IMM-3224: in a for-each body (`inBody`), `item`
 * and `item_index` are the item's values, not inputs. IMM-3234: nor is a workflow variable's name (`variables`).
 */
export function withPromptInputs(inputs: InputDraft[], prompt: string, inBody = false, variables: Iterable<string> = []): InputDraft[] {
	const have = new Set([...inputs.map((i) => i.name), ...(inBody ? ['item', 'item_index'] : []), ...variables]);
	const add: InputDraft[] = [];
	for (const p of parsePrompt(prompt)) {
		if (!('raw' in p) || !isInputName(p.token) || have.has(p.token)) continue;
		if (inputs.length + add.length >= MAX_INPUTS) break;
		have.add(p.token);
		add.push({ ...newInput(), name: p.token, label: labelFromName(p.token) });
	}
	return add.length === 0 ? inputs : [...inputs, ...add];
}

/** IMM-3274: the picker's type of a field: its base type, `_list` for a list, and a single object is `one_object`. */
const serverType = (f: { type: OutputType; list?: boolean }): ValueType => valueTypeOf(f.type, f.list);

/**
 * IMM-3245: a list of objects' fields as the server will hold them, for `item.<field>` in a for-each over it: a saved
 * field by its saved name, a new one by the name its label makes (as the save names it), unlabelled new ones left out.
 */
function subFieldsOf(f: OutputFieldDraft, savedName: (id: string) => string | undefined): { name: string; label: string; type: SubFieldType; list: boolean }[] | undefined {
	if (f.type !== 'object') return undefined;
	const subs = f.fields ?? [];
	const names = previewNames(
		subs.map((x, key) => {
			const name = x.name ?? savedName(x.id);
			return { key, name: name ?? '', saved: name !== undefined, label: x.label, type: 'text', list: false, description: '' };
		})
	);
	return subs.flatMap((x, i) => (names[i] ? [{ name: names[i], label: x.label.trim() || names[i], type: x.type, list: !!x.list }] : []));
}

/**
 * IMM-3200: what a step's prompt may use, from the new editor's flow, in the classic editor's model
 * (`availableValues`): the inputs, then the steps that run before it in flow order (the rows above it, and in a
 * sequential group or a repeat the steps to its left), each with its answer and its outcomes' fields. A step whose
 * name another step shares is left out there, as its path would be ambiguous. `savedName` gives a field's stored name
 * when it has one; else the name it will be saved under. A for-each row has no steps of its own but is a real
 * `for_each` step on the server, under its name as saved, with its counts (IMM-3200). IMM-3224 (ADR 0006 3.4): a step
 * in a for-each body sees the earlier steps of its own body, then those before the for-each in each scope around it,
 * and the item's values (`item`, `item.<path>`, `item_index`); never a later step, nor a step of another body.
 */
export function stepValues(flow: Flow, stepId: string, inputs: InputDraft[], savedName: (fieldId: string) => string | undefined = () => undefined): ValueOption[] {
	const all: { id: string; name: string; slug: string; kind?: 'for_each'; output_fields: { name: string; label: string; type: OutputType; list: boolean; fields?: ReturnType<typeof subFieldsOf> }[] }[] = [];
	const before: string[] = [];
	/** IMM-3228: the slugs of for-eaches with a body (not a call form, nor one with neither yet), whose output is their yields. */
	const bodies = new Set<string>();
	/** A field's name as a path segment, by field id. */
	const fieldNames = new Map<string, string>();
	// One scope's rows, up to the step (holder null) or up to the for-each row holding the scope inside (IMM-3224).
	const walk = (rows: Row[], holder: string | null) => {
		let found = false;
		for (const r of rows) {
			if (r.forEach) {
				const name = r.forEach.name.trim();
				all.push({ id: r.id, name, slug: slugOf(name), kind: 'for_each', output_fields: [] });
				const folded = asCallForm({ rows: [r] }).rows[0].forEach;
				if (folded && folded.workflowId === null && bodyOf(folded).length > 0) bodies.add(slugOf(name));
				if (r.id === holder) found = true;
				if (!found) before.push(r.id);
				continue;
			}
			const at = holder === null ? r.steps.findIndex((s) => s.id === stepId) : -1;
			if (at >= 0) {
				// Beside it in a parallel group runs at the same time: not before.
				if (r.repeat !== undefined || modeOf(r) === 'sequential') before.push(...r.steps.slice(0, at).map((s) => s.id));
				found = true;
			} else if (!found) before.push(...r.steps.map((s) => s.id));
			for (const s of r.steps) {
				// IMM-3230: a gate's shared fields too.
				const fields = fieldsOf(s);
				const names = previewNames(fields.map((f, key) => ({ key, name: '', saved: false, label: f.label, type: 'text', list: false, description: '' })));
				// IMM-3234: a variable's pinned name (a rename) is the name it saves under.
				const pinned = pinnedNames(s, savedName);
				const title = s.title.trim() || UNTITLED;
				all.push({
					id: s.id,
					name: title,
					// The engine's slug (Go's Unicode lowercasing), not the classic editor's ASCII one (IMM-3200).
					slug: slugOf(title),
					output_fields: fields.flatMap((f, i) => {
						const name = pinned.get(f.id) || names[i];
						if (name) fieldNames.set(f.id, name);
						// IMM-3245: a list of objects' fields, so a for-each over it offers item.<field>.
						return name ? [{ name, label: f.label.trim() || name, type: f.type, list: !!f.list, fields: subFieldsOf(f, savedName) }] : [];
					})
				});
			}
		}
	};
	// IMM-3224: its own scope first, then each scope around it out to the top level.
	const scope: Scope = scopeOfStep(flow, stepId) ?? null;
	const own = rowsIn(flow.rows, scope) ?? flow.rows;
	walk(own, null);
	// IMM-3234: and the steps a loop brings back round to it (or to the for-each holding it), for variables only.
	const looped = loopedRows(own, own.findIndex((r) => r.steps.some((x) => x.id === stepId)));
	for (let s: Scope = scope; s !== null; ) {
		const outer: Scope = scopeOfRow(flow, s) ?? null;
		const rows = rowsIn(flow.rows, outer) ?? [];
		walk(rows, s);
		const holder = s;
		looped.push(...loopedRows(rows, rows.findIndex((r) => r.id === holder)));
		s = outer;
	}
	// IMM-3234: the variables of the steps before it, offered as `{{name}}` after the inputs (and the item). As the
	// server's variable_not_upstream: a step a loop leads back from (a Repeat's, or one with a loop-back then) is upstream.
	const earlier = new Set([...before, ...looped]);
	const variables = variablesOf(flow, savedName)
		.filter((v) => earlier.has(v.stepId))
		.map((v): ValueOption => ({ path: v.name, group: VARIABLES_GROUP, label: `${v.label} (from ${v.stepTitle})`, type: serverType(v), source: 'variable' }));
	const counted = availableValues({
		steps: all,
		links: before.map((id) => ({ from_step_id: id, to_step_id: stepId })),
		inputs: inputs.filter((i) => i.name !== '').map((i) => ({ name: i.name, label: i.label.trim() || labelFromName(i.name), required: i.required, description: i.description })),
		selfID: stepId
	});
	// IMM-3228 (ADR 0006 3.5): a body for-each's output is {yields, count, finished, failed, skipped}: yields before the counts.
	const options = counted.flatMap((o): ValueOption[] => {
		const m = /^steps\.([a-z0-9_]+)\.output\.count$/.exec(o.path);
		if (!m || !bodies.has(m[1])) return [o];
		const yields: ValueOption = { path: `steps.${m[1]}.output.yields`, group: o.group, label: 'What its body yielded', type: 'object_list', source: 'step', itemFields: YIELD_FIELDS };
		return [yields, o];
	});
	const isInput = (o: ValueOption) => o.source === 'input';
	// IMM-3234: an input wins over a variable of the same name, so that variable is not offered.
	const shown = variables.filter((v) => !options.some((o) => isInput(o) && o.path === v.path));
	if (scope === null) return [...options.filter(isInput), ...shown, ...options.filter((o) => !isInput(o))];
	// IMM-3224: the innermost for-each's item, after the inputs; an inner item hides an outer one.
	const row = rowsIn(flow.rows, scopeOfRow(flow, scope) ?? null)?.find((r) => r.id === scope);
	const source = row && forEachSource(flow, row);
	const field = source && fieldNames.get(source.field.id);
	const listPath = source && field ? `steps.${slugOf(source.step.title.trim() || UNTITLED)}.output.${field}` : '';
	return [...options.filter(isInput), ...itemValues(options, listPath), ...shown, ...options.filter((o) => !isInput(o))];
}

/**
 * IMM-3234: the steps (and for-each rows) of one scope's rows that a loop leads back round to row `at`: each loop is a
 * span of rows (a Repeat's own row; a loop-back then from its row back to its target's), spans sharing a row join, and
 * every row of the span holding `at` reaches it along the links, `at`'s own steps included. As the server's
 * reachability (variableWarnings), which follows the loop's links; a forward jump or an End that skips a row is not
 * taken into account, as stepValues does not for the rows before it either.
 */
function loopedRows(rows: Row[], at: number): string[] {
	if (at < 0) return [];
	const spans: [number, number][] = [];
	rows.forEach((r, i) => {
		if (r.repeat !== undefined) spans.push([i, i]);
		for (const s of r.steps)
			for (const t of [s.then, ...s.outcomes.map((o) => o.then)]) {
				const target = t !== undefined && typeof t !== 'string' && 'loop' in t ? t.loop : null;
				const to = target === null ? -1 : rows.findIndex((x) => rowEntry(x) === target);
				if (to >= 0 && to <= i) spans.push([to, i]);
			}
	});
	spans.sort((a, b) => a[0] - b[0]);
	let lo = -1;
	let hi = -1;
	for (const [a, b] of spans) {
		if (lo >= 0 && a <= hi) hi = Math.max(hi, b);
		else if (lo >= 0 && lo <= at && at <= hi) break;
		else [lo, hi] = [a, b];
	}
	if (lo < 0 || at < lo || at > hi) return [];
	return rows.slice(lo, hi + 1).flatMap((r) => (r.forEach ? [r.id] : r.steps.map((s) => s.id)));
}

/** IMM-3234: the group the `{{` list and the pickers put workflow variables under. */
export const VARIABLES_GROUP = 'Variables';

/** IMM-3228 (ADR 0006 3.5): the fields of one entry of a for-each's yields. */
const YIELD_FIELDS: NonNullable<ValueOption['itemFields']> = [
	{ name: 'item_index', label: 'The item’s place in the list, from 0', type: 'number' },
	{ name: 'step', label: 'Step that yielded', type: 'text' },
	{ name: 'answer', label: 'Answer chosen', type: 'text' },
	{ name: 'output', label: 'Its output', type: 'object' }
];

/** IMM-3227: the id of the stand-in step bodyValues puts first in a body. */
const PROBE = 'imm-3227-probe';

/**
 * IMM-3227: what a template at the start of a for-each's body may use (a call-form for-each's mapping): as stepValues
 * gives a step placed first in that body, so the item, the inputs and the outer steps before the for-each.
 */
export function bodyValues(flow: Flow, rowId: string, inputs: InputDraft[], savedName?: (fieldId: string) => string | undefined): ValueOption[] {
	const row = allRows(flow.rows).find((r) => r.id === rowId);
	if (!row?.forEach) return [];
	const probe: Row = { id: `${PROBE}-row`, steps: [{ id: PROBE, title: PROBE, prompt: '', outcomes: [] }] };
	const probed = updateRow(flow, rowId, { forEach: { ...row.forEach, body: [probe, ...bodyOf(row.forEach)] } });
	// The stand-in is never before itself, so it offers nothing of its own.
	return stepValues(probed, PROBE, inputs, savedName);
}

/**
 * IMM-3200: what the page gives each step card through Svelte context (the graph between them is left alone): the
 * values a step's prompt may use, and how many inputs the workflow declares (for the 20-input cap). Functions, so a
 * card reads the latest flow.
 */
export interface PromptHelp {
	values(stepId: string): ValueOption[];
	inputCount(): number;
	/** IMM-3230: the name a field is saved under on the server, if it has been saved. */
	savedName?(fieldId: string): string | undefined;
	/** IMM-3227: the values a call-form for-each's mapping may use (bodyValues). */
	bodyValues?(rowId: string): ValueOption[];
	/** IMM-3234: every variable name of the workflow (one a step can't read is flagged, never a new input). */
	variableNames?(): Set<string>;
	/** IMM-3234: why step `stepId`'s field may not be a variable called `name`, in the server's words, or ''. */
	variableProblem?(stepId: string, name: string): string;
}

export const PROMPT_HELP = Symbol('IMM-3200 prompt help');
