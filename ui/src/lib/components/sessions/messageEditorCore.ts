import type { Editor, JSONContent } from '@tiptap/core';
import type { Node as PMNode } from '@tiptap/pm/model';
import { Fragment, Slice } from '@tiptap/pm/model';

/**
 * The markdown side of the message editor (IMM-2950), kept out of the component so each rule can be tested by itself.
 * The one promise: what the page sends is what the editor shows. Three layers keep it:
 *  - a field that is plain text (one paragraph, no marks) is sent exactly as it stands;
 *  - otherwise the markdown is written with the fewest escapes that read back as the same document, and checked;
 *  - a value the editor would respell or lose text from is shown as plain text, so nothing the person wrote is changed or hidden.
 */

/** The markdown the editor itself last produced: a `value` equal to it is our own echo, not the page writing the field. */
export function isOwnEcho(md: string, emitted: string): boolean {
	return md === emitted;
}

/** Equal but for leading and trailing whitespace: the one difference between a text and its reading that is not a change. */
export function sameText(a: string, b: string): boolean {
	return a.trim() === b.trim();
}

type Writer = {
	codeTypes: Set<string>;
	encodeTextForMarkdown: (text: string, node: { marks?: ({ type: string } | string)[] }, parent?: { type?: string }) => string;
	parse: (md: string) => JSONContent;
	serialize: (doc: JSONContent) => string;
};
const writerOf = (ed: Editor) => (ed as unknown as { markdown: Writer }).markdown;

const trimEnd = (md: string) => md.replace(/\n{2,}$/, '');

// Escapes, by level. 1: only a backslash that would swallow the next character. 2: what turns text into formatting.
// 3 is the library's own full set. Each level is tried only if the one before did not read back as the same document.
const BACKSLASH = /\\(?=[!-/:-@[-`{-~])/g;
const INLINE = /([\\`[\]~<&]|\*(?!\s)|(?<!\s)\*|(?<![\p{L}\p{N}])_|_(?![\p{L}\p{N}]))/gu;
const LINE_START = /^(\s*)(#{1,6}(?=\s)|>|[-+](?=\s)|(\d+)([.)])(?=\s))/gm;

function level2(text: string): string {
	return text.replace(INLINE, '\\$1').replace(LINE_START, (_m, sp: string, mark: string, digits: string, dot: string) => (digits ? `${sp}${digits}\\${dot}` : `${sp}\\${mark}`));
}

/** The document without the empty paragraph the editor keeps after a last block (the way out of a list or fence). */
function trimmed(doc: PMNode): PMNode {
	const kids: PMNode[] = [];
	doc.forEach((n) => kids.push(n));
	while (kids.length && kids[kids.length - 1].type.name === 'paragraph' && kids[kids.length - 1].childCount === 0) kids.pop();
	return doc.type.create(doc.attrs, Fragment.from(kids));
}

/** The text of a field that is just text: one paragraph, plain runs only. Null otherwise. */
export function plainText(doc: PMNode): string | null {
	const t = trimmed(doc);
	if (t.childCount === 0) return '';
	if (t.childCount !== 1 || t.firstChild!.type.name !== 'paragraph') return null;
	let ok = true;
	t.firstChild!.forEach((n) => {
		if (!n.isText || n.marks.length > 0) ok = false;
	});
	return ok ? t.firstChild!.textContent : null;
}

/** Whether `md` reads back as the document the editor holds. */
function readsBack(ed: Editor, md: string): boolean {
	try {
		return trimmed(ed.schema.nodeFromJSON(writerOf(ed).parse(md))).eq(trimmed(ed.state.doc));
	} catch {
		return false;
	}
}

export type Serialiser = {
	/** The markdown the page sends for the editor's document. */
	serialise: () => string;
	/** The markdown of a document in JSON, written with the minimal escapes (to compare a paste with its text). */
	write: (doc: JSONContent) => string;
};

/** Narrow the editor's markdown writer and return the layered serialiser. */
export function createSerialiser(ed: Editor): Serialiser {
	const w = writerOf(ed);
	const library = w.encodeTextForMarkdown.bind(w);
	let level = 1;
	w.encodeTextForMarkdown = (text, node, parent) => {
		const inCode = (parent?.type != null && w.codeTypes.has(parent.type)) || (node.marks ?? []).some((m) => w.codeTypes.has(typeof m === 'string' ? m : m.type));
		if (inCode) return text;
		if (level === 1) return text.replace(BACKSLASH, '\\\\');
		if (level === 2) return level2(text);
		return library(text, node, parent);
	};
	const write = (doc: JSONContent) => {
		const saved = level;
		level = 1;
		try {
			return trimEnd(w.serialize(doc));
		} finally {
			level = saved;
		}
	};
	return {
		write,
		serialise() {
			const plain = plainText(ed.state.doc);
			if (plain !== null) return plain;
			try {
				for (level = 1; level <= 3; level++) {
					const md = trimEnd(ed.getMarkdown());
					if (readsBack(ed, md)) return md;
				}
				level = 1;
				return trimEnd(ed.getMarkdown());
			} finally {
				level = 1;
			}
		}
	};
}

/** A document of one plain paragraph holding `text` as it is, newlines and all. */
export function rawDoc(text: string): JSONContent {
	return { type: 'doc', content: [{ type: 'paragraph', content: text === '' ? [] : [{ type: 'text', text }] }] };
}

/**
 * Put the page's markdown into the editor. It is shown as formatting only if writing that formatting back gives the
 * same text (but for leading and trailing blank space). Otherwise (a table, an HTML block, an image, a `*` bullet,
 * a backslash, anything the editor would respell or lose) the text is shown as it is, one plain paragraph, so nothing
 * disappears or changes and a send is what is visible. Returns true when it fell back to plain text.
 */
export function loadMarkdown(ed: Editor, md: string, serialiser: Serialiser): boolean {
	// Not in the undo history: undo takes back what the person typed, not the text the page put there.
	ed.chain().setMeta('addToHistory', false).setContent(md, { contentType: 'markdown', emitUpdate: false }).run();
	if (md.trim() === '' || sameText(serialiser.serialise(), md)) return false;
	ed.chain().setMeta('addToHistory', false).setContent(rawDoc(md), { emitUpdate: false }).run();
	return true;
}

// ---- paste ----

/**
 * What a paste of plain text becomes. It becomes formatting only if writing that formatting back gives exactly the text
 * pasted (but for leading and trailing blank space): a fence, a list, a heading, bold. Anything else, a log, a stack
 * trace, a table, a regex, a path with backslashes, text with a star the editor would reshuffle, an unclosed fence, a
 * paste that mixes the two, is kept exactly as pasted, line for line, as one block of text. `null` means "use the default".
 */
export function pastedTextSlice(ed: Editor, serialiser: Serialiser, textIn: string): Slice | null {
	const text = textIn.replace(/\r\n?/g, '\n').replace(/\n+$/, '');
	if (text === '') return null;
	const literal = () => new Slice(Fragment.from(ed.schema.nodeFromJSON(rawDoc(text).content![0])), 1, 1);
	try {
		const json = writerOf(ed).parse(text);
		const doc = ed.schema.nodeFromJSON(json);
		const back = serialiser.write(doc.toJSON());
		if (!sameText(back, text)) return literal();
		return Slice.maxOpen(trimmed(doc).content);
	} catch {
		return literal();
	}
}

/** Clipboard HTML for a table or an image does not survive the editor: its plain flavour is the better paste. */
export function preferPlainFlavour(html: string, text: string): boolean {
	return text.trim() !== '' && /<(table|img)[\s>/]/i.test(html);
}

/** Style attributes and style elements in pasted HTML are dropped before the editor reads it: the CSP forbids them (and would report each). */
export function stripStyles(html: string): string {
	return html.replace(/<style[\s\S]*?<\/style\s*>/gi, '').replace(/\sstyle\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)/gi, '');
}

/**
 * Inline HTML in a message (`Vec<String>`, `<path>`, `<b>x</b>`) is text the person wrote, not markup to interpret
 * or drop, so it is read as text. A block of HTML keeps the library's reading (and the load check above catches a loss).
 */
export function keepInlineHtml(ed: Editor): void {
	const m = writerOf(ed) as unknown as { parseHTMLToken: (token: { block?: boolean; raw?: string; text?: string }) => unknown };
	const original = m.parseHTMLToken.bind(m);
	m.parseHTMLToken = (token) => (token.block ? original(token) : { type: 'text', text: token.raw ?? token.text ?? '' });
}

// ---- input rules ----

// There are no underscore rules: `__init__`, `_private_var` and `_snake_case_` are names people type, and underscores
// are the markers that most often sit inside words. `*x*` and `**x**` format as typed; underscores are written by the
// toolbar-less shortcuts (Ctrl/Cmd-I and Ctrl/Cmd-B) or pasted.
// CommonMark flanking: an opening marker has no space after it and a closing one no space before it, so `2 * 3 * 4` is
// arithmetic and `*x*` is emphasis. Tiptap's own rules let `* 3 *` through. Mod-I and Mod-B are unchanged.
export const STAR_ITALIC = /(?:^|\s)(\*(?![\s*])([^*]*[^*\s])\*)$/;
export const STAR_BOLD = /(?:^|\s)(\*\*(?![\s*])([^*]*[^*\s])\*\*)$/;
// A backtick pair is code only where it opens at a word start and wraps text with no space inside its edges, so a lone
// apostrophe-like backtick in prose (it`s a `tick) is not a code span.
export const CODE_SPAN = /(?:^|\s)(`(?![\s`])([^`]*[^`\s])`)$/;
