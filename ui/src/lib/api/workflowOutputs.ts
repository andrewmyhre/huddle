import { nameFromLabel } from './outputFields';

/**
 * Workflow outputs (IMM-3177): how the Outputs form names an output and words a type (the sources it offers are `availableValues` in `$lib/workflowValues`). The server
 * decides what is valid; this builds the choices from the steps it already read so a person picks, never types, a path.
 */

/** A step's name as a path segment, as the server writes it: lowercase, each run of other characters is "_". */
export function stepSlug(name: string): string {
	return name
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, '_')
		.replace(/^_+|_+$/g, '');
}

/** The words for a field type in the form. */
export const TYPE_WORDS: Record<string, string> = {
	text: 'text',
	number: 'number',
	yes_no: 'yes or no',
	text_list: 'list of text',
	object_list: 'list of objects'
};

/** A name for a new output made from its label, one no other output has. */
export function outputName(label: string, taken: Set<string>): string {
	const base = nameFromLabel(label);
	if (!taken.has(base)) return base;
	for (let i = 2; ; i++) {
		const n = `${base.slice(0, 40 - `_${i}`.length)}_${i}`;
		if (!taken.has(n)) return n;
	}
}
