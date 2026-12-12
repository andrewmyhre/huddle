import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import Outcomes from './Outcomes.svelte';
import source from './Outcomes.svelte?raw';
import type { Outcome, OutputFieldDraft, SubFieldDraft } from './flow';

// IMM-3245: the Yes/no and List of objects types, a list of objects' fields, and field descriptions, in the outputs.

/** IMM-3274: a draft's type as the tests write it: `list` is a list of text and `object_list` a list of objects. */
const typed = (type: OutputFieldDraft['type'] | 'list' | 'object_list'): Pick<OutputFieldDraft, 'type' | 'list'> => (type === 'list' ? { type: 'text', list: true } : type === 'object_list' ? { type: 'object', list: true } : { type });
const field = (id: string, label: string, type: OutputFieldDraft['type'] | 'list' | 'object_list' = 'text', extra: Partial<OutputFieldDraft> = {}): OutputFieldDraft => ({ id, label, ...typed(type), ...extra });
const sub = (id: string, label: string, type: SubFieldDraft['type'] = 'text', extra: Partial<SubFieldDraft> = {}): SubFieldDraft => ({ id, label, type, ...extra });
const implicit = (...fields: OutputFieldDraft[]): Outcome[] => [{ id: 'o0', label: null, fields }];
const fieldsOf = (o: Outcome[]) => o[0].fields;

/** Renders the outcomes with a parent that keeps what they change, as the graph does. */
function live(outcomes: Outcome[], extra: { readonly?: boolean } = {}) {
	const onchange = vi.fn();
	const view = render(Outcomes, { stepTitle: 'Review', outcomes, onchange, ...extra });
	onchange.mockImplementation((next: Outcome[]) => view.rerender({ stepTitle: 'Review', outcomes: next, onchange, ...extra }));
	return onchange;
}
const last = (onchange: ReturnType<typeof vi.fn>) => onchange.mock.lastCall![0] as Outcome[];

describe('Yes/no and List of objects (IMM-3245)', () => {
	afterEach(cleanup);

	it('offers every type in the field toolbar, each with its glyph', async () => {
		const onchange = live(implicit(field('a', 'Done')));
		const tools = screen.getByRole('toolbar', { name: 'Field Done' });
		expect([...tools.querySelectorAll('button[aria-pressed]')].map((b) => b.getAttribute('aria-label'))).toEqual(['Text field', 'Number field', 'Yes/no field', 'Object field', 'Make Done a list']);
		await fireEvent.click(screen.getByRole('button', { name: 'Yes/no field' }));
		expect(fieldsOf(last(onchange))).toEqual([field('a', 'Done', 'yes_no')]);
		const row = screen.getByTestId('output-field');
		expect(row.dataset.type).toBe('yes_no');
		expect(row.querySelector('.mark')!.textContent).toBe('y/n');
		await fireEvent.click(screen.getByRole('button', { name: 'Object field' }));
		expect(fieldsOf(last(onchange))).toEqual([field('a', 'Done', 'object')]);
		expect(screen.getByTestId('output-field').querySelector('.mark')!.textContent).toBe('{ }');
		// IMM-3274: any type is a list or not: the toggle keeps the type and shows its glyph in brackets.
		await fireEvent.click(screen.getByRole('button', { name: 'Make Done a list' }));
		expect(fieldsOf(last(onchange))).toEqual([field('a', 'Done', 'object_list')]);
		expect(screen.getByTestId('output-field').querySelector('.mark')!.textContent).toBe('[{ }]');
		expect(screen.getByRole('button', { name: 'Make Done a list' }).getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(screen.getByRole('button', { name: 'Text field' }));
		expect(screen.getByTestId('output-field').querySelector('.mark')!.textContent).toBe('[Aa]');
		await fireEvent.click(screen.getByRole('button', { name: 'Number field' }));
		expect(screen.getByTestId('output-field').querySelector('.mark')!.textContent).toBe('[#]');
		await fireEvent.click(screen.getByRole('button', { name: 'Yes/no field' }));
		expect(screen.getByTestId('output-field').querySelector('.mark')!.textContent).toBe('[y/n]');
		await fireEvent.click(screen.getByRole('button', { name: 'Make Done a list' }));
		expect(fieldsOf(last(onchange))).toEqual([field('a', 'Done', 'yes_no')]);
	});

	it('a list of objects shows "N fields", expanding them in place; made one, it opens with none, saying why', async () => {
		live(implicit(field('a', 'Issues', 'object_list', { fields: [sub('s1', 'Id', 'number'), sub('s2', 'Title'), sub('s3', 'Urgent', 'yes_no')] })));
		const toggle = screen.getByRole('button', { name: 'Fields of each Issues item: 3 fields' });
		expect(toggle.textContent).toBe('3 fields');
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		expect(screen.queryByTestId('sub-fields')).toBeNull();
		await fireEvent.click(toggle);
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		const subs = within(screen.getByRole('group', { name: 'Fields of each Issues item' }));
		expect(subs.getAllByTestId('sub-field').map((n) => n.dataset.type)).toEqual(['number', 'text', 'yes_no']);
		expect(['Id', 'Title', 'Urgent'].map((n) => (subs.getByRole('combobox', { name: `Type of ${n}` }) as HTMLSelectElement).value)).toEqual(['number', 'text', 'yes_no']);
		// Only text, number and yes/no (each may be a list): no object inside one.
		expect([...(subs.getByRole('combobox', { name: 'Type of Id' }) as HTMLSelectElement).options].map((o) => o.value)).toEqual(['text', 'number', 'yes_no']);
		await fireEvent.click(toggle);
		expect(screen.queryByTestId('sub-fields')).toBeNull();
		cleanup();

		live(implicit(field('a', 'Issues')));
		await fireEvent.click(screen.getByRole('button', { name: 'Object field' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Make Issues a list' }));
		expect(screen.getByRole('button', { name: /Fields of each Issues item/ }).textContent).toBe('no fields');
		expect(screen.getByTestId('sub-fields').textContent).toContain('An object needs at least one field.');
	});

	it('adds, renames, retypes and removes a field of the objects, each one change; a new one left unnamed is dropped', async () => {
		const onchange = live(implicit(field('a', 'Issues', 'object_list', { fields: [sub('s1', 'Id', 'number')] })));
		await fireEvent.click(screen.getByRole('button', { name: /Fields of each Issues item/ }));
		// Add: a blank add, then the name, as one undo entry (IMM-3201).
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to each Issues item' }));
		expect(onchange.mock.lastCall![1]).toBe('add');
		let input = await screen.findByRole('textbox', { name: 'Name of a field of each Issues item' });
		expect(document.activeElement).toBe(input);
		await fireEvent.input(input, { target: { value: ' Title ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		const added = fieldsOf(last(onchange))[0].fields!;
		expect(added.map((x) => [x.label, x.type])).toEqual([
			['Id', 'number'],
			['Title', 'text']
		]);
		expect(onchange.mock.lastCall![1]).toBeUndefined();
		// A name another field of the object has is refused in place.
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field of each Issues item: Title' }));
		input = screen.getByRole('textbox', { name: 'Name of a field of each Issues item' });
		await fireEvent.input(input, { target: { value: 'id' } });
		const calls = onchange.mock.calls.length;
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(input.getAttribute('aria-invalid')).toBe('true');
		expect(onchange.mock.calls.length).toBe(calls);
		// Rename.
		await fireEvent.input(input, { target: { value: 'Summary' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(fieldsOf(last(onchange))[0].fields!.map((x) => x.label)).toEqual(['Id', 'Summary']);
		// Retype.
		await fireEvent.change(screen.getByRole('combobox', { name: 'Type of Summary' }), { target: { value: 'yes_no' } });
		expect(fieldsOf(last(onchange))[0].fields!.map((x) => x.type)).toEqual(['number', 'yes_no']);
		// IMM-3274: and a field of the objects may be a list of its type.
		await fireEvent.click(screen.getByRole('checkbox', { name: 'List: Summary' }));
		expect(fieldsOf(last(onchange))[0].fields!.map((x) => [x.type, x.list])).toEqual([['number', undefined], ['yes_no', true]]);
		expect(screen.getAllByTestId('sub-field').map((n) => n.dataset.list)).toEqual(['false', 'true']);
		// Remove.
		await fireEvent.click(screen.getByRole('button', { name: 'Remove Id from each Issues item' }));
		expect(fieldsOf(last(onchange))[0].fields!.map((x) => x.label)).toEqual(['Summary']);
		// A new one left unnamed is dropped, and that is no change.
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to each Issues item' }));
		input = await screen.findByRole('textbox', { name: 'Name of a field of each Issues item' });
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(onchange.mock.lastCall![1]).toBe('drop');
		expect(fieldsOf(last(onchange))[0].fields!.map((x) => x.label)).toEqual(['Summary']);
	});

	it('refuses a 21st field of the objects, in the server’s words', async () => {
		const twenty = Array.from({ length: 20 }, (_, i) => sub(`s${i}`, `F${i}`));
		const onchange = live(implicit(field('a', 'Issues', 'object_list', { fields: twenty })));
		await fireEvent.click(screen.getByRole('button', { name: 'Fields of each Issues item: 20 fields' }));
		const add = screen.getByRole('button', { name: 'Add a field to each Issues item' });
		expect(add.getAttribute('aria-disabled')).toBe('true');
		await fireEvent.click(add);
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('alert').textContent).toBe('An object has at most 20 fields.');
	});

	it('keeps the objects’ fields through a change of type and back', async () => {
		const onchange = live(implicit(field('a', 'Issues', 'object_list', { fields: [sub('s1', 'Id')] })));
		await fireEvent.click(screen.getByRole('button', { name: 'Text field' }));
		expect(fieldsOf(last(onchange))[0]).toMatchObject({ type: 'text', list: true, fields: [sub('s1', 'Id')] });
		expect(screen.queryByRole('button', { name: /Fields of each Issues item/ })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Object field' }));
		expect(fieldsOf(last(onchange))[0]).toMatchObject({ type: 'object', list: true, fields: [sub('s1', 'Id')] });
	});

	it('offers For each on a list of objects of the implicit outcome', () => {
		render(Outcomes, { stepTitle: 'Find', outcomes: implicit(field('a', 'Issues', 'object_list', { fields: [sub('s1', 'Id')] })), onchange: vi.fn(), onforeach: vi.fn() });
		expect(screen.getByRole('button', { name: 'For each item of Issues' })).toBeTruthy();
	});

	it('shows the objects’ fields read-only, with no controls', async () => {
		live(implicit(field('a', 'Issues', 'object_list', { description: 'Every open one', fields: [sub('s1', 'Id', 'number', { description: 'Its number' })] })), { readonly: true });
		expect(screen.getByTestId('field-more').textContent).toContain('Every open one');
		await fireEvent.click(screen.getByRole('button', { name: 'Fields of each Issues item: 1 field' }));
		const subs = screen.getByTestId('sub-fields');
		expect(subs.textContent).toContain('Id');
		expect(subs.textContent).toContain('Its number');
		expect((within(subs).getByRole('combobox', { name: 'Type of Id' }) as HTMLSelectElement).disabled).toBe(true);
		expect(within(subs).queryByRole('button', { name: /Remove|Add|Edit|Describe/ })).toBeNull();
	});

	it('gives every new control a 44px touch target and uses no literal colours', () => {
		// IMM-3244: and the names and conditions pressed to edit them.
		for (const sel of ['.subs-toggle', '.sub-type', '.sub-tool', '.sub-add', '.description.editable', '.sub-name.editable', '.name.editable', '.condition.editable'])
			expect(source).toMatch(new RegExp(`@media \\(pointer: coarse\\) \\{[^@]*${sel.replace(/\./g, '\\.')}[^@]*min-height: var\\(--touch, 44px\\)`));
		expect(source).toMatch(/@media \(pointer: coarse\) \{[^@]*\.tool \{\s*min-width: var\(--touch, 44px\);\s*min-height: var\(--touch, 44px\);/);
		const style = source.slice(source.indexOf('<style>'));
		expect(style).not.toMatch(/#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(/);
		expect(style).not.toMatch(/:\s*[^;]*\b(Canvas|gray|grey)\b/);
	});
});

describe('field descriptions (IMM-3245)', () => {
	afterEach(cleanup);

	it('adds a description from the toolbar, edits it on a press, and clears it; Escape cancels', async () => {
		const onchange = live(implicit(field('a', 'Risk')));
		expect(screen.queryByTestId('field-more')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Describe Risk' }));
		let box = screen.getByRole('textbox', { name: 'Description of Risk' });
		expect(document.activeElement).toBe(box);
		await fireEvent.input(box, { target: { value: 'How risky it is\nfrom 1 to 5  ' } });
		// IMM-3275: Shift+Enter adds a line; Enter saves.
		await fireEvent.keyDown(box, { key: 'Enter', shiftKey: true });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(fieldsOf(last(onchange))).toEqual([field('a', 'Risk', 'text', { description: 'How risky it is\nfrom 1 to 5' })]);
		expect(screen.queryByRole('button', { name: 'Describe Risk' })).toBeNull();
		// A press on it edits it; Escape keeps it.
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of Risk' }));
		box = screen.getByRole('textbox', { name: 'Description of Risk' });
		await fireEvent.input(box, { target: { value: 'Something else' } });
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(fieldsOf(last(onchange))[0].description).toBe('How risky it is\nfrom 1 to 5');
		// Emptied and left, it is cleared ('' so the saved one is not kept).
		await fireEvent.click(screen.getByRole('button', { name: 'Edit description of Risk' }));
		box = screen.getByRole('textbox', { name: 'Description of Risk' });
		expect((box as HTMLTextAreaElement).maxLength).toBe(500);
		await fireEvent.input(box, { target: { value: '' } });
		await fireEvent.blur(box);
		expect(fieldsOf(last(onchange))[0].description).toBe('');
		expect(screen.getByRole('button', { name: 'Describe Risk' })).toBeTruthy();
	});

	it('describes a field of the objects in place', async () => {
		const onchange = live(implicit(field('a', 'Issues', 'object_list', { fields: [sub('s1', 'Id', 'number')] })));
		await fireEvent.click(screen.getByRole('button', { name: /Fields of each Issues item/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Describe Id' }));
		const box = screen.getByRole('textbox', { name: 'Description of Id' });
		await fireEvent.input(box, { target: { value: 'The issue number' } });
		await fireEvent.blur(box);
		expect(fieldsOf(last(onchange))[0].fields).toEqual([sub('s1', 'Id', 'number', { description: 'The issue number' })]);
		expect(screen.getByRole('button', { name: 'Edit description of Id' }).textContent).toBe('The issue number');
	});
});
