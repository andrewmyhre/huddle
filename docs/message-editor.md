# The message editor (IMM-2950, option B of IMM-2597)

The composer's message field is a WYSIWYG editor: markdown shown as formatting with the markers hidden (type `**x**` and it becomes bold, `# ` makes a heading, `- ` a list, ``` ``` ``` a code block). What the page sends is the markdown the editor writes out, the same `value` string the textarea held. It is the owner's decision of 2026-11-22 (option B).

## Library

Tiptap 3 (`@tiptap/core`, `@tiptap/starter-kit`, `@tiptap/markdown`, `@tiptap/extensions` for the placeholder, `@tiptap/pm`), which is ProseMirror underneath. Chosen because its markdown extension parses with `marked`, which the stream already uses, and because it works under the UI's CSP (below). Everything is in `ui/src/lib/components/sessions/MessageEditor.svelte`; `Composer.svelte` mounts it in place of the textarea, so `FollowUpBox` and `NewSession` did not change.

Bundle (all JS under `build/_app`, `pnpm build`, measured on 2026-12-02 after the last change): 1,061,917 bytes before, 1,524,511 after (+462,594 raw, +44%); gzip of the concatenated JS 347,144 before, 495,333 after (+148,189). CSS 209,468 before, 211,276 after. The editor lands in the Sessions page's route chunk (`nodes/5`, 625,799 bytes), not in the shared entry; it is not split further.

## CSP

`style-src 'self'` forbids a `<style>` element and a `style` attribute written as markup. Tiptap injects a `<style>` element unless `injectCSS: false`, which `MessageEditor` sets; the editor's stylesheet is the component's own CSS (a build file). ProseMirror and Svelte set styles through the CSSOM, which the policy allows. Checked in real Chromium against the policy from `deploy/ui-security-headers.conf` (script hashes filled in), at 1280 and 390 px, on the new-session form and the follow-up box: typing, formatting, undo, paste, an IME composition (CDP `imeSetComposition`) and sending raise one `style-src-attr` report that the unmodified main raises too on the new-session page (measured on the build before this change, where the field is a textarea), so it is not the editor's.

Pasting HTML is the exception, and it was found in review: the editor reads clipboard HTML by putting it in a detached element, and a `style="..."` attribute or a `<style>` element in that markup is blocked by the policy and reported (`style-src-attr`, `style-src-elem`). The paste is not harmed, only reported. `transformPastedHTML` (`stripStyles`) now removes style attributes and style elements before the editor reads the HTML, so a paste raises no report; `MessageEditor.test.ts` pins the function and that a pasted `style` is gone. Scripts, event handlers and iframes in pasted HTML never reach the document, because only the schema's nodes and marks survive the parse (probed with `<script>`, `onclick`, `onerror`, `javascript:` and an iframe: nothing ran and nothing was inserted).

## Keys

- The page's `onkeydown` is called first. Whatever it prevents, the editor leaves alone: Enter sends (`enterToSend`), unchanged.
- An Enter the page does not take (a phone's, where Enter is a newline) splits the block.
- Shift+Enter, when the page leaves it (the owner's decision, IMM-2951): one newline character (`\n`) in the text, exactly what the textarea wrote, so the message is sent with a single `\n` and a restored draft shows the same text. It is not a block split and not a `<br>`: in a list item it stays in the item (no new item, no list continuation), in a paragraph it adds no paragraph, and in a code block it is a newline in the block. Paragraphs keep their whitespace (`whitespace: 'pre'`) so typing beside a newline does not turn it into a line-break node. In markdown a line starting `# `, `- ` or a fence after such a newline is text, sent as typed. During an IME composition (`isComposing`, or keyCode 229) the key is the IME's: it adds no newline. On a phone, where Enter is a newline, Enter splits the block and the markers work on every line.
- Mentions (IMM-2951): `@` is read from the caret's line before the caret (`onselection`), never in code or over a range, and a pick replaces the typed `@query` at the caret as its own undo step (`replaceBeforeCaret`). A tap on a suggestion during an IME composition first ends the composition (`settleComposition`) and then picks against the text it left. A follow-up draft stores the picked ids beside its text, and a restore keeps those whose `@name` is still in the text.
- Drop and paste of files (IMM-2951): a drop of files on the field is the page's (attachments) and is never read as text; a paste of an image with markup that has no words (a browser's "Copy image") attaches, and markup with words in it is text the editor reads, never dropped.
- IME: ProseMirror ignores keydowns while its own composition flag is set, so Enter that confirms a composition neither splits a block nor reaches the send handler.
- Undo and redo are the editor's history (Ctrl/Cmd-Z, and the mobile keyboard's).
- Paste: `onpaste` runs before the editor reads the clipboard, so a pasted file is the page's (attachments); text pastes as formatted text.

## Paste

The rule, in `pastedTextSlice` (`messageEditorCore.ts`): pasted plain text becomes formatting only if it reads back identically, that is, if the markdown the editor would write for that formatting is the pasted text again, ignoring only leading and trailing whitespace. Otherwise it is sent exactly as pasted, line for line, as one block of text (one paragraph whose lines are kept, no blank lines added, nothing escaped).

- Becomes formatting: a fence that is closed, a list written with `-` and indented as the editor writes it, a heading, bold and italic written with `**` and `*`, a paragraph of plain prose.
- Stays exactly as pasted: a log or stack trace, any text with indentation markdown would flatten, a markdown table, a regex or shell line with backslashes (`foo\.bar\(x\)\$`), a UNC path (`\\server\share`), `C:\!x and a\*b`, `2 * 3 * 4`, `*` bullets, `__b__` and `_i_`, an unclosed fence (no closing fence is added), HTML, and any paste that mixes the two. A mixed paste is therefore not formatted at all: its `# heading?`, `- item` and `**bold**` lines show and send as the text they are, and nothing in it is escaped.
- The check is exact text. The earlier check compared letters and digits only, which let a paste lose its backslashes and have `2 * 3 * 4` rearranged.
- A bare address or file name is never turned into a link (autolink, link-on-paste and the link and mark paste rules are off); the mark paste rules are off because the paste parser reads markdown once.
- Clipboard HTML that holds a table or an image is replaced by the text flavour the source offered with it. Other HTML pastes as formatting (bold, lists, links) with scripts, handlers and styles dropped.
- A file on the clipboard is the page's (attachments), before any of this.

## Typing emphasis

`*x*` and `**x**` become emphasis as they are typed, and `` `x` `` becomes code, but only where CommonMark would read them that way: no space after the opening marker and none before the closing one, and for a backtick a start of text or a space before the opening one (`STAR_ITALIC`, `STAR_BOLD`, `CODE_SPAN`). Tiptap's own rules turned `2 * 3 * 4` into `2  3  4` with `3` in italics and a lone backtick in prose (``it`s a `tick``) into code. There are no underscore rules at all: `__init__`, `_private_var` and `_snake_case_name_` are names people type, and typing them used to send `**init**` and `*snake*case_name_`. Ctrl/Cmd-I and Ctrl/Cmd-B are unchanged. A bare address typed in a message is not made a link.

## What is sent is what is shown

Three rules, in `messageEditorCore.ts`:

1. A field that is plain text (one paragraph, no formatting) is sent exactly as it stands. `Vec<String> at C:\tmp & a_b [x] 2 * 3 <path> see https://ex.com/a_b ok` goes out byte for byte and comes back the same after a failed send or a reload. Inline HTML (`<path>`, `<b>x</b>`) and bare addresses are read as text.
2. Otherwise the markdown is written with the fewest escapes that read back as the same document: first none but a backslash before punctuation, then the escapes that stop text turning into formatting, then the library's full set. Each is checked by parsing it back and comparing the documents.
3. When the page writes a value into the field (a saved draft, a failed send put back), the editor is loaded and read back. It is shown as formatting only if writing it back gives the same text (ignoring leading and trailing whitespace); otherwise (a table, an HTML block, an image, a `*` bullet, a backslash) the value is shown as plain text, one paragraph with its newlines. `value` is always what the page wrote until the person types, so what is sent is what is visible.

## Checked in a real browser

`ui/scripts/message-editor-browser.mjs` (`pnpm build && node scripts/message-editor-browser.mjs`) drives the built UI in headless Chromium under the real CSP at 1280 and 390 px with the API mocked, and exits 1 on any mismatch (a disabled Send is reported as a mismatch, not a crash): 27 cases at each width, typed text, stars, underscores and backticks, typed addresses, pasted logs, fences, lists, tables, HTML tables, hostile HTML, backslash and star strings, an unclosed fence, a mixed paste, and drafts loaded on open. For each it checks the POST body, that a failed send restores the same text and a resend posts the same body, the links, code blocks, `<em>` and `<strong>` made, hostile content, and the CSP reports (only the one the page raises without the editor is allowed). It needs `playwright-core` (`PLAYWRIGHT_CORE=/dir/with/node_modules`) and a Chromium (`CHROME=...`), and adds no dependency to `ui/`. It is not in CI (the CI image has no browser); run it when `MessageEditor.svelte` or `messageEditorCore.ts` changes. It is what covers the typed-autolink option, which happy-dom cannot exercise: with `autolink: true` it fails on the typed address.

## Screen readers

The editable element is `role="textbox"`, `aria-multiline="true"`, named by `aria-label` (the composer's label), with `aria-placeholder`, `aria-disabled` when disabled, and the mention combobox attributes (`aria-haspopup`, `aria-expanded`, `aria-controls`, `aria-activedescendant`) passed through from `Composer`. Formatting is real elements (`strong`, `em`, `code`, `ul`, `h1`), so it is announced as such.

## Markdown that does not round-trip exactly

Pinned in `MessageEditor.test.ts`, "markdown round trip". The writer is narrowed (see "What is sent is what is shown"): no `&amp;` encoding, no escaped underscore inside a word (`snake_case_name`), no escaped spaced star (`1 * 2`), no escaped `<path>` or `[x]`, and the trailing blank lines the writer leaves after a last list, quote, rule or fence are removed.

Same meaning, different spelling (typing or loading a document that has formatting): `__b__` and `_i_` become `**b**` and `*i*`; `*` bullets become `-`; `~~~` fences and indented code become backtick fences; `***` becomes `---`; a reference link is inlined and its definition dropped; a quote inside a quote gets a quoted blank line. A value the page loads keeps its own spelling until the person types.

Kept as text, not as the thing it describes: an image, a markdown table, an HTML block and a task list load as plain text (rule 3 above), so they are visible, sent unchanged, and not rendered as an image, table or boxes in the field. Pasted, a markdown table is kept as text and an image's alt text arrives as text.

Plain-text fields are sent as they stand, so a field that is plain text and holds a markdown-looking line (a pasted `# x`, or `*a*`) is sent as that text and the stream renders it as markdown, as the textarea's text was.

## Not here yet (IMM-2951)

Probed at 1280 and 390 px: the inline follow-up field is 46px high (44px floor plus the border) with Send inside its right edge, grows to the 30dvh ceiling and then scrolls, and nothing overflows horizontally; sending posts the markdown (`hi **there**  \nline 0  \nline 1 ...`). Not probed: a real phone keyboard.

Mention picking still reads the `@` at the end of the text, since the editor has no caret offset into the markdown string; the list and its tests work for text typed at the end. Drop and paste of files keep their handlers.
