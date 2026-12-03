import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { readFileSync } from 'node:fs';
import { tick } from 'svelte';
import Harness from './MessageEditorHarness.svelte';
import { editorOf, markdownOf, messageField, typeKeys, typeMarkdown } from './editorTestKit';
import { isOwnEcho, preferPlainFlavour, sameText, stripStyles } from './messageEditorCore';

afterEach(cleanup);

const out = () => screen.getByTestId('out').getAttribute('data-value');
const typedCount = () => Number(screen.getByTestId('out').getAttribute('data-typed'));
function mount(props: Record<string, unknown> = {}) {
	const r = render(Harness, { props });
	return { field: messageField('Msg'), harness: r.component as unknown as { write: (v: string) => void } };
}

describe('MessageEditor markup (IMM-2950)', () => {
	it('shows markdown as formatting with the markers hidden', () => {
		const { field } = mount({ initial: '# Title\n\n**bold** *it* `code` ~~gone~~\n\n- one\n- two' });
		expect(field.querySelector('h1')?.textContent).toBe('Title');
		expect(field.querySelector('strong')?.textContent).toBe('bold');
		expect(field.querySelector('em')?.textContent).toBe('it');
		expect(field.querySelector('code')?.textContent).toBe('code');
		expect(field.querySelector('s')?.textContent).toBe('gone');
		expect([...field.querySelectorAll('li')].map((l) => l.textContent)).toEqual(['one', 'two']);
		expect(field.textContent).not.toMatch(/[*#`~]/);
	});

	it('is a multiline textbox named by its label, with the id the label points at and the extra aria passed through', () => {
		const { field } = mount({ aria: { 'aria-haspopup': 'listbox', 'aria-expanded': false, 'aria-activedescendant': undefined } });
		expect(field.getAttribute('role')).toBe('textbox');
		expect(field.getAttribute('aria-multiline')).toBe('true');
		expect(field.getAttribute('aria-label')).toBe('Msg');
		expect(field.id).toBe('h-field');
		expect(field.getAttribute('aria-haspopup')).toBe('listbox');
		expect(field.getAttribute('aria-expanded')).toBe('false');
		expect(field.hasAttribute('aria-activedescendant')).toBe(false);
		expect(field.getAttribute('contenteditable')).toBe('true');
	});

	it('is read-only and says so when disabled, and editable again after', async () => {
		const { rerender } = render(Harness, { props: { disabled: true } });
		const field = messageField('Msg');
		expect(field.getAttribute('contenteditable')).toBe('false');
		expect(field.getAttribute('aria-disabled')).toBe('true');
		await rerender({ disabled: false });
		expect(field.getAttribute('contenteditable')).toBe('true');
		expect(field.hasAttribute('aria-disabled')).toBe(false);
	});

	it('shows the placeholder on the empty field, names it for screen readers, and follows a change', async () => {
		const { rerender } = render(Harness, { props: { placeholder: 'Write here' } });
		const field = messageField('Msg');
		expect(field.getAttribute('aria-placeholder')).toBe('Write here');
		expect(field.querySelector('[data-placeholder="Write here"]')).toBeTruthy();
		await rerender({ placeholder: 'Message to resume' });
		expect(field.getAttribute('aria-placeholder')).toBe('Message to resume');
		expect(field.querySelector('[data-placeholder="Message to resume"]')).toBeTruthy();
		await typeMarkdown(field, 'x');
		expect(field.querySelector('[data-placeholder]')).toBeNull();
	});

	it('injects no <style> element: the CSP allows no inline styles (style-src self)', () => {
		mount();
		expect(document.querySelectorAll('style[data-tiptap-style], style[data-tiptap-style-gapcursor]').length).toBe(0);
		expect(readFileSync('src/lib/components/sessions/MessageEditor.svelte', 'utf8')).toMatch(/injectCSS:\s*false/);
	});
});

describe('MessageEditor value (markdown out, the page writes in)', () => {
	it('puts what is typed into the bound value as markdown, and counts it as typing', async () => {
		const { field } = mount();
		expect(out()).toBe('');
		await typeMarkdown(field, 'hello **world**');
		expect(out()).toBe('hello **world**');
		expect(typedCount()).toBe(1);
	});

	it('an empty field sends the empty string, not an empty paragraph', async () => {
		const { field } = mount({ initial: 'x' });
		await typeMarkdown(field, '');
		expect(out()).toBe('');
	});

	it('does not leave the writer\'s blank lines after a last list, quote, rule or fence', async () => {
		const { field } = mount();
		for (const md of ['- a\n- b', '1. a\n2. b', '> q', '---', '```\ncode\n```']) {
			await typeMarkdown(field, md);
			expect(out(), md).toBe(md);
		}
	});

	it('a value the page writes replaces the document and is not counted as typing', async () => {
		const { field, harness } = mount({ initial: 'old' });
		harness.write('**new** text');
		await tick();
		expect(field.querySelector('strong')?.textContent).toBe('new');
		expect(markdownOf(field)).toBe('**new** text');
		expect(typedCount()).toBe(0);
		harness.write('');
		await tick();
		expect(field.textContent).toBe('');
		expect(typedCount()).toBe(0);
	});

	it('a value the page writes is kept as written, shown as plain text when the editor would spell it differently', async () => {
		const { field, harness } = mount();
		harness.write('* a\n* b');
		await tick();
		await new Promise((r) => setTimeout(r, 20));
		expect(field.querySelectorAll('li').length).toBe(0);
		expect(field.textContent).toBe('* a\n* b');
		expect(out()).toBe('* a\n* b');
		expect(typedCount()).toBe(0);
	});

	it('a value the page writes leaves the caret at its end, as the textarea did after a pick, and is not typing', async () => {
		const { field, harness } = mount({ initial: 'old' });
		const ed = editorOf(field);
		ed.commands.setTextSelection(1);
		harness.write('**new** text');
		await tick();
		expect(typedCount()).toBe(0);
		expect(ed.state.selection.from).toBe(9);
		expect(ed.state.selection.empty).toBe(true);
	});

	it('does not rewrite the document for its own echo, so the caret stays where it was', async () => {
		const { field } = mount();
		const ed = editorOf(field);
		await typeMarkdown(field, 'one two three');
		ed.commands.setTextSelection(4);
		const before = ed.state.doc;
		// A keystroke in the middle: the bound value changes, comes back as the `value` prop, and must not reset the selection.
		ed.commands.insertContentAt(4, 'X');
		await tick();
		expect(ed.state.doc).not.toBe(before);
		expect(ed.state.selection.from).toBe(5);
		expect(out()).toBe('oneX two three');
	});

	it('a change to the document that leaves its markdown as it was is not typing', async () => {
		const { field } = mount({ initial: 'abc' });
		const ed = editorOf(field);
		// An empty paragraph after the last block is the editor's own, and the markdown does not show it.
		ed.commands.insertContentAt(ed.state.doc.content.size, { type: 'paragraph' });
		await tick();
		expect(ed.state.doc.childCount).toBe(2);
		expect(typedCount()).toBe(0);
		expect(out()).toBe('abc');
	});

	it('undo undoes a keystroke', async () => {
		const { field } = mount({ initial: 'abc' });
		const ed = editorOf(field);
		ed.commands.focus('end');
		ed.commands.insertContent('def');
		await tick();
		expect(out()).toBe('abcdef');
		expect(ed.commands.undo()).toBe(true);
		await tick();
		expect(out()).toBe('abc');
	});
});

describe('MessageEditor keys', () => {
	it('hands every keydown to the page first, and a key the page handled is left alone', async () => {
		const onkeydown = vi.fn((e: KeyboardEvent) => e.key === 'Enter' && e.preventDefault());
		const { field } = mount({ initial: 'one', onkeydown });
		editorOf(field).commands.focus('end');
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect(onkeydown).toHaveBeenCalledTimes(1);
		expect(field.querySelectorAll('p').length).toBe(1);
		expect(out()).toBe('one');
	});

	it('an Enter the page leaves alone splits the block (a phone Enter is a newline)', async () => {
		const { field } = mount({ initial: 'one', onkeydown: () => {} });
		editorOf(field).commands.focus('end');
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect(field.querySelectorAll('p').length).toBe(2);
	});

	describe('Shift+Enter is a newline character, as the textarea wrote it (IMM-2951)', () => {
		// Type `text` where the caret is, a character at a time (so input rules fire as they do for a person).
		async function shiftEnter(field: HTMLElement) {
			await fireEvent.keyDown(field, { key: 'Enter', shiftKey: true });
		}

		it('mid-paragraph and at the end: one \\n in the text, no <br>, no new block, and a restore brings the same text back', async () => {
			const { field, harness } = mount({ onkeydown: () => {} });
			await typeKeys(field, 'ab cd');
			editorOf(field).commands.setTextSelection(4);
			await shiftEnter(field);
			expect(out()).toBe('ab \ncd');
			expect(field.querySelectorAll('p').length).toBe(1);
			expect(field.querySelectorAll('br:not(.ProseMirror-trailingBreak)').length).toBe(0);
			editorOf(field).commands.focus('end');
			await shiftEnter(field);
			await typeKeys(field, 'ef');
			expect(out()).toBe('ab \ncd\nef');
			const sent = out()!;
			harness.write('');
			await tick();
			harness.write(sent);
			await tick();
			expect(out()).toBe(sent);
			expect(editorOf(field).state.doc.textContent).toBe(sent);
			expect(field.querySelectorAll('p').length).toBe(1);
		});

		it('in a list item it stays in the item: no new item, and the sent list reads back as shown', async () => {
			const { field, harness } = mount({ onkeydown: () => {} });
			await typeMarkdown(field, '- one\n- two');
			editorOf(field).commands.setTextSelection(4);
			await shiftEnter(field);
			expect(field.querySelectorAll('li').length).toBe(2);
			const sent = out()!;
			expect(sent.split('\n')[0]).toBe('- o');
			expect(sent).toContain('ne');
			expect(sent.split('\n').length).toBe(3);
			const shown = editorOf(field).state.doc.textContent;
			harness.write('');
			await tick();
			harness.write(sent);
			await tick();
			expect(out()).toBe(sent);
			expect(editorOf(field).state.doc.textContent).toBe(shown);
		});

		it('in a code block it is a newline in the block, as before', async () => {
			const { field, harness } = mount({ onkeydown: () => {} });
			await typeMarkdown(field, '```\nx\n```');
			editorOf(field).commands.setTextSelection(2);
			await shiftEnter(field);
			expect(field.querySelector('pre')?.textContent).toBe('x\n');
			expect(field.querySelectorAll('pre br:not(.ProseMirror-trailingBreak)').length).toBe(0);
			const sent = out()!;
			expect(sent).toBe('```\nx\n\n```');
			harness.write('');
			await tick();
			harness.write(sent);
			await tick();
			expect(field.querySelector('pre')?.textContent).toBe('x\n');
		});

		it('is left alone while an IME composes: it neither adds a newline nor is taken twice', async () => {
			const { field } = mount({ onkeydown: () => {} });
			await typeKeys(field, 'ab');
			// Control: the same key, not composing, is a newline (so the cases below are not passing for want of a handler).
			await fireEvent.keyDown(field, { key: 'Enter', shiftKey: true });
			expect(out()).toBe('ab\n');
			await typeMarkdown(field, 'ab');
			editorOf(field).commands.focus('end');
			await fireEvent.keyDown(field, { key: 'Enter', shiftKey: true, isComposing: true });
			expect(out()).toBe('ab');
			await fireEvent.keyDown(field, { key: 'Enter', shiftKey: true, keyCode: 229 });
			expect(out()).toBe('ab');
		});

		it('inside bold the newline stays inside it and sends as markdown that reads back', async () => {
			const { field, harness } = mount({ onkeydown: () => {} });
			await typeMarkdown(field, 'a **bold** z');
			editorOf(field).commands.setTextSelection(5);
			await shiftEnter(field);
			const sent = out()!;
			const shown = editorOf(field).state.doc.textContent;
			harness.write('');
			await tick();
			harness.write(sent);
			await tick();
			expect(editorOf(field).state.doc.textContent.replace(/\n/g, ' ')).toBe(shown.replace(/\n/g, ' '));
			expect(out()).toBe(sent);
		});
	});

	it('a paste the page took (a file) is not also pasted as text', async () => {
		const onpaste = vi.fn((e: ClipboardEvent) => e.preventDefault());
		const { field } = mount({ onpaste });
		const ev = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { items: [], getData: () => 'text' } });
		field.dispatchEvent(ev);
		expect(onpaste).toHaveBeenCalledTimes(1);
		expect(ev.defaultPrevented).toBe(true);
		const plain = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { items: [], getData: () => '' } });
		onpaste.mockImplementation(() => {});
		field.dispatchEvent(plain);
		expect(plain.defaultPrevented).toBe(false);
	});
});


/**
 * What survives a trip through the editor, measured (IMM-2950). The owner asked the PR to list the markdown that does not
 * round-trip exactly; this is that list, pinned, so a change in the library or the writer shows up here and not in a message.
 * `typeMarkdown` stands for typing: it makes the document the markdown describes, and `out()` is what would be sent.
 */
describe('MessageEditor markdown round trip', () => {
	const EXACT: Record<string, string> = {
		plain: 'hello world',
		'bold, italic, strike, code': '**b** and *i* and ~~s~~ and `c`',
		headings: '# One\n\n## Two\n\nbody',
		'nested bullet list': '- a\n- b\n  - c\n- d',
		'numbered list': '1. a\n2. b',
		'list starting at 3': '3. a\n4. b',
		'bullets in a numbered list': '1. a\n   - b\n2. c',
		quote: '> q\n> r',
		'fenced code with a language and a blank line': '```ts\nconst a = 1;\n\nb\n```',
		'titled link': '[t](https://x.y "title")',
		'single newline': 'line one\nline two',
		'hard break': 'line one  \nline two',
		'extra blank lines': 'a\n\n\n\nb',
		rule: '---',
		'identifier with underscores': 'use snake_case_name here',
		'ampersand, angle brackets and quotes': 'a & b < c > d "q"',
		'a spaced star': '1 * 2 * 3',
		'an @mention': 'hi @Ada Lovelace ',
		'code span holding markers': 'run `a_b*c` now',
		'a bare URL stays text': 'see https://x.y/a_b now',
		'an autolink in angle brackets stays as written': '<https://x.y>',
		'a star between letters': 'a*b',
		'a backslash before a letter': 'C:\\tmp',
		'inline HTML tags are text': '<b>x</b> and <path>',
		'brackets': 'a [x] b'
	};
	for (const [name, md] of Object.entries(EXACT)) {
		it(`keeps ${name} exactly`, async () => {
			const { field } = mount();
			await typeMarkdown(field, md);
			expect(out()).toBe(md);
		});
	}

	// Each of these comes back different, and equivalent: the spelling of the same document.
	const RESPELLED: Record<string, [string, string]> = {
		'underscore emphasis becomes stars': ['__b__ and _i_', '**b** and *i*'],
		'star bullets become dashes': ['* a\n* b', '- a\n- b'],
		'tilde fences become backtick fences': ['~~~\nx\n~~~', '```\nx\n```'],
		'a hard rule of stars becomes dashes': ['***', '---'],
		'an indented code block becomes a fenced one': ['    code block', '```\ncode block\n```'],
		'a reference link is inlined and its definition dropped': ['[a][1]\n\n[1]: https://x.y', '[a](https://x.y)'],
		'a quote in a quote gets a quoted blank line': ['> a\n>> b', '> a\n>\n> > b']
	};
	for (const [name, [md, back]] of Object.entries(RESPELLED)) {
		it(`changes the spelling, not the meaning: ${name}`, async () => {
			const { field } = mount();
			await typeMarkdown(field, md);
			expect(out()).toBe(back);
		});
	}

	it('escapes only what would change the document: a star beside spaces, a typed tag and brackets beside bold text, a backslash only before punctuation', async () => {
		const { field } = mount();
		await typeMarkdown(field, '**b** and \\* and 2 * 3');
		// A star with a space after it cannot open emphasis, so it needs no backslash.
		expect(out()).toBe('**b** and * and 2 * 3');
		await typeMarkdown(field, '**b** <path> a_b [x] \\\\ end');
		// The text holds one backslash, then a space: nothing for it to swallow, so it is written as it is.
		expect(out()).toBe('**b** <path> a_b [x] \\ end');
		// One before punctuation would swallow the mark, so it is doubled.
		await typeMarkdown(field, '**b** \\\\! \\\\* done');
		expect(out()).toBe('**b** \\\\! \\\\* done');
	});
});

describe('what is typed is what is sent (B3)', () => {
	const TYPED = 'Vec<String> at C:\\tmp & a_b [x] 2 * 3 <path> see https://ex.com/a_b ok';

	it('sends the typed text byte for byte, and shows it as typed', async () => {
		const { field } = mount();
		const ed = editorOf(field);
		ed.commands.focus('end');
		ed.commands.insertContent(TYPED);
		await tick();
		expect(out()).toBe(TYPED);
		expect(field.textContent).toBe(TYPED);
		expect(field.querySelector('a')).toBeNull();
	});

	it('reads back the same after a failed send puts it back, and after a reload', async () => {
		const { field, harness } = mount({ initial: TYPED });
		expect(field.textContent).toBe(TYPED);
		expect(field.querySelector('a')).toBeNull();
		expect(out()).toBe(TYPED);
		harness.write('');
		await tick();
		harness.write(TYPED);
		await tick();
		expect(field.textContent).toBe(TYPED);
		expect(out()).toBe(TYPED);
		expect(typedCount()).toBe(0);
	});

	it('sends typed text as it stands even when a backslash comes before punctuation', async () => {
		const { field } = mount();
		const ed = editorOf(field);
		ed.commands.focus('end');
		ed.commands.insertContent('C:\\! and \\* here');
		await tick();
		expect(out()).toBe('C:\\! and \\* here');
	});

	it('sends marked-up text with a typed <path>, an underscore word and brackets as written', async () => {
		const { field } = mount();
		await typeMarkdown(field, '**Vec<String>** at C:\\tmp & a_b [x] 2 * 3 <path>');
		expect(out()).toBe('**Vec<String>** at C:\\tmp & a_b [x] 2 * 3 <path>');
		expect(field.textContent).toBe('Vec<String> at C:\\tmp & a_b [x] 2 * 3 <path>');
	});

	it('escapes a marker the document would otherwise read as formatting, and says what it shows', async () => {
		const { field } = mount();
		const ed = editorOf(field);
		ed.commands.setContent({ type: 'doc', content: [{ type: 'paragraph', content: [{ type: 'text', text: 'bold', marks: [{ type: 'bold' }] }, { type: 'text', text: ' then *not italic* and `x`' }] }] }, { emitUpdate: true });
		await tick();
		expect(out()).toBe('**bold** then \\*not italic\\* and \\`x\\`');
		expect(ed.getText()).toBe('bold then *not italic* and `x`');
	});
});

describe('a value the editor would lose text from is shown as it is (B4)', () => {
	const DRAFTS: Record<string, string> = {
		table: '| a | b |\n|---|---|\n| 1 | 2 |',
		'HTML block': '<div>\n\nhello\n</div>',
		'a typed <path> and Vec<String>': 'open <path> then Vec<String> here',
		'indented code': '    code line one\n    code line two',
		image: 'see ![alt](https://x.y/a.png) here'
	};
	for (const [name, draft] of Object.entries(DRAFTS)) {
		it(`after a reload, a draft holding ${name} shows every word and sends it unchanged`, () => {
			const { field } = mount({ initial: draft });
			const shown = field.textContent!.replace(/[^\p{L}\p{N}]/gu, '');
			expect(shown).toContain(draft.replace(/[^\p{L}\p{N}]/gu, '').replace(/^(.*)$/, (m) => m).slice(0, 3));
			expect(out()).toBe(draft);
			for (const word of draft.match(/[\p{L}\p{N}]{2,}/gu) ?? []) {
				if (['https', 'png', 'div'].includes(word)) continue;
				expect(field.textContent, `${name}: ${word}`).toContain(word);
			}
		});
		it(`after a failed send, a restored draft holding ${name} is the same`, async () => {
			const { field, harness } = mount({ initial: 'first' });
			harness.write(draft);
			await tick();
			expect(out()).toBe(draft);
			for (const word of draft.match(/[\p{L}\p{N}]{2,}/gu) ?? []) {
				if (['https', 'png', 'div'].includes(word)) continue;
				expect(field.textContent, `${name}: ${word}`).toContain(word);
			}
			expect(typedCount()).toBe(0);
		});
	}

	it('shows a table as its text, one paragraph, pipes and all', () => {
		const { field } = mount({ initial: DRAFTS.table });
		expect(field.querySelectorAll('p').length).toBe(1);
		expect(field.textContent).toBe(DRAFTS.table);
		expect(field.querySelector('table')).toBeNull();
	});

	it('shows a draft that writes back identically as formatting, and a respelled one (a * bullet) as text', () => {
		const { field } = mount({ initial: '- a\n- b\n\n**x**' });
		expect(field.querySelectorAll('li').length).toBe(2);
		expect(field.querySelector('strong')?.textContent).toBe('x');
		expect(out()).toBe('- a\n- b\n\n**x**');
		cleanup();
		const m = mount({ initial: '* a\n* b\n\n**x**' });
		expect(m.field.querySelectorAll('li').length).toBe(0);
		expect(m.field.textContent).toBe('* a\n* b\n\n**x**');
		expect(out()).toBe('* a\n* b\n\n**x**');
	});

	it('what the person then types is added to the text that is shown', async () => {
		const { field } = mount({ initial: DRAFTS.table });
		const ed = editorOf(field);
		ed.commands.focus('end');
		ed.commands.insertContent(' more');
		await tick();
		expect(out()).toBe(DRAFTS.table + ' more');
	});
});

describe('paste', () => {
	function pasteInto(field: HTMLElement, text: string, html = '') {
		const ev = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), {
			clipboardData: { items: [], types: html ? ['text/plain', 'text/html'] : ['text/plain'], getData: (t: string) => (t === 'text/html' ? html : t === 'text/plain' ? text : '') }
		});
		editorOf(field).commands.focus('end');
		field.dispatchEvent(ev);
		return ev;
	}

	it('keeps a stack trace line for line, with its indentation, no blank lines and no link on a.py', async () => {
		const { field } = mount();
		const log = 'Traceback:\n  File "a.py", line 1\n    x = 1\nValueError: bad';
		pasteInto(field, log);
		await tick();
		expect(out()).toBe(log);
		expect(field.querySelectorAll('p').length).toBe(1);
		expect(field.querySelector('a')).toBeNull();
	});

	it('keeps a pasted log whose first line is indented, which markdown would turn into code or dedent', async () => {
		const { field } = mount();
		const log = '    at foo (a.js:1:2)\n    at bar (b.js:3:4)\n  caused by: x';
		pasteInto(field, log);
		await tick();
		expect(out()).toBe(log);
		expect(field.querySelector('pre')).toBeNull();
		expect(field.querySelectorAll('p').length).toBe(1);
	});

	it('turns a pasted fence into a code block, and sends it as the fence', async () => {
		const { field } = mount();
		const fence = '```js\nconst a = 1;\nif (a) {\n  go();\n}\n```';
		pasteInto(field, fence);
		await tick();
		expect(field.querySelector('pre')?.textContent).toBe('const a = 1;\nif (a) {\n  go();\n}');
		expect(out()).toBe(fence);
	});

	it('turns pasted markdown into formatting: a list, a heading, bold', async () => {
		const { field } = mount();
		pasteInto(field, '- one\n- two\n  - nested');
		await tick();
		expect(field.querySelectorAll('li').length).toBe(3);
		expect(out()).toBe('- one\n- two\n  - nested');
		cleanup();
		const m = mount();
		pasteInto(m.field, '# Title\n\nsome **bold** text');
		await tick();
		expect(m.field.querySelector('h1')?.textContent).toBe('Title');
		expect(m.field.querySelector('strong')?.textContent).toBe('bold');
	});

	it('keeps a pasted markdown table as text rather than dropping it', async () => {
		const { field } = mount();
		const table = '| a | b |\n|---|---|\n| 1 | 2 |';
		pasteInto(field, table);
		await tick();
		expect(out()).toBe(table);
		expect(field.querySelector('table')).toBeNull();
	});

	it('pastes a bare address as text, not a link', async () => {
		const { field } = mount();
		pasteInto(field, 'https://ex.com/a_b');
		await tick();
		expect(out()).toBe('https://ex.com/a_b');
		expect(field.querySelector('a')).toBeNull();
	});

	it('prefers the text flavour when the clipboard HTML is a table or an image', async () => {
		const { field } = mount();
		pasteInto(field, 'name\tqty\napple\t3', '<table><tr><th>name</th><th>qty</th></tr><tr><td>apple</td><td>3</td></tr></table>');
		await tick();
		expect(out()).toBe('name\tqty\napple\t3');
		cleanup();
		const m = mount();
		pasteInto(m.field, 'a photo', '<img src="https://x.y/a.png" alt="a photo">');
		await tick();
		expect(out()).toBe('a photo');
	});

	it('pastes other HTML as formatting, without scripts, handlers or styles', async () => {
		const { field } = mount();
		pasteInto(field, 'hi there', '<p onclick="x()" style="color:red">hi <strong>there</strong><script>x()</script><style>p{color:red}</style></p>');
		await tick();
		expect(field.querySelector('strong')?.textContent).toBe('there');
		expect(field.querySelector('script, style, [onclick], [style]')).toBeNull();
		expect(out()).toBe('hi **there**');
	});

	it('leaves a paste the page took alone', async () => {
		const onpaste = vi.fn((e: ClipboardEvent) => e.preventDefault());
		const { field } = mount({ onpaste });
		pasteInto(field, 'a file name');
		await tick();
		expect(onpaste).toHaveBeenCalledTimes(1);
		expect(out()).toBe('');
	});
});

describe('a paste or a draft is formatting only if it reads back identically (N1, N2)', () => {
	const STRINGS: Record<string, string> = {
		'a grep with escaped dots, parens and a dollar': "grep -E 'foo\\.bar\\(x\\)\\$' file",
		'a UNC path': '\\\\server\\share',
		'backslashes before punctuation': 'C:\\!x and a\\*b and \\_ and \\\\',
		'spaced and flanked stars': '2 * 3 * 4 and a*b*c',
		'an unclosed fence': '```js\nconst a = 1;\nno closing',
		'a mix of prose, heading-looking and list-looking lines': 'Here is the log:\n# not heading?\n**bold** and\n  indented line\n- item\nERROR x',
		'a star bullet list': '* one\n* two',
		'underscore emphasis': 'a __b__ and _c_'
	};
	// These read back identically as formatting (the `*b*` in `a*b*c` is emphasis), so they show as formatting and still send as pasted.
	const FORMATTED = new Set(['spaced and flanked stars']);
	function pasteInto(field: HTMLElement, text: string) {
		const ev = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { items: [], types: ['text/plain'], getData: (t: string) => (t === 'text/plain' ? text : '') } });
		editorOf(field).commands.focus('end');
		field.dispatchEvent(ev);
	}
	for (const [name, text] of Object.entries(STRINGS)) {
		it(`pasting ${name} sends it exactly as pasted`, async () => {
			const { field } = mount();
			pasteInto(field, text);
			await tick();
			expect(out()).toBe(text);
			if (!FORMATTED.has(name)) {
				expect(field.textContent).toBe(text);
				expect(field.querySelectorAll('p').length).toBe(1);
			}
		});
		it(`a draft holding ${name} loads and sends exactly as written`, () => {
			const { field } = mount({ initial: text });
			expect(out()).toBe(text);
			if (!FORMATTED.has(name)) expect(field.textContent).toBe(text);
		});
	}

	it('still turns a paste that writes back identically into formatting: a fence, a list, a heading, bold', async () => {
		for (const [md, sel] of [['```js\nconst a = 1;\n```', 'pre'], ['- one\n- two', 'li'], ['## Title', 'h2'], ['some **bold** text', 'strong']] as const) {
			const { field } = mount();
			pasteInto(field, md);
			await tick();
			expect(field.querySelector(sel), md).not.toBeNull();
			expect(out()).toBe(md);
			cleanup();
		}
	});

	it('does not close a pasted fence that was left open', async () => {
		const { field } = mount();
		pasteInto(field, '```\nopen');
		await tick();
		expect(field.querySelector('pre')).toBeNull();
		expect(out()).toBe('```\nopen');
	});
});

describe('typing emphasis (input rules)', () => {
	it('does not turn `2 * 3 * 4 and a*b*c` into italics', async () => {
		const { field } = mount();
		await typeKeys(field, '2 * 3 * 4 and a*b*c');
		expect(field.querySelector('em')).toBeNull();
		expect(field.textContent).toBe('2 * 3 * 4 and a*b*c');
		expect(out()).toBe('2 * 3 * 4 and a*b*c');
	});
	it('does not turn `2 ** 3 ** 4` into bold', async () => {
		const { field } = mount();
		await typeKeys(field, 'a * b and 2 ** 3 ** 4');
		expect(field.querySelector('em, strong')).toBeNull();
		expect(out()).toBe('a * b and 2 ** 3 ** 4');
	});
	for (const t of ['use __init__ and _private_var here', '_snake_case_name_', 'a _ b _ c', 'call __x__ then _y_']) {
		it(`leaves underscores alone when typed: ${t}`, async () => {
			const { field } = mount();
			await typeKeys(field, t);
			expect(field.querySelector('em, strong')).toBeNull();
			expect(field.textContent).toBe(t);
			expect(out()).toBe(t);
		});
	}
	it('does not make code of a lone backtick in prose', async () => {
		const { field } = mount();
		await typeKeys(field, 'it`s a `tick in prose');
		expect(field.querySelector('code')).toBeNull();
		expect(out()).toBe('it`s a `tick in prose');
	});
	it('still makes code of `x` and `a b` typed after a space, and not of ` a `', async () => {
		const { field } = mount();
		await typeKeys(field, 'run `ls -l` or `x` now');
		expect([...field.querySelectorAll('code')].map((c) => c.textContent)).toEqual(['ls -l', 'x']);
		expect(out()).toBe('run `ls -l` or `x` now');
		cleanup();
		const m = mount();
		await typeKeys(m.field, 'a ` b ` c');
		expect(m.field.querySelector('code')).toBeNull();
		expect(out()).toBe('a ` b ` c');
	});
	it('still turns `*x*` and `**x**` into emphasis as they are typed', async () => {
		const { field } = mount();
		await typeKeys(field, 'an *it* and **b** here');
		expect([...field.querySelectorAll('em')].map((e) => e.textContent)).toEqual(['it']);
		expect([...field.querySelectorAll('strong')].map((e) => e.textContent)).toEqual(['b']);
	});
});

describe('messageEditorCore', () => {
	it('isOwnEcho is true only for the markdown the editor itself produced', () => {
		expect(isOwnEcho('a', 'a')).toBe(true);
		expect(isOwnEcho('a', 'b')).toBe(false);
		expect(isOwnEcho('', 'a')).toBe(false);
	});
	it('sameText ignores only leading and trailing whitespace', () => {
		expect(sameText('  a\n', 'a')).toBe(true);
		expect(sameText('a\\b', 'ab')).toBe(false);
		expect(sameText('a  b', 'a b')).toBe(false);
		expect(sameText('2 * 3', '2  *3*')).toBe(false);
	});
	it('stripStyles removes style attributes and style elements', () => {
		expect(stripStyles('<p style="color:red" class="a">x</p>')).toBe('<p class="a">x</p>');
		expect(stripStyles("<p style='a:b'>x</p><style>p{}</style>")).toBe('<p>x</p>');
		expect(stripStyles('<p>unstyled</p>')).toBe('<p>unstyled</p>');
	});
	it('preferPlainFlavour is for a table or an image with text beside it', () => {
		expect(preferPlainFlavour('<table><tr></tr></table>', 'x')).toBe(true);
		expect(preferPlainFlavour('<p><img src="a"></p>', 'x')).toBe(true);
		expect(preferPlainFlavour('<p>hello</p>', 'x')).toBe(false);
		expect(preferPlainFlavour('<table></table>', '  ')).toBe(false);
	});
});

describe('caret and drop (IMM-2951)', () => {
	type Api = { write: (v: string) => void; replaceBeforeCaret: (n: number, t: string) => boolean };
	const put = (field: HTMLElement, pos: number) => editorOf(field).commands.setTextSelection(pos);

	it('reports the text of the caret line before the caret, only when it changes', async () => {
		const onselection = vi.fn();
		const { field } = mount({ onselection });
		await typeMarkdown(field, 'hello world');
		put(field, 7);
		expect(onselection).toHaveBeenLastCalledWith('hello ');
		const calls = onselection.mock.calls.length;
		put(field, 7);
		expect(onselection.mock.calls.length).toBe(calls);
		put(field, 1);
		expect(onselection).toHaveBeenLastCalledWith('');
	});

	it('reads the line of the caret in a later paragraph, a list item and after a line break, with a break as one newline', async () => {
		const onselection = vi.fn();
		const { field } = mount({ onselection });
		await typeMarkdown(field, 'first\n\nsecond one');
		editorOf(field).commands.focus('end');
		expect(onselection).toHaveBeenLastCalledWith('second one');
		await typeMarkdown(field, '- item two');
		put(field, 7);
		expect(onselection).toHaveBeenLastCalledWith('item');
		editorOf(field).commands.setContent({ type: 'doc', content: [{ type: 'paragraph', content: [{ type: 'text', text: 'ab' }, { type: 'hardBreak' }, { type: 'text', text: 'cd' }] }] });
		editorOf(field).commands.focus('end');
		expect(onselection).toHaveBeenLastCalledWith('ab\ncd');
	});

	it('reports nothing for a range selection, inline code or a code block, where an @ is text', async () => {
		const onselection = vi.fn();
		const { field } = mount({ onselection });
		await typeMarkdown(field, 'hi @a there');
		editorOf(field).commands.setTextSelection({ from: 2, to: 6 });
		expect(onselection).toHaveBeenLastCalledWith('');
		await typeMarkdown(field, 'run `@a` now');
		put(field, 7);
		expect(onselection).toHaveBeenLastCalledWith('');
		await typeMarkdown(field, '```\n@a\n```');
		put(field, 3);
		expect(editorOf(field).state.selection.$from.parent.type.name).toBe('codeBlock');
		expect(onselection).toHaveBeenLastCalledWith('');
	});

	it('reports again after the page writes the field (a cleared draft)', async () => {
		const onselection = vi.fn();
		const { field, harness } = mount({ onselection });
		await typeMarkdown(field, 'typed @x');
		editorOf(field).commands.focus('end');
		expect(onselection).toHaveBeenLastCalledWith('typed @x');
		harness.write('');
		await tick();
		expect(onselection).toHaveBeenLastCalledWith('');
	});

	it('replaces the characters before the caret in the middle of a paragraph as one undoable edit, and keeps the rest', async () => {
		const { field, harness } = mount();
		await typeMarkdown(field, 'say @ad now');
		put(field, 8);
		const api = harness as unknown as Api;
		expect(api.replaceBeforeCaret(3, '@Ada Lovelace ')).toBe(true);
		expect(markdownOf(field)).toBe('say @Ada Lovelace  now');
		expect(editorOf(field).state.selection.from).toBe(5 + '@Ada Lovelace '.length);
		editorOf(field).commands.undo();
		expect(markdownOf(field)).toBe('say @ad now');
	});

	it('refuses a replace that reaches before the line or with a range selected, and changes nothing', async () => {
		const { field, harness } = mount();
		const api = harness as unknown as Api;
		await typeMarkdown(field, 'one\n\ntwo');
		editorOf(field).commands.focus('end');
		expect(api.replaceBeforeCaret(4, 'x')).toBe(false);
		expect(api.replaceBeforeCaret(-1, 'x')).toBe(false);
		editorOf(field).commands.setTextSelection({ from: 1, to: 3 });
		expect(api.replaceBeforeCaret(0, 'x')).toBe(false);
		expect(markdownOf(field)).toBe('one\n\ntwo');
	});

	function drop(field: HTMLElement, types: string[]) {
		const ev = Object.assign(new Event('drop', { bubbles: true, cancelable: true }), { dataTransfer: { types, files: [], items: [], getData: () => '' } });
		const handled = (editorOf(field).view.props.handleDOMEvents as { drop: (v: unknown, e: Event) => boolean }).drop(editorOf(field).view, ev);
		return { ev, handled };
	}

	it('takes a file drop for the page: prevented so the browser does not open the file, and not read as text by the editor', () => {
		const { field } = mount();
		const { ev, handled } = drop(field, ['Files', 'text/plain', 'text/uri-list']);
		expect(handled).toBe(true);
		expect(ev.defaultPrevented).toBe(true);
	});

	it('leaves a text drop to the editor', () => {
		const { field } = mount();
		const { ev, handled } = drop(field, ['text/plain']);
		expect(handled).toBe(false);
		expect(ev.defaultPrevented).toBe(false);
	});
});
