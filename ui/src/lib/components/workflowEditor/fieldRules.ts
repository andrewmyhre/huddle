import { toFields, type FieldRow, type SubRow } from '$lib/api/outputFields';

/**
 * IMM-3245: the server's rules on a step's declared output fields (cleanOutputFields, server/workflow_output_fields.go;
 * docs/workflows.md "Declared step outputs"), so the new editor pauses saving in the server's words rather than send a
 * declaration it would refuse. Names are made from labels (outputFields.ts), so the name rule always holds and names
 * are unique; the rest is checked here: at most 20 fields per step and per object, a label of 1 to 100 characters, a
 * description of at most 500, no NUL, and a list of objects with at least one field (of type text, number, yes_no or
 * text_list: the editor offers no other). IMM-3244: and the whole declaration at most 60000 bytes as JSON.
 */

/** The server's maxOutputFields: per step, and per object of a list of objects. */
export const MAX_OUTPUT_FIELDS = 20;
/** The server's maxOutputFieldLabel, in characters once trimmed. */
export const MAX_FIELD_LABEL = 100;
/** The server's maxOutputFieldDesc, in characters once trimmed. */
export const MAX_FIELD_DESCRIPTION = 500;

/** The server's words for a full object. */
export const OBJECT_FULL = 'an object has at most 20 fields';
/** The server's words for a list of objects with no field. */
export const OBJECT_EMPTY = 'a list of objects needs at least one field for the objects';

/** IMM-3244: the server's maxOutputFieldsBytes, the most a declaration may take as JSON. */
export const MAX_DECLARATION_BYTES = 60000;
/** IMM-3244: the server's words for a declaration over MAX_DECLARATION_BYTES. */
export const DECLARATION_TOO_LARGE = 'the output declaration is too large: shorten the labels and descriptions or declare fewer fields';

/** IMM-3244: the server's maxAnswerCondition (server/workflow_steps.go), in characters once trimmed. */
export const MAX_CONDITION = 1000;

const chars = (s: string) => Array.from(s).length;

/**
 * IMM-3244: how many bytes a value takes as Go's json.Marshal writes it: JSON.stringify's UTF-8, with <, >, &, U+2028
 * and U+2029 escaped as \u00XX (6 bytes), as Go escapes them.
 */
export function goJSONBytes(value: unknown): number {
	const json = JSON.stringify(value).replace(/[<>&\u2028\u2029]/g, '\\u0000');
	return new TextEncoder().encode(json).length;
}

/**
 * IMM-3244: the server's check on an answer's condition (cleanStepAnswers), in its words, or ''. A condition is the text
 * telling the agent when to pick the answer: at most 1000 characters once trimmed, no NUL character.
 */
export function conditionProblem(condition: string): string {
	const c = condition.trim();
	if (chars(c) > MAX_CONDITION) return "an answer's condition must be at most 1000 characters";
	if (c.includes('\u0000')) return "an answer's condition must not contain a NUL character";
	return '';
}
/** A row the save writes: one with a label, or a saved one (outputFields.ts keeps the same rows). */
const written = (r: SubRow) => r.saved || r.label.trim() !== '';

/** The server's cleanFieldHead: why a field's label or description is refused, in its words, or ''. */
export function headProblem(label: string, description: string): string {
	const l = label.trim();
	const d = description.trim();
	if (l === '' || chars(l) > MAX_FIELD_LABEL) return 'the label must be 1 to 100 characters';
	if (chars(d) > MAX_FIELD_DESCRIPTION) return 'the description must be at most 500 characters';
	if (l.includes('\u0000') || d.includes('\u0000')) return 'must not contain a NUL character';
	return '';
}

/**
 * Why a step's declaration may not be saved, in the server's words after the field's label, or null. A new row with no
 * label is left out, as the save leaves it (a saved one with none is outputsProblem's to report).
 */
export function declarationProblem(rows: FieldRow[]): string | null {
	const kept = rows.filter(written);
	if (kept.length > MAX_OUTPUT_FIELDS) return 'A step declares at most 20 output fields. Remove one to save.';
	for (const r of kept) {
		if (r.label.trim() === '') continue;
		const where = `Output field “${r.label.trim()}”`;
		const head = headProblem(r.label, r.description);
		if (head) return `${where}: ${head}.`;
		if (r.type !== 'object_list') continue;
		const subs = r.fields.filter(written);
		if (subs.length === 0) return `${where}: ${OBJECT_EMPTY}.`;
		if (subs.length > MAX_OUTPUT_FIELDS) return `${where}: ${OBJECT_FULL}.`;
		for (const s of subs) {
			if (s.label.trim() === '') continue;
			const bad = headProblem(s.label, s.description);
			if (bad) return `${where} field “${s.label.trim()}”: ${bad}.`;
		}
	}
	// IMM-3244: the server's 60000-byte cap on the declaration as JSON, so the save pauses rather than meet a 422.
	if (goJSONBytes(toFields(rows)) > MAX_DECLARATION_BYTES) return `${DECLARATION_TOO_LARGE[0].toUpperCase()}${DECLARATION_TOO_LARGE.slice(1)}.`;
	return null;
}
