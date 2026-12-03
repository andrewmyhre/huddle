import { ApiError, problemText } from '$lib/api';

/**
 * The per-turn options of a message (IMM-2403): the sampling temperature and
 * the JSON Schema of a structured reply. Both are optional and are sent only
 * when set. This file holds their client-side checks and the mapping of a
 * server 422 onto the field it names; it holds no state.
 */

export type OptionField = 'temperature' | 'output_schema';
export type OptionErrors = Partial<Record<OptionField, string>>;

/** The most the API takes of a schema. */
export const MAX_SCHEMA_BYTES = 64 * 1024;

/** A temperature field's text as a number: undefined when empty, else the number or an error. */
export function parseTemperature(text: string): { value?: number; error?: string } {
	const t = text.trim();
	if (t === '') return {};
	const n = Number(t);
	if (!Number.isFinite(n)) return { error: 'Temperature must be a number.' };
	// The widest range any provider takes; the API checks the provider's own.
	if (n < 0 || n > 2) return { error: 'Temperature must be from 0 to 2.' };
	return { value: n };
}

/** A schema field's text as a value: undefined when empty, else the parsed JSON object or an error. */
export function parseSchema(text: string): { value?: Record<string, unknown>; error?: string } {
	const t = text.trim();
	if (t === '') return {};
	if (new TextEncoder().encode(t).length > MAX_SCHEMA_BYTES) return { error: 'The schema is over 64 KiB.' };
	let v: unknown;
	try {
		v = JSON.parse(t);
	} catch {
		return { error: 'The schema is not valid JSON.' };
	}
	if (v === null || typeof v !== 'object' || Array.isArray(v)) return { error: 'The schema must be a JSON object.' };
	return { value: v as Record<string, unknown> };
}

export type ParsedOptions = { options: { temperature?: number; output_schema?: unknown }; errors: OptionErrors };

/** Check both fields; options carries only what is set, and errors is empty when it is safe to send. */
export function parseOptions(temperature: string, schema: string): ParsedOptions {
	const t = parseTemperature(temperature);
	const s = parseSchema(schema);
	const options: ParsedOptions['options'] = {};
	const errors: OptionErrors = {};
	if (t.error) errors.temperature = t.error;
	else if (t.value !== undefined) options.temperature = t.value;
	if (s.error) errors.output_schema = s.error;
	else if (s.value !== undefined) options.output_schema = s.value;
	return { options, errors };
}

/**
 * Split a 422's field errors into those that name an option field
 * (body.temperature, body.output_schema) and the rest. `rest` is the text
 * for the other errors, empty when every error was mapped, and null when
 * nothing was mapped (the caller shows the error as before).
 */
export function splitOptionErrors(e: unknown): { fields: OptionErrors; rest: string | null } {
	const fields: OptionErrors = {};
	if (!(e instanceof ApiError) || e.status !== 422 || !e.problem) return { fields, rest: null };
	const errs = Array.isArray(e.problem.errors) ? e.problem.errors : [];
	const others: typeof errs = [];
	for (const x of errs) {
		const loc = typeof x?.location === 'string' ? x.location : '';
		const msg = typeof x?.message === 'string' ? x.message : '';
		const f: OptionField | null = loc === 'body.temperature' ? 'temperature' : loc === 'body.output_schema' ? 'output_schema' : null;
		if (f && msg !== '') fields[f] = fields[f] ? `${fields[f]}; ${msg}` : msg;
		else others.push(x);
	}
	if (Object.keys(fields).length === 0) return { fields, rest: null };
	return { fields, rest: others.length === 0 ? '' : problemText({ ...e.problem, errors: others }) };
}

/** The explanation shown when a provider takes no temperature. */
export const NO_TEMPERATURE = 'This provider takes no temperature (its models do not accept one). Use an output schema for repeatable answers.';

/**
 * Why a provider takes no temperature, or null when it does or is not known.
 * The server decides (accepts_temperature on GET .../providers, from the rule
 * the create and message checks use); a provider not in the list is left
 * enabled and the 422 answers.
 */
export function temperatureRefusal(choice: { accepts_temperature: boolean } | undefined): string | null {
	return choice && !choice.accepts_temperature ? NO_TEMPERATURE : null;
}
