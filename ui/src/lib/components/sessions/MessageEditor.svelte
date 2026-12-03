<script lang="ts">
	import { onMount } from 'svelte';
	import { Editor } from '@tiptap/core';
	import type { Node as PMNode } from '@tiptap/pm/model';
	import type { EditorState } from '@tiptap/pm/state';
	import { closeHistory } from '@tiptap/pm/history';
	import Link from '@tiptap/extension-link';
	import Bold from '@tiptap/extension-bold';
	import Italic from '@tiptap/extension-italic';
	import Paragraph from '@tiptap/extension-paragraph';
	import Strike from '@tiptap/extension-strike';
	import Code from '@tiptap/extension-code';
	import { markInputRule } from '@tiptap/core';
	import { createSerialiser, isOwnEcho, keepInlineHtml, loadMarkdown, CODE_SPAN, STAR_BOLD, STAR_ITALIC, pastedTextSlice, preferPlainFlavour, stripStyles, type Serialiser } from './messageEditorCore';
	import StarterKit from '@tiptap/starter-kit';
	import { Markdown } from '@tiptap/markdown';
	import { Placeholder } from '@tiptap/extensions';

	/**
	 * The WYSIWYG message field (IMM-2950, option B of IMM-2597): ProseMirror through Tiptap, the markers hidden,
	 * markdown in and out. `value` is the markdown the editor serialises; the page sends exactly that. Enter and
	 * Shift+Enter are the caller's (`onkeydown`, as with the textarea this replaced); an Enter the caller leaves alone
	 * splits the block, and Shift+Enter that the caller leaves alone is a newline character inside it (IMM-2951).
	 */
	let {
		value = $bindable(''),
		id,
		label,
		disabled = false,
		placeholder,
		inline = false,
		rows = 2,
		onkeydown,
		onpaste,
		onfocus,
		oninput,
		onselection,
		describedby,
		aria = {},
		field = $bindable()
	}: {
		value: string;
		id: string;
		label: string;
		disabled?: boolean;
		placeholder?: string;
		inline?: boolean;
		rows?: number;
		onkeydown?: (e: KeyboardEvent) => void;
		onpaste?: (e: ClipboardEvent) => void;
		onfocus?: () => void;
		/** The person changed the text (not the page writing it). */
		oninput?: () => void;
		/**
		 * The text of the caret's line before the caret (a line break counts as one character), or '' when there is a range
		 * selection or the caret is in code: what an `@` trigger is read from. Called when it changes (IMM-2951).
		 */
		onselection?: (before: string) => void;
		describedby?: string;
		/** Extra aria attributes for the textbox (the mention combobox wiring); undefined values are left off. */
		aria?: Record<string, string | boolean | undefined>;
		/** The editable element, for focus. */
		field?: HTMLElement | undefined;
	} = $props();

	/** What `onselection` reports for a state. Code is never searched for an `@`: it is text, not a message to someone. */
	function beforeCaret(state: EditorState): string {
		const { selection } = state;
		if (!selection.empty) return '';
		const at = selection.$from;
		if (!at.parent.isTextblock || at.parent.type.spec.code) return '';
		if (at.marks().some((m) => m.type.spec.code)) return '';
		return at.parent.textBetween(0, at.parentOffset, undefined, '\n');
	}
	let lastBefore = '';

	/**
	 * End an IME composition in progress, so the text it holds is the document's before anything is written over it. A script
	 * edit in the middle of a composition is replayed by the browser when the composition commits (the typed `@ad` lands again
	 * after the pick). Blurring commits it in Chromium, on a phone keyboard as on a desktop IME; the caller focuses the field after.
	 * Resolves true when there was a composition to end.
	 */
	export async function settleComposition(): Promise<boolean> {
		const view = editor?.view;
		if (!view || !view.composing) return false;
		view.dom.blur();
		// The commit arrives as compositionend, and ProseMirror clears its flag a few milliseconds later.
		for (let i = 0; i < 40 && view.composing; i++) await new Promise((r) => setTimeout(r, 10));
		return true;
	}

	/**
	 * Replace the `count` characters before the caret with `text`, as one undoable edit, and keep the focus (a tap on a suggestion).
	 * Returns false when the editor is not there or the range is not inside the caret's line.
	 */
	export function replaceBeforeCaret(count: number, text: string): boolean {
		if (!editor || count < 0) return false;
		const { selection } = editor.state;
		if (!selection.empty || selection.$from.parentOffset < count) return false;
		const to = selection.from;
		// Its own undo step, so undo takes back the pick and leaves what was typed before it (typing within half a second would join it).
		editor.view.dispatch(closeHistory(editor.state.tr));
		editor.view.dispatch(editor.state.tr.insertText(text, to - count, to).scrollIntoView());
		editor.view.focus();
		return true;
	}

	let host: HTMLDivElement | undefined = $state();
	let editor: Editor | undefined;
	let serialiser: Serialiser | undefined;
	// The markdown the editor itself last produced: a `value` equal to it is our own echo and must not reset the document
	// (that would move the caret on every keystroke); any other `value` is the page writing the field (cleared after a send, a pick).
	let emitted = '';
	// The document right after the page wrote the text: an update that leaves it so is not the person typing.
	let loadedDoc: PMNode | null = null;

	// A bare address is text, not a link: what is typed or pasted is sent as it is, and it reads back as the same text.
	const PlainAddresses = Link.extend({
		// No paste rule that turns a pasted `a.py` or `https://x` into a link: a paste is text, and markdown links are read by the paste parser.
		addPasteRules: () => [],
		parseMarkdown(token, helpers) {
			if (!token.raw?.startsWith('[')) return helpers.createTextNode(token.raw ?? token.text ?? '');
			return helpers.applyMark('link', helpers.parseInline(token.tokens ?? []), { href: token.href, title: token.title || null });
		}
	});

	// Emphasis typed as markdown (stars, backticks) only where CommonMark would read it as emphasis or code (see STAR_ITALIC). No underscore rules.
	// Their paste rules are off too: markdown in a paste is read once, by the paste parser, and kept only if it reads back identically;
	// a mark rule on top would reshuffle text (`2 * 3 * 4`) that the parser left alone.
	const FlankedItalic = Italic.extend({
		addPasteRules: () => [],
		addInputRules() {
			return [markInputRule({ find: STAR_ITALIC, type: this.type })];
		}
	});
	const FlankedBold = Bold.extend({
		addPasteRules: () => [],
		addInputRules() {
			return [markInputRule({ find: STAR_BOLD, type: this.type })];
		}
	});

	// A newline in a paragraph is the character `\n` (Shift+Enter, a pasted log): the editor must read it back from the page as one
	// when the person types beside it, not turn it into a line-break node, so the paragraph keeps its whitespace as it stands.
	const NewlineParagraph = Paragraph.extend({ whitespace: 'pre' as const });
	const PlainStrike = Strike.extend({ addPasteRules: () => [] });
	const FlankedCode = Code.extend({
		addPasteRules: () => [],
		addInputRules() {
			return [markInputRule({ find: CODE_SPAN, type: this.type })];
		}
	});

	function attrs(): Record<string, string> {
		const a: Record<string, string> = {
			id: `${id}-field`,
			role: 'textbox',
			'aria-multiline': 'true',
			'aria-label': label,
			spellcheck: 'true',
			autocapitalize: 'sentences'
		};
		if (disabled) a['aria-disabled'] = 'true';
		if (placeholder) a['aria-placeholder'] = placeholder;
		if (describedby) a['aria-describedby'] = describedby;
		for (const [k, v] of Object.entries(aria)) if (v !== undefined) a[k] = String(v);
		return a;
	}

	onMount(() => {
		const ed = new Editor({
			element: host,
			// The stylesheet is ours (below): Tiptap's injected <style> element is blocked by style-src 'self'.
			injectCSS: false,
			editable: !disabled,
			extensions: [
				StarterKit.configure({ paragraph: false, bold: false, italic: false, strike: false, code: false, underline: false, dropcursor: false, gapcursor: false, link: false }),
				NewlineParagraph,
				FlankedBold,
				FlankedItalic,
				PlainStrike,
				FlankedCode,
				PlainAddresses.configure({ openOnClick: false, autolink: false, linkOnPaste: false }),
				Markdown,
				// A function, so a placeholder the page changes later (a dormant session's "Message to resume") is read each time it is drawn.
				Placeholder.configure({ placeholder: () => placeholder ?? '' })
			],
			editorProps: {
				attributes: attrs(),
				handleKeyDown: (_view, event) => {
					onkeydown?.(event);
					if (event.defaultPrevented) return true;
					// An IME's Shift+Enter belongs to the IME (it composes with it): no newline from here, and the editor's own
					// Shift+Enter binding (a line-break node) must not take it either, so the key is held.
					if (event.key === 'Enter' && event.shiftKey && (event.isComposing || event.keyCode === 229)) return true;
					if (event.key === 'Enter' && event.shiftKey) {
						// A newline is the character `\n` in the text, as the textarea this replaced wrote it, so what is sent is one `\n` and
						// the message reads back the same. Not a block split: in a list item it stays in the item, in a paragraph it adds no paragraph.
						if (editor?.isActive('codeBlock')) return !!editor.commands.newlineInCode();
						const view = editor?.view;
						if (!view) return false;
						view.dispatch(view.state.tr.insertText('\n').scrollIntoView());
						return true;
					}
					return false;
				},
				// Before the editor's own paste handling, which reads the clipboard text: a pasted file is the page's (attachments).
				handleDOMEvents: {
					// A drop of files is the page's (attachments): the editor must not read the file's name or address as text.
					// The default is prevented here so a page with no tray does not make the browser open the file.
					drop: (_view, event) => {
						if (!event.dataTransfer || !Array.from(event.dataTransfer.types ?? []).includes('Files')) return false;
						event.preventDefault();
						return true;
					},
					paste: (view, event) => {
						// ProseMirror skips an event whose default was prevented, so a paste the page took is not also read as text.
						onpaste?.(event);
						if (event.defaultPrevented) return false;
						const html = event.clipboardData?.getData('text/html') ?? '';
						const text = event.clipboardData?.getData('text/plain') ?? '';
						// A table or an image does not survive the editor: take the text the source offered with it.
						if (html && preferPlainFlavour(html, text)) {
							event.preventDefault();
							view.pasteText(text, event);
							return true;
						}
						return false;
					}
				},
				transformPastedHTML: stripStyles,
				clipboardTextParser: (text) => (editor && serialiser ? pastedTextSlice(editor, serialiser, text) : null) as never
			},
			onUpdate: ({ editor: e }) => {
				// The document is still the one the page wrote (Tiptap reports an update for that write even when asked not to).
				if (loadedDoc && e.state.doc.eq(loadedDoc)) return;
				loadedDoc = null;
				const md = serialiser!.serialise();
				// Tiptap also reports an update for a change that leaves the markdown alone (setEditable): not the person typing.
				if (isOwnEcho(md, emitted)) return;
				emitted = md;
				value = md;
				oninput?.();
			},
			onTransaction: ({ editor: e }) => {
				const b = beforeCaret(e.state);
				if (b === lastBefore) return;
				lastBefore = b;
				onselection?.(b);
			},
			onFocus: () => onfocus?.()
		});
		editor = ed;
		serialiser = createSerialiser(ed);
		keepInlineHtml(ed);
		loadMarkdown(ed, value, serialiser);
		loadedDoc = ed.state.doc;
		emitted = value;
		field = ed.view.dom as HTMLElement;
		return () => {
			ed.destroy();
			editor = undefined;
		};
	});

	$effect(() => {
		const v = value;
		if (!editor || isOwnEcho(v, emitted)) return;
		emitted = v;
		loadMarkdown(editor, v, serialiser!);
		loadedDoc = editor.state.doc;
	});
	$effect(() => {
		editor?.setEditable(!disabled);
	});
	$effect(() => {
		const a = attrs();
		editor?.setOptions({ editorProps: { ...editor.options.editorProps, attributes: a } });
	});
</script>

<div class="editor" class:inline class:disabled bind:this={host} style:--rows={rows}></div>

<style>
	.editor {
		display: block;
		width: 100%;
		box-sizing: border-box;
	}
	.editor :global(.ProseMirror) {
		font: inherit;
		padding: 0.4rem var(--editor-pr, 3.25rem) 0.4rem 0.5rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		box-sizing: border-box;
		min-height: calc(var(--rows) * 1.5em + 0.8rem + 2px);
		max-height: 30dvh;
		overflow-y: auto;
		white-space: pre-wrap;
		word-wrap: break-word;
		outline: none;
		cursor: text;
	}
	.editor :global(.ProseMirror:focus-visible) {
		outline: 2px solid var(--accent);
		outline-offset: 1px;
	}
	.editor.disabled :global(.ProseMirror) {
		opacity: 0.6;
		cursor: default;
	}
	.editor.inline :global(.ProseMirror) {
		min-height: var(--touch, 44px);
		padding-block: 0.625rem;
		line-height: 1.5rem;
	}
	.editor :global(.ProseMirror > :first-child) {
		margin-top: 0;
	}
	.editor :global(.ProseMirror > :last-child) {
		margin-bottom: 0;
	}
	.editor :global(p) {
		margin: 0 0 0.4rem;
	}
	.editor :global(h1),
	.editor :global(h2),
	.editor :global(h3),
	.editor :global(h4),
	.editor :global(h5),
	.editor :global(h6) {
		margin: 0.2rem 0 0.4rem;
		line-height: 1.25;
	}
	.editor :global(h1) {
		font-size: 1.4em;
	}
	.editor :global(h2) {
		font-size: 1.25em;
	}
	.editor :global(h3) {
		font-size: 1.1em;
	}
	.editor :global(ul),
	.editor :global(ol) {
		margin: 0 0 0.4rem;
		padding-left: 1.5rem;
	}
	.editor :global(li > p) {
		margin: 0;
	}
	.editor :global(blockquote) {
		margin: 0 0 0.4rem;
		padding-left: 0.75rem;
		border-left: 3px solid var(--border);
		color: var(--ink-dim);
	}
	.editor :global(code) {
		font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
		font-size: 0.9em;
		padding: 0.1em 0.3em;
		border-radius: 0.25rem;
		background: color-mix(in srgb, var(--accent) 12%, transparent);
	}
	.editor :global(pre) {
		margin: 0 0 0.4rem;
		padding: 0.5rem;
		border-radius: 0.35rem;
		background: color-mix(in srgb, var(--border) 35%, transparent);
		overflow-x: auto;
	}
	.editor :global(pre code) {
		padding: 0;
		background: none;
	}
	.editor :global(a) {
		color: var(--accent);
		text-decoration: underline;
	}
	.editor :global(hr) {
		border: 0;
		border-top: 1px solid var(--border);
		margin: 0.5rem 0;
	}
	/* The placeholder is the first empty block's data attribute (Placeholder extension), so it takes no space of its own. */
	.editor :global(p.is-editor-empty:first-child::before) {
		content: attr(data-placeholder);
		float: left;
		height: 0;
		pointer-events: none;
		color: var(--ink-dim);
	}
	@media (max-width: 640px) {
		.editor :global(.ProseMirror) {
			font-size: 1rem;
		}
	}
</style>
