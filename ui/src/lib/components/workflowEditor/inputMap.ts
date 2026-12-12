import { templateProblem } from './prompts';

/**
 * IMM-3227: a Workflow step's input mapping (the server's `input_map`), as the new editor edits it on the Workflow card
 * and on a call-form for-each's card. Pure code, so the rules are testable without a DOM.
 */

/** An input the called workflow declares, as much of it as mapping needs. */
export interface CalleeInput {
	name: string;
	label?: string;
	required?: boolean;
}

/** IMM-3227: the server's caps (maxInputMapEntries, maxInputMapValue, server/workflow_templates.go). */
export const MAX_INPUT_MAP = 20;
export const MAX_MAP_VALUE = 2000;
/** IMM-3227: a key's rule, as the server's (workflowInputName, maxWorkflowInputName). */
export const MAX_INPUT_NAME = 40;
export const isInputName = (k: string): boolean => k.length <= MAX_INPUT_NAME && /^[a-z][a-z0-9_]*$/.test(k);

/** One line of the mapping: a declared input, or a key the callee no longer declares (a leftover, to remove). */
export interface MappingRow {
	name: string;
	label: string;
	required: boolean;
	declared: boolean;
	value: string;
}

/** IMM-3227: the callee's inputs in its order, then each mapped key it does not declare, in the map's order. */
export function mappingRows(map: Record<string, string>, inputs: CalleeInput[] | null | undefined): MappingRow[] {
	const declared = (inputs ?? []).map((i) => ({ name: i.name, label: i.label?.trim() || i.name, required: i.required ?? false, declared: true, value: map[i.name] ?? '' }));
	const known = new Set(declared.map((d) => d.name));
	const leftovers = Object.keys(map)
		.filter((k) => !known.has(k))
		.map((name) => ({ name, label: name, required: false, declared: false, value: map[name] }));
	return [...declared, ...leftovers];
}

/** IMM-3227: the required inputs with no value, as the server's missing_input (a value of only spaces counts as none). */
export const unmappedRequired = (map: Record<string, string>, inputs: CalleeInput[] | null | undefined): string[] =>
	(inputs ?? []).filter((i) => i.required && (map[i.name] ?? '').trim() === '').map((i) => i.name);

/** IMM-3227: the mapped keys the callee does not declare, as the server's undeclared_input. */
export function undeclaredKeys(map: Record<string, string>, inputs: CalleeInput[] | null | undefined): string[] {
	const known = new Set((inputs ?? []).map((i) => i.name));
	return Object.keys(map).filter((k) => !known.has(k));
}

/** IMM-3227: what the card warns of, in the server's words (missing_input, undeclared_input), so the two agree. */
export function mappingWarnings(stepName: string, calleeName: string, map: Record<string, string>, inputs: CalleeInput[] | null | undefined): string[] {
	return [
		...unmappedRequired(map, inputs).map((n) => `step "${stepName}" does not map the required input "${n}" of "${calleeName}"`),
		...undeclaredKeys(map, inputs).map((n) => `step "${stepName}" maps the input "${n}", which "${calleeName}" does not declare`)
	];
}

/**
 * IMM-3227: why one value may not be saved, in words that follow "The input <name> ", or '' when it may: at most 2000
 * characters, no NUL, and a well-formed template, as the server's cleanInputMap.
 */
export function mapValueProblem(value: string): string {
	if (Array.from(value).length > MAX_MAP_VALUE) return `is over ${MAX_MAP_VALUE} characters. Shorten it`;
	if (value.includes('\u0000')) return "can't contain a NUL character. Remove it";
	return templateProblem(value);
}

/**
 * IMM-3227: the map with one value set. A blank value takes the key out, so nothing empty is saved; a new key past the
 * 20-entry cap is refused (null). The same map when nothing changes.
 */
export function setMapValue(map: Record<string, string>, name: string, value: string): Record<string, string> | null {
	if (value === '') {
		if (!(name in map)) return map;
		const { [name]: _gone, ...rest } = map;
		return rest;
	}
	if (map[name] === value) return map;
	if (!(name in map) && Object.keys(map).length >= MAX_INPUT_MAP) return null;
	return { ...map, [name]: value };
}

/**
 * IMM-3227: a newly picked workflow's starting mapping (startMap's) under the mapping already there, which Change keeps:
 * a key the map has keeps its value, and a starting key is left out once the map is at the 20-entry cap. Keys the new
 * workflow does not declare stay, shown as leftovers to remove.
 */
export function keepMap(start: Record<string, string>, map: Record<string, string>): Record<string, string> {
	if (Object.keys(map).length >= MAX_INPUT_MAP) return { ...map };
	return { ...start, ...map };
}

/** IMM-3227: the map without a key (a leftover being removed). */
export function removeMapKey(map: Record<string, string>, name: string): Record<string, string> {
	return setMapValue(map, name, '') ?? map;
}

/**
 * IMM-3227: why a whole map may not be saved, as a save-pause reason naming the step, or null: the 20-entry cap, then the
 * first value (in sorted key order, as the server checks) that is not one it takes.
 */
export function inputMapProblem(stepName: string, map: Record<string, string>): string | null {
	const keys = Object.keys(map).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
	if (keys.length > MAX_INPUT_MAP) return `“${stepName}” maps more than ${MAX_INPUT_MAP} inputs. Remove one to save.`;
	for (const k of keys) {
		if (!isInputName(k)) return `“${stepName}” maps ${k}, which is not an input name (a lowercase letter, then lowercase letters, digits or underscores, at most ${MAX_INPUT_NAME} characters). Remove it to save.`;
		const why = mapValueProblem(map[k]);
		if (why) return `The input ${k} of “${stepName}” ${why} to save.`;
	}
	return null;
}
