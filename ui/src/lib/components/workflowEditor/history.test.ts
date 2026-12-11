import { describe, it, expect } from 'vitest';
import { emptyHistory, HISTORY_LIMIT, historyKey, isTextField, namingRegistry, pushHistory, redoHistory, sameValue, shortcutTitle, undoHistory, type History } from './history';
import { renameInFlow } from './inputs';
import type { Flow } from './flow';

// IMM-3201: the editor's undo and redo history, its shortcuts and its tooltips.

describe('history (IMM-3201)', () => {
	it('pushes the state before each change; undo goes back, redo forward', () => {
		let h: History<number> = emptyHistory();
		h = pushHistory(h, 0);
		h = pushHistory(h, 1);
		// Now 2.
		const u1 = undoHistory(h, 2)!;
		expect(u1.state).toBe(1);
		const u2 = undoHistory(u1.history, u1.state)!;
		expect(u2.state).toBe(0);
		expect(undoHistory(u2.history, u2.state)).toBeNull();
		const r1 = redoHistory(u2.history, u2.state)!;
		expect(r1.state).toBe(1);
		const r2 = redoHistory(r1.history, r1.state)!;
		expect(r2.state).toBe(2);
		expect(redoHistory(r2.history, r2.state)).toBeNull();
		expect(r2.history).toEqual({ past: [0, 1], future: [] });
	});

	it('nothing to undo or redo when empty', () => {
		expect(undoHistory(emptyHistory(), 0)).toBeNull();
		expect(redoHistory(emptyHistory(), 0)).toBeNull();
	});

	it('a new change clears redo', () => {
		let h: History<number> = pushHistory(pushHistory(emptyHistory(), 0), 1);
		const u = undoHistory(h, 2)!;
		expect(u.history.future).toEqual([2]);
		h = pushHistory(u.history, u.state);
		expect(h.future).toEqual([]);
		expect(redoHistory(h, 5)).toBeNull();
	});

	it('keeps the last 100 changes', () => {
		let h: History<number> = emptyHistory();
		for (let i = 0; i < 150; i++) h = pushHistory(h, i);
		expect(HISTORY_LIMIT).toBe(100);
		expect(h.past).toHaveLength(100);
		expect(h.past[0]).toBe(50);
		let now = 150;
		let n = 0;
		for (let u = undoHistory(h, now); u; u = undoHistory(h, now)) {
			h = u.history;
			now = u.state;
			n++;
		}
		expect(n).toBe(100);
		expect(now).toBe(50);
	});

	it('undo of a rename brings back both the inputs and the prompts', () => {
		type S = { flow: Flow; inputs: string[] };
		const before: S = { flow: { rows: [{ id: 'row-1', steps: [{ id: 'step-1', title: 'Plan', prompt: 'Fix {{issue}}', outcomes: [] }] }] }, inputs: ['issue'] };
		const after: S = { flow: renameInFlow(before.flow, 'issue', 'ticket'), inputs: ['ticket'] };
		expect(after.flow.rows[0].steps[0].prompt).toBe('Fix {{ticket}}');
		const h = pushHistory(emptyHistory<S>(), before);
		const u = undoHistory(h, after)!;
		expect(u.state.inputs).toEqual(['issue']);
		expect(u.state.flow.rows[0].steps[0].prompt).toBe('Fix {{issue}}');
		const r = redoHistory(u.history, u.state)!;
		expect(r.state.inputs).toEqual(['ticket']);
		expect(r.state.flow.rows[0].steps[0].prompt).toBe('Fix {{ticket}}');
	});
});

describe('historyKey (IMM-3201)', () => {
	const key = (key: string, mods: Partial<Record<'ctrlKey' | 'metaKey' | 'shiftKey' | 'altKey', boolean>> = {}, target: EventTarget | null = document.body) =>
		historyKey({ key, ctrlKey: false, metaKey: false, shiftKey: false, altKey: false, target, ...mods });

	it('Ctrl or Cmd+Z undoes; Ctrl or Cmd+Shift+Z and Ctrl+Y redo', () => {
		expect(key('z', { ctrlKey: true })).toBe('undo');
		expect(key('z', { metaKey: true })).toBe('undo');
		expect(key('Z', { ctrlKey: true, shiftKey: true })).toBe('redo');
		expect(key('z', { metaKey: true, shiftKey: true })).toBe('redo');
		expect(key('y', { ctrlKey: true })).toBe('redo');
	});

	it('nothing else is a history key', () => {
		expect(key('z')).toBeNull();
		expect(key('z', { ctrlKey: true, altKey: true })).toBeNull();
		expect(key('y', { metaKey: true })).toBeNull();
		expect(key('y', { ctrlKey: true, shiftKey: true })).toBeNull();
		expect(key('x', { ctrlKey: true })).toBeNull();
	});

	it('in a text field it is the browser’s own undo', () => {
		const input = document.createElement('input');
		const area = document.createElement('textarea');
		const editable = document.createElement('div');
		editable.setAttribute('contenteditable', 'true');
		const inner = document.createElement('span');
		editable.append(inner);
		const box = document.createElement('input');
		box.type = 'checkbox';
		for (const t of [input, area, editable, inner]) {
			expect(isTextField(t)).toBe(true);
			expect(key('z', { ctrlKey: true }, t)).toBeNull();
		}
		expect(isTextField(box)).toBe(false);
		expect(key('z', { ctrlKey: true }, box)).toBe('undo');
		expect(key('z', { ctrlKey: true }, document.createElement('button'))).toBe('undo');
	});

	it('in a select, or while an input method composes, it is none (IMM-3201 review)', () => {
		expect(key('z', { ctrlKey: true }, document.createElement('select'))).toBeNull();
		expect(historyKey({ key: 'z', ctrlKey: true, metaKey: false, shiftKey: false, altKey: false, target: document.body, isComposing: true })).toBeNull();
		expect(historyKey({ key: 'z', ctrlKey: true, metaKey: false, shiftKey: false, altKey: false, target: document.body, isComposing: false })).toBe('undo');
	});
});

describe('sameValue (IMM-3201)', () => {
	it('compares plain values deeply, whatever the key order, a key set to undefined as missing', () => {
		expect(sameValue({ rows: [{ id: 'a', steps: [1, 2] }] }, { rows: [{ steps: [1, 2], id: 'a' }] })).toBe(true);
		expect(sameValue({ a: 1, b: undefined }, { a: 1 })).toBe(true);
		expect(sameValue({ a: [1, 2] }, { a: [2, 1] })).toBe(false);
		expect(sameValue({ a: null }, { a: {} })).toBe(false);
		expect(sameValue([], {})).toBe(false);
		expect(sameValue({ a: 'x' }, { a: 'y' })).toBe(false);
	});
});

describe('shortcutTitle (IMM-3201)', () => {
	it('names the shortcut as the platform writes it', () => {
		expect(shortcutTitle('undo', false)).toBe('Undo (Ctrl+Z)');
		expect(shortcutTitle('redo', false)).toBe('Redo (Ctrl+Y)');
		expect(shortcutTitle('undo', true)).toBe('Undo (⌘Z)');
		expect(shortcutTitle('redo', true)).toBe('Redo (⇧⌘Z)');
	});
});

describe('namingRegistry (IMM-3201)', () => {
	it('finishes nothing with nothing held', () => {
		expect(() => namingRegistry().finish()).not.toThrow();
	});

	it('finishes what is held, each time it is asked, until it is let go', () => {
		const naming = namingRegistry();
		let finished = 0;
		const release = naming.hold(() => finished++);
		naming.finish();
		naming.finish();
		expect(finished).toBe(2);
		release();
		naming.finish();
		expect(finished).toBe(2);
	});

	it('holding again replaces the earlier one, whose late release does not let go of the new', () => {
		const naming = namingRegistry();
		const calls: string[] = [];
		const first = naming.hold(() => calls.push('first'));
		naming.hold(() => calls.push('second'));
		first();
		naming.finish();
		expect(calls).toEqual(['second']);
	});
});
