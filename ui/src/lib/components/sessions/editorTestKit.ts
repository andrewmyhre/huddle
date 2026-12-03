import { screen } from '@testing-library/svelte';
import { tick } from 'svelte';
import type { Editor } from '@tiptap/core';

/**
 * Test helpers for the message editor (IMM-2950). The field is a ProseMirror contenteditable, not a textarea, so
 * a test cannot set `.value` or fire `input` on it: it reads the markdown the editor serialises and writes through
 * the editor's own commands, which is what a keystroke does underneath (and what reaches the bound `value`).
 */
export function editorOf(field: HTMLElement): Editor {
	const e = (field as HTMLElement & { editor?: Editor }).editor;
	if (!e) throw new Error('not a message editor element');
	return e;
}

/** The field named `name`, wherever it sits (the follow-up box, the new-session form). */
export function messageField(name: string | RegExp): HTMLElement {
	return screen.getByRole('textbox', { name });
}

export async function findMessageField(name: string | RegExp): Promise<HTMLElement> {
	return screen.findByRole('textbox', { name });
}

/** What the page would send: the editor's markdown. */
export function markdownOf(field: HTMLElement): string {
	return editorOf(field).getMarkdown();
}

/** Replace the field's text with `md`, as if typed: the bound `value` follows. */
export async function typeMarkdown(field: HTMLElement, md: string): Promise<void> {
	editorOf(field).commands.setContent(md, { contentType: 'markdown', emitUpdate: true });
	await tick();
}

/**
 * Type `text` one character at a time through ProseMirror's text-input hook, the path a keystroke takes, so the
 * markdown input rules (`*x*`, `# `, `- `) fire as they do for a person. Falls back to inserting the character
 * when no rule takes it. (happy-dom cannot type; real typing is checked by `ui/scripts/message-editor-browser.mjs`.)
 */
export async function typeKeys(field: HTMLElement, text: string): Promise<void> {
	const ed = editorOf(field);
	ed.commands.focus('end');
	for (const ch of text) {
		const { from, to } = ed.state.selection;
		const handled = ed.view.someProp('handleTextInput', (f) => f(ed.view, from, to, ch, () => ed.state.tr.insertText(ch, from, to)));
		if (!handled) ed.view.dispatch(ed.state.tr.insertText(ch, from, to));
	}
	await tick();
}
