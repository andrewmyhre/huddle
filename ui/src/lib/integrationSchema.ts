/**
 * Draws a form from an integration level's JSON Schema (IMM-3025, ADR 0004
 * section 3.3 as amended). The server hands each level's schema (an object
 * schema, draft 2020-12) with `writeOnly` marking a secret and `readOnly` a
 * property the server sets. This is the small subset a settings form needs:
 * string (plain or enum), integer, number, boolean, an array of objects with
 * plain properties (a row editor, IMM-3147) and, for anything else, a JSON text
 * box. `x-options` names a server-side option source and `examples` feed placeholders. The server validates
 * again on every write, so nothing here is a security check: it only shapes
 * the inputs and the body.
 */
export type FormFieldKind = 'text' | 'select' | 'integer' | 'number' | 'boolean' | 'json' | 'rows' | 'object';

/** One row of a row editor, as the form holds it: every value a string, a boolean for a toggle. */
export type RowDraft = Record<string, string | boolean>;

export type FormField = {
	name: string;
	label: string;
	description: string;
	kind: FormFieldKind;
	/** A secret (writeOnly): sent once, never shown, stored sealed. */
	secret: boolean;
	/** Set by the server (readOnly): shown, never sent. */
	serverSet: boolean;
	required: boolean;
	options: string[];
	maxLength?: number;
	minimum?: number;
	maximum?: number;
	/** Example values from the schema `examples`, shown as the placeholder. */
	examples: string[];
	/** Names a server-side option source (`x-options`), for example "storage-classes". */
	optionSource?: string;
	/** The schema `default`, used to prefill a new row. */
	defaultValue?: string;
	/** For kind "rows": the inputs of one row, one per item property. */
	items?: FormField[];
	/** For kind "object": one field per property of a nested object (a labelled fieldset). */
	children?: FormField[];
};

type Schema = Record<string, unknown>;
const obj = (v: unknown): Schema => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Schema) : {});

const SIMPLE: FormFieldKind[] = ['text', 'select', 'integer', 'number', 'boolean'];

function fieldOf(name: string, p: Schema, required: boolean, depth = 0): FormField {
	const type = typeof p.type === 'string' ? p.type : '';
	const options = Array.isArray(p.enum) ? (p.enum as unknown[]).map(String) : [];
	const secret = p.writeOnly === true;
	const serverSet = p.readOnly === true;
	let kind: FormFieldKind = 'json';
	let items: FormField[] | undefined;
	let children: FormField[] | undefined;
	if (type === 'string') kind = options.length > 0 ? 'select' : 'text';
	else if (type === 'integer') kind = 'integer';
	else if (type === 'number') kind = 'number';
	else if (type === 'boolean') kind = 'boolean';
	else if (type === 'object' && Object.keys(obj(p.properties)).length > 0 && depth < 2) {
		const childRequired = new Set(Array.isArray(p.required) ? (p.required as unknown[]).map(String) : []);
		const inner = Object.entries(obj(p.properties)).map(([n, v]) => fieldOf(n, obj(v), childRequired.has(n), depth + 1));
		// A fieldset draws plain inputs and objects of them (one level more); anything else keeps the JSON box.
		if (inner.every((f) => (SIMPLE.includes(f.kind) || f.kind === 'object') && !f.secret && !f.serverSet)) {
			kind = 'object';
			children = [...inner.filter((f) => f.required), ...inner.filter((f) => !f.required)];
		}
	} else if (type === 'array') {
		const it = obj(p.items);
		if (it.type === 'object' && Object.keys(obj(it.properties)).length > 0) {
			const itemRequired = new Set(Array.isArray(it.required) ? (it.required as unknown[]).map(String) : []);
			const inner = Object.entries(obj(it.properties)).map(([n, v]) => fieldOf(n, obj(v), itemRequired.has(n)));
			// A row editor draws plain inputs only; anything nested keeps the JSON box.
			if (inner.every((f) => SIMPLE.includes(f.kind) && !f.secret && !f.serverSet)) {
				kind = 'rows';
				// Required inputs first, the rest in the order the schema lists them.
				items = [...inner.filter((f) => f.required), ...inner.filter((f) => !f.required)];
			}
		}
	}
	return {
		name,
		label: typeof p.title === 'string' && p.title !== '' ? p.title : name,
		description: typeof p.description === 'string' ? p.description : '',
		kind,
		secret,
		serverSet,
		required: required && !serverSet,
		options,
		maxLength: typeof p.maxLength === 'number' ? p.maxLength : undefined,
		minimum: typeof p.minimum === 'number' ? p.minimum : undefined,
		maximum: typeof p.maximum === 'number' ? p.maximum : undefined,
		examples: Array.isArray(p.examples) ? (p.examples as unknown[]).map(String) : [],
		optionSource: typeof p['x-options'] === 'string' && p['x-options'] !== '' ? (p['x-options'] as string) : undefined,
		defaultValue: p.default === undefined || p.default === null || typeof p.default === 'object' ? undefined : String(p.default),
		items,
		children
	};
}

/** The properties of a level schema, sorted by name, with the required ones first. */
export function fieldsOf(schema: unknown): FormField[] {
	const s = obj(schema);
	const props = obj(s.properties);
	const required = new Set(Array.isArray(s.required) ? (s.required as unknown[]).map(String) : []);
	const out = Object.keys(props).map((name) => fieldOf(name, obj(props[name]), required.has(name)));
	return out.sort((a, b) => Number(b.required) - Number(a.required) || a.name.localeCompare(b.name));
}

/** A nested object's inputs, flattened: each leaf with its path ("builtin/sessions/class") from the form's top level. */
export function leavesOf(f: FormField, prefix = f.name): { path: string; field: FormField }[] {
	if (f.kind !== 'object') return [{ path: prefix, field: f }];
	return (f.children ?? []).flatMap((c) => leavesOf(c, `${prefix}/${c.name}`));
}

function pick(v: unknown, segs: string[]): unknown {
	let cur = v;
	for (const sg of segs) {
		if (!cur || typeof cur !== 'object' || Array.isArray(cur)) return undefined;
		cur = (cur as Record<string, unknown>)[sg];
	}
	return cur;
}

/** The form's string/boolean state for the stored public values; a secret is never filled in. */
export function initialValues(fields: FormField[], config: Record<string, unknown> | undefined): Record<string, string | boolean> {
	const out: Record<string, string | boolean> = {};
	for (const f of fields) {
		if (f.secret || f.serverSet) continue;
		if (f.kind === 'object') {
			for (const l of leavesOf(f)) {
				const lv = pick(config, l.path.split('/'));
				out[l.path] = l.field.kind === 'boolean' ? lv === true : lv === undefined || lv === null ? '' : String(lv);
			}
			continue;
		}
		const v = config?.[f.name];
		if (f.kind === 'boolean') out[f.name] = v === true;
		else if (v === undefined || v === null) out[f.name] = '';
		else if (f.kind === 'json' || f.kind === 'rows') out[f.name] = JSON.stringify(v, null, 2);
		else out[f.name] = String(v);
	}
	return out;
}

export class SchemaFormError extends Error {}

/**
 * The request body for a form: public values coerced to their types (an empty
 * optional input is left out, so a replace drops it), each typed secret sent
 * once and an empty one left out (which keeps the stored value). Throws a
 * SchemaFormError naming the field when a number or JSON box does not parse.
 */
export function toBody(
	fields: FormField[],
	values: Record<string, string | boolean>,
	secrets: Record<string, string>
): { config: Record<string, unknown>; secrets?: Record<string, string> } {
	const config: Record<string, unknown> = {};
	const sec: Record<string, string> = {};
	for (const f of fields) {
		if (f.serverSet) continue;
		if (f.secret) {
			if (secrets[f.name]) sec[f.name] = secrets[f.name];
			continue;
		}
		if (f.kind === 'object') {
			const built: Record<string, unknown> = {};
			for (const l of leavesOf(f)) {
				const raw = values[l.path];
				let val: unknown;
				if (l.field.kind === 'boolean') val = raw === true ? true : undefined;
				else {
					const text = typeof raw === 'string' ? raw.trim() : '';
					if (text === '') continue;
					if (l.field.kind === 'integer' || l.field.kind === 'number') {
						const n = Number(text);
						if (!Number.isFinite(n) || (l.field.kind === 'integer' && !Number.isInteger(n)))
							throw new SchemaFormError(`${f.label}, ${l.field.label} must be ${l.field.kind === 'integer' ? 'a whole number' : 'a number'}.`);
						val = n;
					} else val = text;
				}
				if (val === undefined) continue;
				const segs = l.path.split('/').slice(1);
				let cur = built;
				for (const sg of segs.slice(0, -1)) cur = (cur[sg] ??= {}) as Record<string, unknown>;
				cur[segs[segs.length - 1]] = val;
			}
			// An object with nothing set is left out, not sent as {}.
			if (Object.keys(built).length > 0) config[f.name] = built;
			continue;
		}
		const raw = values[f.name];
		if (f.kind === 'boolean') {
			config[f.name] = raw === true;
			continue;
		}
		const text = typeof raw === 'string' ? raw.trim() : '';
		if (text === '') continue;
		if (f.kind === 'integer' || f.kind === 'number') {
			const n = Number(text);
			if (!Number.isFinite(n) || (f.kind === 'integer' && !Number.isInteger(n))) throw new SchemaFormError(`${f.label} must be ${f.kind === 'integer' ? 'a whole number' : 'a number'}.`);
			config[f.name] = n;
		} else if (f.kind === 'json' || f.kind === 'rows') {
			try {
				config[f.name] = JSON.parse(text);
			} catch {
				throw new SchemaFormError(`${f.label} is not valid JSON.`);
			}
		} else {
			config[f.name] = text;
		}
	}
	return { config, ...(Object.keys(sec).length > 0 ? { secrets: sec } : {}) };
}

/** The public values to send back unchanged (a toggle): everything stored that the server does not own. */
export function keepConfig(fields: FormField[], config: Record<string, unknown> | undefined): Record<string, unknown> {
	const out: Record<string, unknown> = {};
	for (const f of fields) {
		const v = config?.[f.name];
		if (!f.secret && !f.serverSet && v !== undefined && v !== null) out[f.name] = v;
	}
	return out;
}

/** The schema of one level of a kind, if the kind lists it. */
export function levelSchema(levels: { level: string; schema: Record<string, unknown> }[] | null | undefined, level: string): Record<string, unknown> | undefined {
	return (levels ?? []).find((l) => l.level === level)?.schema;
}

/** A blank row for a row editor: toggles off, inputs empty, a schema default filled in. */
export function emptyDraft(items: FormField[]): RowDraft {
	const d: RowDraft = {};
	for (const f of items) d[f.name] = f.kind === 'boolean' ? f.defaultValue === 'true' : (f.defaultValue ?? '');
	return d;
}

/** The rows of a stored array, as drafts. Anything that is not an object is skipped. */
export function draftsOf(items: FormField[], value: unknown): RowDraft[] {
	if (!Array.isArray(value)) return [];
	return value
		.filter((r) => r && typeof r === 'object' && !Array.isArray(r))
		.map((r) => {
			const row = r as Record<string, unknown>;
			const d: RowDraft = {};
			for (const f of items) {
				const v = row[f.name];
				d[f.name] = f.kind === 'boolean' ? v === true : v === undefined || v === null ? '' : String(v);
			}
			return d;
		});
}

/** The array a set of drafts stands for. An empty optional input is left out. Throws a SchemaFormError naming the row. */
export function rowsFromDrafts(f: FormField, drafts: RowDraft[]): Record<string, unknown>[] {
	const items = f.items ?? [];
	return drafts.map((d, i) => {
		const row: Record<string, unknown> = {};
		for (const it of items) {
			const raw = d[it.name];
			if (it.kind === 'boolean') {
				row[it.name] = raw === true;
				continue;
			}
			const text = typeof raw === 'string' ? raw.trim() : '';
			if (text === '') continue;
			if (it.kind === 'integer' || it.kind === 'number') {
				const n = Number(text);
				if (!Number.isFinite(n) || (it.kind === 'integer' && !Number.isInteger(n)))
					throw new SchemaFormError(`${f.label}, row ${i + 1}: ${it.label} must be ${it.kind === 'integer' ? 'a whole number' : 'a number'}.`);
				row[it.name] = n;
			} else row[it.name] = text;
		}
		return row;
	});
}

/** The JSON text of a set of drafts (what the "view as JSON" toggle shows). */
export function draftsToText(f: FormField, drafts: RowDraft[]): string {
	return JSON.stringify(rowsFromDrafts(f, drafts), null, 2);
}

/** Checks JSON text against a row editor's item schema as the person types. Null when it is fine, else one plain sentence. */
export function validateRowsText(f: FormField, text: string): string | null {
	if (text.trim() === '') return null;
	let v: unknown;
	try {
		v = JSON.parse(text);
	} catch {
		return `${f.label} is not valid JSON.`;
	}
	if (!Array.isArray(v)) return `${f.label} must be a list (a JSON array).`;
	for (let i = 0; i < v.length; i++) {
		const where = `${f.label}, row ${i + 1}`;
		const r = v[i];
		if (!r || typeof r !== 'object' || Array.isArray(r)) return `${where} must be an object.`;
		const row = r as Record<string, unknown>;
		for (const it of f.items ?? []) {
			const x = row[it.name];
			if (x === undefined || x === null || x === '') {
				if (it.required) return `${where}: ${it.label} is required.`;
				continue;
			}
			if (it.kind === 'boolean' && typeof x !== 'boolean') return `${where}: ${it.label} must be true or false.`;
			if (it.kind === 'integer' && !(typeof x === 'number' && Number.isInteger(x))) return `${where}: ${it.label} must be a whole number.`;
			if (it.kind === 'number' && typeof x !== 'number') return `${where}: ${it.label} must be a number.`;
			if ((it.kind === 'text' || it.kind === 'select') && typeof x !== 'string') return `${where}: ${it.label} must be text.`;
			if (it.kind === 'select' && !it.options.includes(String(x))) return `${where}: ${it.label} must be one of ${it.options.join(', ')}.`;
		}
	}
	return null;
}

const KEYWORD_TEXT: Record<string, string> = {
	minLength: 'cannot be empty',
	maxLength: 'is too long',
	enum: 'is not an allowed value',
	type: 'has the wrong type',
	minimum: 'is too small',
	maximum: 'is too large',
	pattern: 'is not in the expected format',
	format: 'is not in the expected format',
	additionalProperties: 'is not a known setting'
};

/**
 * Maps a server validation answer to the field it names. The server reports each
 * failure as "/path: keyword" (for example "/classes/0/name: minLength" or
 * "/: required org_cap"), possibly after a lead-in; the first path segment is the
 * field. A row path becomes "row 1, name ...". A failure the form cannot place is
 * left out, so the caller keeps showing the whole message.
 */
export function fieldErrorsFrom(text: string | null | undefined, fields: FormField[]): Record<string, string> {
	const out: Record<string, string> = {};
	if (!text) return out;
	const known = new Set(fields.map((f) => f.name));
	const re = /(\/[A-Za-z0-9_./-]*): ([A-Za-z]+)(?: ([A-Za-z0-9_, -]+?))?(?=;|$)/g;
	for (const m of text.matchAll(re)) {
		const segs = m[1].split('/').filter((x) => x !== '');
		const [kw, rest] = [m[2], m[3] ?? ''];
		let field: string | undefined;
		let msg: string;
		if (segs.length === 0) {
			if (kw !== 'required') continue;
			for (const n of rest.split(',').map((x) => x.trim())) {
				if (known.has(n) && !out[n]) out[n] = 'This is required.';
			}
			continue;
		}
		field = segs[0];
		if (!known.has(field)) continue;
		// A failure inside a nested object lands on the input it names.
		const leaf = fields.flatMap((f) => (f.kind === 'object' ? leavesOf(f) : [])).find((l) => l.path === segs.join('/'));
		if (leaf) {
			const text = kw === 'required' ? 'This is required.' : `This ${KEYWORD_TEXT[kw] ?? 'is not valid'}.`;
			out[leaf.path] = out[leaf.path] ? `${out[leaf.path]} ${text}` : text;
			continue;
		}
		const what = KEYWORD_TEXT[kw] ?? 'is not valid';
		if (kw === 'required') {
			msg = segs.length > 1 ? `Row ${Number(segs[1]) + 1}: ${rest} is required.` : 'This is required.';
		} else if (segs.length >= 3 && /^\d+$/.test(segs[1])) msg = `Row ${Number(segs[1]) + 1}: ${segs[2]} ${what}.`;
		else if (segs.length === 2 && /^\d+$/.test(segs[1])) msg = `Row ${Number(segs[1]) + 1} ${what}.`;
		else msg = `This ${what}.`;
		out[field] = out[field] ? `${out[field]} ${msg}` : msg;
	}
	return out;
}
