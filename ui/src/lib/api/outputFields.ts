import type { components } from './openapi';

/**
 * The structured output a prompt step declares (IMM-3176, ADR 0005 section 4.5). The editor works on rows, with
 * a label and a type the person picks; the machine name later steps read it by is made from the label, so nobody
 * types an identifier or JSON.
 */
export type OutputField = components['schemas']['OutputField'];
export type OutputSubField = components['schemas']['OutputSubField'];

/** IMM-3274: a field is one of these base types and, with `list` set, a list of it. */
export const FIELD_TYPES = [
	{ value: 'text', label: 'Text' },
	{ value: 'number', label: 'Number' },
	{ value: 'yes_no', label: 'Yes or no' },
	{ value: 'object', label: 'Object' }
] as const;
/** What a field of an object may be: one level, so no object inside an object. Each may be a list. */
export const SUB_FIELD_TYPES = FIELD_TYPES.filter((t) => t.value !== 'object');

/** A server type as a base type and a list flag: the legacy `text_list` and `object_list` are text and object with `list`. */
export function splitType(type: string, list?: boolean): { type: string; list: boolean } {
	if (type === 'text_list') return { type: 'text', list: true };
	if (type === 'object_list') return { type: 'object', list: true };
	return { type, list: !!list };
}

export const MAX_FIELDS = 20;

export interface SubRow {
	key: number;
	name: string;
	/** True for a field that was saved: its name is kept when the label changes, because later steps may read it. */
	saved: boolean;
	label: string;
	type: string;
	/** IMM-3274: a list of its type. */
	list: boolean;
	description: string;
}
export interface FieldRow extends SubRow {
	fields: SubRow[];
	/** The answer the field belongs to (IMM-3195), kept as stored: the editor does not show it yet, but must not drop it on save. */
	answer_id?: string;
}

let seq = 0;
export const nextKey = () => seq++;

export function newSubRow(): SubRow {
	return { key: nextKey(), name: '', saved: false, label: '', type: 'text', list: false, description: '' };
}
export function newFieldRow(): FieldRow {
	return { ...newSubRow(), fields: [] };
}

/** Rows to edit from what the step stores. */
export function toRows(fields: OutputField[] | undefined | null): FieldRow[] {
	return (fields ?? []).map((f) => ({
		key: nextKey(),
		name: f.name,
		saved: true,
		label: f.label,
		...splitType(f.type, f.list),
		description: f.description ?? '',
		fields: (f.fields ?? []).map((s) => ({ key: nextKey(), name: s.name, saved: true, label: s.label, ...splitType(s.type, s.list), description: s.description ?? '' })),
		...(f.answer_id ? { answer_id: f.answer_id } : {})
	}));
}

/** A field name made from a label: lowercase letters, digits and underscores, starting with a letter, at most 40 characters. */
export function nameFromLabel(label: string): string {
	let n = label
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, '_')
		.replace(/^_+|_+$/g, '');
	if (n === '') n = 'field';
	if (!/^[a-z]/.test(n)) n = `f_${n}`;
	return n.slice(0, 40).replace(/_+$/, '') || 'field';
}

function uniqueName(base: string, taken: Set<string>): string {
	if (!taken.has(base)) return base;
	for (let i = 2; ; i++) {
		const suffix = `_${i}`;
		const n = `${base.slice(0, 40 - suffix.length)}${suffix}`;
		if (!taken.has(n)) return n;
	}
}

/** A row is kept when it has a label, or was saved: clearing a saved row's label is a mistake to report, never a silent delete. */
const kept = <T extends SubRow>(r: T) => r.saved || r.label.trim() !== '';

/** Names for the rows that are kept (the others get ""): a saved row keeps its name, a new one takes one from its label that no other row has. */
function namesOf<T extends SubRow>(rows: T[]): string[] {
	const taken = new Set(rows.filter((r) => r.saved).map((r) => r.name));
	return rows.map((r) => {
		if (!kept(r)) return '';
		if (r.saved) return r.name;
		const n = uniqueName(nameFromLabel(r.label), taken);
		taken.add(n);
		return n;
	});
}

/** The name each row will be saved under, aligned with the rows ("" for a row that is left out), for showing before saving. */
export function previewNames<T extends SubRow>(rows: T[]): string[] {
	return namesOf(rows);
}

/** The declaration to send. A new row with no label is a field not yet written, left out. */
export function toFields(rows: FieldRow[]): OutputField[] {
	const names = namesOf(rows);
	const out: OutputField[] = [];
	rows.forEach((r, i) => {
		if (!kept(r)) return;
		const f: OutputField = { name: names[i], label: r.label.trim(), type: r.type as OutputField['type'], description: r.description.trim() };
		if (r.list) f.list = true;
		if (r.answer_id) f.answer_id = r.answer_id;
		if (r.type === 'object') {
			const subNames = namesOf(r.fields);
			f.fields = [];
			r.fields.forEach((s, j) => {
				if (kept(s)) f.fields!.push({ name: subNames[j], label: s.label.trim(), type: s.type as OutputSubField['type'], ...(s.list ? { list: true } : {}), description: s.description.trim() });
			});
		}
		out.push(f);
	});
	return out;
}

/** A reason the rows cannot be saved, in the person's words, or null. */
export function outputsProblem(rows: FieldRow[]): string | null {
	for (const r of rows) {
		if (r.saved && r.label.trim() === '') return `Give the output ${r.name} a label, or remove it.`;
		if (r.label.trim() === '') continue;
		if (r.type !== 'object') continue;
		const sub = r.fields.find((s) => s.saved && s.label.trim() === '');
		if (sub) return `Give the field ${sub.name} of “${r.label.trim()}” a label, or remove it.`;
		if (r.fields.every((s) => !kept(s))) return `Give the object “${r.label.trim()}” at least one field, or change its type.`;
	}
	return null;
}
