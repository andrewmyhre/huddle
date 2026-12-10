/**
 * The caret logic behind the prompt field's `{{` suggestions (IMM-3180). Pure functions on a string and a caret
 * offset, so the rules are testable without a DOM.
 */

import type { WorkflowDeclaredInput } from '$lib/api/workflows';

/** One thing a prompt may refer to as `{{name}}`. Today these are the workflow's declared inputs. */
export interface PromptSuggestion {
	/** The placeholder name, inserted as `{{name}}`. */
	name: string;
	label: string;
	description?: string;
	/** Shown beside the label when set (later: the value's type). */
	kind?: string;
}

/** The `{{` span the caret is inside. `start` is the offset of the `{{`; `end` is where a pick stops replacing. */
export interface OpenPlaceholder {
	start: number;
	end: number;
	/** What was typed after the `{{`, without leading spaces. */
	filter: string;
}

/** The server's placeholder rule (`server/workflow_engine.go`). A new regex per call: a global one keeps state. */
const placeholderSource = String.raw`\{\{\s*([a-z][a-z0-9_]*)\s*\}\}`;

/**
 * The open `{{` before the caret, or null. Open means: nothing between the `{{` and the caret is a brace or a
 * newline, so a placeholder already closed earlier on the line does not count. A `}}` (or a lone `}`) directly
 * after the caret, with spaces allowed, is part of the span so a pick does not leave two.
 */
export function findOpenPlaceholder(text: string, caret: number): OpenPlaceholder | null {
	if (caret < 2 || caret > text.length) return null;
	const start = text.lastIndexOf('{{', caret - 2);
	if (start < 0) return null;
	const typed = text.slice(start + 2, caret);
	if (/[{}\n\r]/.test(typed)) return null;
	const after = text.slice(caret);
	// The rest of a name the caret is inside, then its }}; failing that, a }} or lone } right after the caret.
	const closing = /^[ \t]*[A-Za-z0-9_.-]*[ \t]*\}\}/.exec(after) ?? /^[ \t]*\}\}?/.exec(after);
	return { start, end: caret + (closing ? closing[0].length : 0), filter: typed.trimStart() };
}

/** Replaces the open span with `{{name}}` and puts the caret after it. */
export function applySuggestion(text: string, open: OpenPlaceholder, name: string): { text: string; caret: number } {
	const insert = `{{${name}}}`;
	return { text: text.slice(0, open.start) + insert + text.slice(open.end), caret: open.start + insert.length };
}

/** The suggestions matching what was typed: names that start with it first, then names or labels containing it. */
export function filterSuggestions(list: PromptSuggestion[], filter: string): PromptSuggestion[] {
	const f = filter.trim().toLowerCase();
	if (f === '') return list;
	const starts = list.filter((s) => s.name.toLowerCase().startsWith(f));
	const rest = list.filter((s) => !starts.includes(s) && (s.name.toLowerCase().includes(f) || s.label.toLowerCase().includes(f)));
	return [...starts, ...rest];
}

/** The placeholder names a prompt uses, each once, in order of first use. */
export function placeholderNames(text: string): string[] {
	const seen = new Set<string>();
	for (const m of text.matchAll(new RegExp(placeholderSource, 'g'))) seen.add(m[1]);
	return [...seen];
}

/** The names a prompt uses that are not in `known`: the engine would leave these as written. */
export function unknownPlaceholders(text: string, known: Iterable<string>): string[] {
	const ok = new Set(known);
	return placeholderNames(text).filter((n) => !ok.has(n));
}

/** The suggestions for a workflow's declared inputs. Later kinds of variable add their own entries to the list. */
export function promptSuggestions(inputs: WorkflowDeclaredInput[] | undefined): PromptSuggestion[] {
	return (inputs ?? []).map((i) => ({ name: i.name, label: i.label, description: i.description || undefined }));
}
