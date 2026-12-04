/**
 * Draws a form from an integration level's JSON Schema (IMM-3025, ADR 0004
 * section 3.3 as amended). The server hands each level's schema (an object
 * schema, draft 2020-12) with `writeOnly` marking a secret and `readOnly` a
 * property the server sets. This is the small subset a settings form needs:
 * string (plain or enum), integer, number, boolean and, for anything else (an
 * array of objects, a nested object), a JSON text box. The server validates
 * again on every write, so nothing here is a security check: it only shapes
 * the inputs and the body.
 */
export type FormFieldKind = 'text' | 'select' | 'integer' | 'number' | 'boolean' | 'json';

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
};

type Schema = Record<string, unknown>;
const obj = (v: unknown): Schema => (v && typeof v === 'object' && !Array.isArray(v) ? (v as Schema) : {});

/** The properties of a level schema, sorted by name, with the required ones first. */
export function fieldsOf(schema: unknown): FormField[] {
	const s = obj(schema);
	const props = obj(s.properties);
	const required = new Set(Array.isArray(s.required) ? (s.required as unknown[]).map(String) : []);
	const out: FormField[] = [];
	for (const name of Object.keys(props)) {
		const p = obj(props[name]);
		const type = typeof p.type === 'string' ? p.type : '';
		const options = Array.isArray(p.enum) ? (p.enum as unknown[]).map(String) : [];
		const secret = p.writeOnly === true;
		const serverSet = p.readOnly === true;
		let kind: FormFieldKind = 'json';
		if (type === 'string') kind = options.length > 0 ? 'select' : 'text';
		else if (type === 'integer') kind = 'integer';
		else if (type === 'number') kind = 'number';
		else if (type === 'boolean') kind = 'boolean';
		out.push({
			name,
			label: typeof p.title === 'string' && p.title !== '' ? p.title : name,
			description: typeof p.description === 'string' ? p.description : '',
			kind,
			secret,
			serverSet,
			required: required.has(name) && !serverSet,
			options,
			maxLength: typeof p.maxLength === 'number' ? p.maxLength : undefined,
			minimum: typeof p.minimum === 'number' ? p.minimum : undefined,
			maximum: typeof p.maximum === 'number' ? p.maximum : undefined
		});
	}
	return out.sort((a, b) => Number(b.required) - Number(a.required) || a.name.localeCompare(b.name));
}

/** The form's string/boolean state for the stored public values; a secret is never filled in. */
export function initialValues(fields: FormField[], config: Record<string, unknown> | undefined): Record<string, string | boolean> {
	const out: Record<string, string | boolean> = {};
	for (const f of fields) {
		if (f.secret || f.serverSet) continue;
		const v = config?.[f.name];
		if (f.kind === 'boolean') out[f.name] = v === true;
		else if (v === undefined || v === null) out[f.name] = '';
		else if (f.kind === 'json') out[f.name] = JSON.stringify(v, null, 2);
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
		} else if (f.kind === 'json') {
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
