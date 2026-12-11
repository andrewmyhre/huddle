import { availableValues, type ValueOption } from '$lib/workflowValues';
import { previewNames } from '$lib/api/outputFields';
import { labelFromName, MAX_INPUT_NAME, MAX_INPUTS, newInput, type InputDraft } from './inputs';
import { modeOf, UNTITLED, type Flow, type OutputType } from './flow';

/**
 * IMM-3200: the placeholders a step's prompt writes, as the new editor reads them. Pure code, so the rules are
 * testable without a DOM. A placeholder is `{{token}}`, with the engine's spaces (Go's `\s`: tab, newline, form feed,
 * carriage return, space; not NBSP) allowed inside the braces. A token is one of:
 * - `input`: a declared input of this workflow;
 * - `step`: a value of an earlier step (`steps.<slug>...`) the editor can see;
 * - `reserved`: a value the engine gives that is not an input (`item`, `item_index`, `item.<field>` in a for-each's
 *   workflow), never created as an input;
 * - `new`: a valid input name (`[a-z][a-z0-9_]*`, at most 40) no input declares yet: committing the prompt creates it;
 * - `unknown`: a `steps.` path the editor can't see, or a valid name that could not be created (the 20-input cap);
 * - `invalid`: anything else, such as `{{Customer Name}}` or `{{2x}}`, which the engine leaves as written.
 */
export type PlaceholderKind = 'input' | 'step' | 'reserved' | 'new' | 'unknown' | 'invalid';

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

/** IMM-3200: the names the engine gives a for-each's workflow (opened from a parent): never made inputs. */
export const FOR_EACH_RESERVED = ['item', 'item_index'];

/** Whether a token is reserved: a `steps.` path, or the for-each item names in `reserved` (with `item.<field>`). */
export function isReserved(token: string, reserved: Iterable<string>): boolean {
	if (token.startsWith('steps.')) return true;
	const set = new Set(reserved);
	return set.has(token) || (set.has('item') && token.startsWith('item.'));
}

export interface PromptScope {
	/** The declared input names. */
	inputs: Iterable<string>;
	/** The for-each item names, when the workflow is a for-each's (IMM-3200). */
	reserved: Iterable<string>;
	/** The values the step can see: a `steps.` token is a step value when it is one of these or inside one. */
	values: ValueOption[];
}

/** IMM-3200: what one placeholder is. `new` is only a state while editing: once committed it is an input or unknown. */
export function classify(token: string, scope: PromptScope): PlaceholderKind {
	if (new Set(scope.inputs).has(token)) return 'input';
	if (token.startsWith('steps.')) {
		const known = scope.values.some((v) => v.source === 'step' && (token === v.path || token.startsWith(`${v.path}.`)));
		return known ? 'step' : 'unknown';
	}
	if (isReserved(token, scope.reserved)) return 'reserved';
	if (isInputName(token)) return 'new';
	return 'invalid';
}

/**
 * IMM-3200: the one-tap fix for an invalid token: lowercase, runs of other characters become `_`, `_` trimmed from the
 * ends, a letter in front of a leading digit, cut to 40. '' when nothing is left.
 */
export function slugName(token: string): string {
	let s = token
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
 * IMM-3200: the inputs once a committed prompt is taken in: each valid name it writes that no input declares and that
 * is not reserved is added, in the order the prompt first writes it, required, its label from its name, while there is
 * room under the 20-input cap. The same list when nothing is added.
 */
export function withPromptInputs(inputs: InputDraft[], prompt: string, reserved: Iterable<string>): InputDraft[] {
	const have = new Set(inputs.map((i) => i.name));
	const add: InputDraft[] = [];
	for (const p of parsePrompt(prompt)) {
		if (!('raw' in p) || !isInputName(p.token) || have.has(p.token) || isReserved(p.token, reserved)) continue;
		if (inputs.length + add.length >= MAX_INPUTS) break;
		have.add(p.token);
		add.push({ ...newInput(), name: p.token, label: labelFromName(p.token) });
	}
	return add.length === 0 ? inputs : [...inputs, ...add];
}

const SERVER_TYPE = { text: 'text', number: 'number', list: 'text_list' } as const;

/**
 * IMM-3200: what a step's prompt may use, from the new editor's flow, in the classic editor's model
 * (`availableValues`): the inputs, then the steps that run before it in flow order (the rows above it, and in a
 * sequential group or a repeat the steps to its left), each with its answer and its outcomes' fields. A step whose
 * name another step shares is left out there, as its path would be ambiguous. `savedName` gives a field's stored name
 * when it has one; else the name it will be saved under.
 */
export function stepValues(flow: Flow, stepId: string, inputs: InputDraft[], savedName: (fieldId: string) => string | undefined = () => undefined): ValueOption[] {
	const all: { id: string; name: string; output_fields: { name: string; label: string; type: (typeof SERVER_TYPE)[OutputType] }[] }[] = [];
	const before: string[] = [];
	let found = false;
	for (const r of flow.rows) {
		const at = r.steps.findIndex((s) => s.id === stepId);
		if (at >= 0) {
			// Beside it in a parallel group runs at the same time: not before.
			if (r.repeat !== undefined || modeOf(r) === 'sequential') before.push(...r.steps.slice(0, at).map((s) => s.id));
			found = true;
		} else if (!found) before.push(...r.steps.map((s) => s.id));
		for (const s of r.steps) {
			const fields = s.outcomes.flatMap((o) => o.fields);
			const names = previewNames(fields.map((f, key) => ({ key, name: '', saved: false, label: f.label, type: SERVER_TYPE[f.type], description: '' })));
			all.push({
				id: s.id,
				name: s.title.trim() || UNTITLED,
				output_fields: fields.flatMap((f, i) => {
					const name = savedName(f.id) ?? names[i];
					return name ? [{ name, label: f.label.trim() || name, type: SERVER_TYPE[f.type] }] : [];
				})
			});
		}
	}
	return availableValues({
		steps: all,
		links: before.map((id) => ({ from_step_id: id, to_step_id: stepId })),
		inputs: inputs.filter((i) => i.name !== '').map((i) => ({ name: i.name, label: i.label.trim() || labelFromName(i.name), required: i.required, description: i.description })),
		selfID: stepId
	});
}

/**
 * IMM-3200: what the page gives each step card through Svelte context (the graph between them is left alone): the
 * values a step's prompt may use, and the reserved for-each item names. Functions, so a card reads the latest flow.
 */
export interface PromptHelp {
	values(stepId: string): ValueOption[];
	reserved(): string[];
}

export const PROMPT_HELP = Symbol('IMM-3200 prompt help');
