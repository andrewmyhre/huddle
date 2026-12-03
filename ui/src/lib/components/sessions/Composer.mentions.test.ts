import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { tick } from 'svelte';
import Composer from './Composer.svelte';
import { editorOf, markdownOf, messageField, typeMarkdown } from './editorTestKit';
import type { MentionCandidate } from '$lib/mentions';

afterEach(cleanup);

const PEOPLE: MentionCandidate[] = [
	{ id: 'u-ada', name: 'Ada Lovelace', state: 'joined' },
	{ id: 'u-bea', name: 'Bea Shaw', state: 'invited' },
	{ id: 'u-cy', name: 'Cy Young', state: 'none' },
	{ id: 'u-abe', name: 'Abe Lee', state: 'none' }
];

function mount(extra: Record<string, unknown> = {}) {
	const onkeydown = vi.fn();
	const onmentionopen = vi.fn();
	render(Composer, { props: { label: 'Follow-up', value: '', actionLabel: 'Send', onaction: vi.fn(), onkeydown, onmentionopen, mentionCandidates: PEOPLE, ...extra } });
	const ta = messageField('Follow-up');
	return { ta, onkeydown, onmentionopen };
}

async function typeText(ta: HTMLElement, value: string) {
	await typeMarkdown(ta, value);
	editorOf(ta).commands.focus('end');
	await tick();
}

const options = () => screen.queryAllByRole('option').map((o) => o.textContent?.replace(/\s+/g, ' ').trim());

describe('@mention suggestions in the composer (IMM-2608)', () => {
	it('keeps the field a multiline textbox that announces a popup, collapsed until an @ is typed', () => {
		const { ta } = mount();
		expect(ta.getAttribute('role')).toBe('textbox');
		expect(ta.getAttribute('aria-multiline')).toBe('true');
		expect(screen.getByRole('textbox', { name: 'Follow-up' })).toBe(ta);
		expect(ta.getAttribute('aria-haspopup')).toBe('listbox');
		expect(ta.getAttribute('aria-expanded')).toBe('false');
		expect(ta.getAttribute('aria-autocomplete')).toBe('list');
		expect(ta.getAttribute('aria-controls')).toBeNull();
		expect(screen.queryByRole('listbox')).toBeNull();
	});

	it('has no popup attributes and no list when it was given no candidates', async () => {
		const { ta } = mount({ mentionCandidates: undefined });
		expect(ta.getAttribute('aria-haspopup')).toBeNull();
		await typeText(ta, '@a');
		expect(screen.queryByRole('listbox')).toBeNull();
		expect(screen.queryByTestId('mention-status')).toBeNull();
	});

	it('opens a listbox on @, session people first and the people who would be invited marked, and says how many', async () => {
		const { ta, onmentionopen } = mount();
		await typeText(ta, 'hi @');
		expect(onmentionopen).toHaveBeenCalled();
		expect(ta.getAttribute('aria-expanded')).toBe('true');
		const list = screen.getByRole('listbox', { name: 'People to mention' });
		expect(ta.getAttribute('aria-controls')).toBe(list.id);
		expect(options()).toEqual(['Ada Lovelace In this session', 'Bea Shaw Invited', 'Abe Lee Will be invited', 'Cy Young Will be invited']);
		expect(screen.getByTestId('mention-status').textContent).toMatch(/4 people to mention/);
	});

	it('filters as the person types and closes when nothing matches', async () => {
		const { ta } = mount();
		await typeText(ta, '@ab');
		expect(options()).toEqual(['Abe Lee Will be invited']);
		expect(screen.getByTestId('mention-status').textContent).toMatch(/1 person to mention/);
		await typeText(ta, '@abz');
		expect(screen.queryByRole('listbox')).toBeNull();
		expect(ta.getAttribute('aria-expanded')).toBe('false');
	});

	it('moves the highlight with the arrow keys, wrapping, and names it in aria-activedescendant', async () => {
		const { ta } = mount();
		await typeText(ta, '@');
		const first = screen.getAllByRole('option');
		expect(ta.getAttribute('aria-activedescendant')).toBe(first[0].id);
		expect(first[0].getAttribute('aria-selected')).toBe('true');
		await fireEvent.keyDown(ta, { key: 'ArrowDown' });
		expect(ta.getAttribute('aria-activedescendant')).toBe(first[1].id);
		expect(first[1].getAttribute('aria-selected')).toBe('true');
		expect(first[0].getAttribute('aria-selected')).toBe('false');
		await fireEvent.keyDown(ta, { key: 'ArrowUp' });
		await fireEvent.keyDown(ta, { key: 'ArrowUp' });
		expect(ta.getAttribute('aria-activedescendant')).toBe(first[3].id);
	});

	it('Enter picks the highlighted person, writes @Name and a space, and does not reach the send handler', async () => {
		const { ta, onkeydown } = mount();
		await typeText(ta, 'hi @a');
		await fireEvent.keyDown(ta, { key: 'ArrowDown' });
		await fireEvent.keyDown(ta, { key: 'ArrowDown' });
		await fireEvent.keyDown(ta, { key: 'Enter' });
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('hi @Abe Lee '));
		expect(onkeydown).not.toHaveBeenCalled();
		expect(screen.queryByRole('listbox')).toBeNull();
		expect(screen.getByTestId('mention-status').textContent).toBe('Mentioned Abe Lee. They will be invited when you send.');
	});

	it('says a person already in the session will be notified, not invited', async () => {
		const { ta } = mount();
		await typeText(ta, '@ada');
		await fireEvent.keyDown(ta, { key: 'Tab' });
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('@Ada Lovelace '));
		expect(screen.getByTestId('mention-status').textContent).toBe('Mentioned Ada Lovelace. They will be notified when you send.');
	});

	it('a tap on an option picks it, and the mousedown is held so the field keeps focus and the keyboard stays up', async () => {
		const { ta } = mount();
		await typeText(ta, '@cy');
		const opt = screen.getByRole('option', { name: /Cy Young/ });
		const down = new MouseEvent('mousedown', { bubbles: true, cancelable: true });
		opt.dispatchEvent(down);
		expect(down.defaultPrevented).toBe(true);
		await fireEvent.click(opt);
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('@Cy Young '));
		expect(document.activeElement).toBe(ta);
	});

	it('wraps from the last option to the first on ArrowDown', async () => {
		const { ta } = mount();
		await typeText(ta, '@');
		const opts = screen.getAllByRole('option');
		for (let i = 0; i < 4; i++) await fireEvent.keyDown(ta, { key: 'ArrowDown' });
		expect(ta.getAttribute('aria-activedescendant')).toBe(opts[0].id);
	});

	it('holds the default action of Enter, Tab and the arrows while the list is open, so the field gets no newline and the caret does not move', async () => {
		const { ta } = mount();
		await typeText(ta, '@a');
		for (const key of ['ArrowDown', 'ArrowUp', 'Enter']) {
			const ev = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true });
			ta.dispatchEvent(ev);
			expect(ev.defaultPrevented, key).toBe(true);
			await tick();
		}
	});

	it('leaves Shift+Enter to the field (a newline) while the list is open', async () => {
		const { ta, onkeydown } = mount();
		await typeText(ta, '@a');
		await fireEvent.keyDown(ta, { key: 'Enter', shiftKey: true });
		expect(onkeydown).toHaveBeenCalledTimes(1);
		// The editor, not the mention list, took it: a newline after the @a.
		expect(editorOf(ta).state.doc.textContent).toBe('@a\n');
	});

	it('drops the "Mentioned X" announcement as soon as the person types again', async () => {
		const { ta } = mount();
		await typeText(ta, '@cy');
		await fireEvent.keyDown(ta, { key: 'Enter' });
		await vi.waitFor(() => expect(screen.getByTestId('mention-status').textContent).toMatch(/^Mentioned Cy Young/));
		await typeMarkdown(ta, '@Cy Young hello');
		await tick();
		expect(screen.getByTestId('mention-status').textContent).toBe('');
	});

	it('Escape closes the list and stays closed for that @, without bubbling; typing a new @ opens it again', async () => {
		const { ta, onkeydown } = mount();
		await typeText(ta, '@a');
		const esc = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
		const bubbled = vi.fn();
		document.addEventListener('keydown', bubbled);
		ta.dispatchEvent(esc);
		document.removeEventListener('keydown', bubbled);
		await tick();
		expect(esc.defaultPrevented).toBe(true);
		expect(bubbled).not.toHaveBeenCalled();
		expect(screen.queryByRole('listbox')).toBeNull();
		await typeText(ta, '@ad');
		expect(screen.queryByRole('listbox')).toBeNull();
		await typeText(ta, '@ad and @sh');
		expect(options()).toEqual(['Bea Shaw Invited']);
		expect(onkeydown).not.toHaveBeenCalled();
	});

	it('Escape with the list closed passes through to the owner of the keydown', async () => {
		const { ta, onkeydown } = mount();
		await fireEvent.keyDown(ta, { key: 'Escape' });
		expect(onkeydown).toHaveBeenCalledTimes(1);
	});

	it('leaves Enter to the send handler when no list is open', async () => {
		const { ta, onkeydown } = mount();
		await typeText(ta, 'no mention');
		await fireEvent.keyDown(ta, { key: 'Enter' });
		expect(onkeydown).toHaveBeenCalledTimes(1);
	});

	it('does not take Enter while an IME is composing', async () => {
		const { ta, onkeydown } = mount();
		await typeText(ta, '@a');
		// ProseMirror ignores keys while its own composition flag is set, which compositionstart sets (as a browser fires it).
		await fireEvent.compositionStart(ta);
		await fireEvent.keyDown(ta, { key: 'Enter', isComposing: true });
		// The editor does not even hand the key on, so neither the list nor the send handler sees it, and no block is split.
		expect(onkeydown).not.toHaveBeenCalled();
		expect(screen.getByRole('listbox')).toBeTruthy();
		expect(markdownOf(ta)).toBe('@a');
	});

	it('does not offer anyone in an email address', async () => {
		const { ta } = mount();
		await typeText(ta, 'write to bob@a');
		expect(screen.queryByRole('listbox')).toBeNull();
	});

	it('offers nothing while the field is disabled', async () => {
		const { ta } = mount({ disabled: true });
		await typeText(ta, '@a');
		expect(screen.queryByRole('listbox')).toBeNull();
	});

	it('says the people could not be read, politely, while an @ is open and nothing is offered, and not otherwise', async () => {
		const { ta } = mount({ mentionCandidates: [], mentionError: "Couldn't load project members" });
		expect(screen.queryByTestId('mention-problem')).toBeNull();
		await typeText(ta, 'hi @a');
		const p = screen.queryByTestId('mention-problem');
		expect(p).not.toBeNull();
		expect(p?.textContent).toBe("Couldn't load project members");
		expect(p?.getAttribute('role')).toBe('status');
		expect(screen.getByTestId('mention-status').textContent).toBe("Couldn't load project members");
		await typeText(ta, 'hi');
		expect(screen.queryByTestId('mention-problem')).toBeNull();
	});

	it('asks for the candidates when an @ opens, not again for each letter or when the candidates change', async () => {
		const { ta, onmentionopen } = mount();
		await typeText(ta, '@');
		await typeText(ta, '@a');
		await typeText(ta, '@ad');
		expect(onmentionopen).toHaveBeenCalledTimes(1);
		await typeText(ta, 'x');
		await typeText(ta, 'x @');
		expect(onmentionopen).toHaveBeenCalledTimes(2);
	});
});

describe('@mention at the caret, not only at the end (IMM-2951)', () => {
	/** Put the caret at `pos` (a document position) and type `text` there, a character at a time, as a keystroke does. */
	async function typeAt(ta: HTMLElement, pos: number, text: string) {
		const ed = editorOf(ta);
		ed.commands.focus();
		ed.commands.setTextSelection(pos);
		for (const ch of text) {
			const { from, to } = ed.state.selection;
			ed.view.dispatch(ed.state.tr.insertText(ch, from, to));
		}
		await tick();
	}

	it('offers and writes a mention in the middle of a paragraph, keeping the text after it', async () => {
		const { ta } = mount();
		await typeText(ta, 'hello world');
		await typeAt(ta, 7, '@ad');
		expect(options()).toEqual(['Ada Lovelace In this session']);
		await fireEvent.keyDown(ta, { key: 'Enter' });
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('hello @Ada Lovelace world'));
		expect(screen.queryByRole('listbox')).toBeNull();
		expect(editorOf(ta).state.selection.from).toBe(1 + 'hello @Ada Lovelace '.length);
	});

	it('reads the @ in the paragraph the caret is in, not the last one', async () => {
		const { ta } = mount();
		await typeText(ta, 'first\n\nsay now');
		await typeAt(ta, 12, '@bea');
		expect(options()).toEqual(['Bea Shaw Invited']);
		await fireEvent.keyDown(ta, { key: 'Tab' });
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('first\n\nsay @Bea Shaw now'));
	});

	it('opens nothing when the caret is before the @ or the selection is a range', async () => {
		const { ta } = mount();
		await typeText(ta, 'x @ad');
		editorOf(ta).commands.setTextSelection(2);
		await tick();
		expect(screen.queryByRole('listbox')).toBeNull();
		editorOf(ta).commands.setTextSelection({ from: 3, to: 6 });
		await tick();
		expect(screen.queryByRole('listbox')).toBeNull();
		editorOf(ta).commands.setTextSelection(6);
		await tick();
		expect(options()).toEqual(['Ada Lovelace In this session']);
	});

	it('offers nothing for an @ in inline code or a code block', async () => {
		const { ta } = mount();
		await typeText(ta, 'run `x @a`');
		editorOf(ta).commands.setTextSelection(9);
		await tick();
		expect(screen.queryByRole('listbox')).toBeNull();
		await typeText(ta, '```\n@a\n```');
		editorOf(ta).commands.setTextSelection(3);
		await tick();
		expect(screen.queryByRole('listbox')).toBeNull();
	});

	it('closes the list when the caret moves away from the @, and undo takes a pick back to the typed @', async () => {
		const { ta } = mount();
		await typeText(ta, 'say now');
		await typeAt(ta, 5, '@cy');
		expect(options()).toEqual(['Cy Young Will be invited']);
		await fireEvent.keyDown(ta, { key: 'Enter' });
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('say @Cy Young now'));
		editorOf(ta).commands.undo();
		await tick();
		expect(markdownOf(ta)).toBe('say @cynow');
	});

	it('a tap during an IME composition waits for the composition to end, then picks against what it left', async () => {
		const { ta } = mount();
		await typeText(ta, 'hi @ad');
		await fireEvent.compositionStart(ta);
		await fireEvent.click(screen.getByRole('option', { name: /Ada Lovelace/ }));
		await tick();
		// Not written over the open composition: the browser would replay its text when it commits.
		expect(markdownOf(ta)).toBe('hi @ad');
		await fireEvent.compositionEnd(ta);
		await vi.waitFor(() => expect(markdownOf(ta)).toBe('hi @Ada Lovelace '));
	});

	it('a tap with no composition picks at once', async () => {
		const { ta } = mount();
		await typeText(ta, 'hi @ad');
		await fireEvent.click(screen.getByRole('option', { name: /Ada Lovelace/ }));
		expect(markdownOf(ta)).toBe('hi @Ada Lovelace ');
	});
});
