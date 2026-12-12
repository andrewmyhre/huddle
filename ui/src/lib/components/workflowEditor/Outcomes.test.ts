import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import Outcomes from './Outcomes.svelte';
import StepCard from './StepCard.svelte';
import source from './Outcomes.svelte?raw';
import type { Outcome, OutputFieldDraft, StepNode } from './flow';

/** IMM-3274: a draft's type as the tests write it: `list` is a list of text and `object_list` a list of objects. */
const typed = (type: OutputFieldDraft['type'] | 'list' | 'object_list'): Pick<OutputFieldDraft, 'type' | 'list'> => (type === 'list' ? { type: 'text', list: true } : type === 'object_list' ? { type: 'object', list: true } : { type });
const field = (id: string, label = '', type: OutputFieldDraft['type'] | 'list' | 'object_list' = 'text'): OutputFieldDraft => ({ id, label, ...typed(type) });
const implicit = (...fields: OutputFieldDraft[]): Outcome[] => [{ id: 'o0', label: null, fields }];
/** A field row as read: its name, a dot and its type mark (its toolbar left out). */
const rowText = (n: HTMLElement) => [...n.children].filter((c) => c.getAttribute('role') !== 'toolbar').map((c) => c.textContent?.trim()).join(' ');
const named = (id: string, label: string, ...fields: OutputFieldDraft[]): Outcome => ({ id, label, fields });

/** Renders the outcomes with a parent that keeps what they change, as the graph does. */
function live(outcomes: Outcome[], extra: { onforeach?: (id: string) => void } = {}) {
	const onchange = vi.fn();
	const view = render(Outcomes, { stepTitle: 'Review', outcomes, onchange, ...extra });
	onchange.mockImplementation((next: Outcome[]) => view.rerender({ stepTitle: 'Review', outcomes: next, onchange, ...extra }));
	return onchange;
}

describe('fields of the implicit outcome (IMM-3184, IMM-3196)', () => {
	afterEach(cleanup);

	it('shows its fields with their type marks and no outcome header, and renames one in place like a title', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Triage', outcomes: implicit(field('a', 'Blue'), field('b', 'Issues', 'list')), onchange });
		expect(screen.getAllByTestId('output-field').map((n) => n.dataset.type)).toEqual(['text', 'text']);
		expect(screen.getAllByTestId('output-field').map((n) => n.querySelector('.mark')!.textContent)).toEqual(['Aa', '[Aa]']);
		expect(screen.getAllByTestId('output-field').map(rowText)).toEqual(['Blue · Aa', 'Issues · [Aa]']);
		expect(screen.queryByRole('button', { name: /^Edit output/ })).toBeNull();
		expect(screen.getByRole('group', { name: 'Fields of Triage' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Blue, Text' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: ' Red ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Red'), field('b', 'Issues', 'list')));
	});

	it('sets a type from the field toolbar and removes a field; the last one going leaves no outputs', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Triage', outcomes: implicit(field('a', 'Count')), onchange });
		expect(source).toMatch(/\.field:hover \.tools,\s*\.field:focus-within \.tools \{[^}]*opacity: 1;/);
		const tools = screen.getByRole('toolbar', { name: 'Field Count' });
		expect(tools.querySelector('[aria-pressed="true"]')?.textContent).toBe('Text');
		await fireEvent.click(screen.getByRole('button', { name: 'Number field' }));
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Count', 'number')));
		await fireEvent.click(screen.getByRole('button', { name: 'Remove field Count' }));
		expect(onchange).toHaveBeenLastCalledWith([]);
	});

	it('adds a field from the + field ghost and starts naming it; a field left unnamed is dropped', async () => {
		const onchange = live(implicit(field('a', 'Blue')));
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to Review' }));
		expect((onchange.mock.lastCall![0] as Outcome[])[0].fields).toHaveLength(2);
		// IMM-3201: the blank add is marked, so the page keeps it and its name as one undo entry.
		expect(onchange.mock.lastCall![1]).toBe('add');
		const input = await screen.findByRole('textbox', { name: 'Field name' });
		expect(document.activeElement).toBe(input);
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Blue')), 'drop');
	});

	it("keeps a tapped field's toolbar open (no hover on touch) until a press lands outside the outputs", async () => {
		render(Outcomes, { stepTitle: 'Find', outcomes: implicit(field('a', 'Issues', 'list')), onchange: vi.fn(), onforeach: vi.fn() });
		const row = screen.getByTestId('output-field');
		expect(row.classList.contains('selected')).toBe(false);
		await fireEvent.pointerDown(row);
		expect(row.classList.contains('selected')).toBe(true);
		expect(source).toMatch(/\.field\.selected \.tools,\s*\.field:hover \.tools,\s*\.field:focus-within \.tools \{[^}]*opacity: 1;/);
		await fireEvent.pointerDown(screen.getByRole('button', { name: 'Make Issues a list' }));
		expect(row.classList.contains('selected')).toBe(true);
		await fireEvent.pointerDown(document.body);
		expect(row.classList.contains('selected')).toBe(false);
	});

	it('keeps focus on a press of a toolbar button or a ghost, so a blur does not shift the layout under it', async () => {
		render(Outcomes, { stepTitle: 'Find', outcomes: implicit(field('a', 'Issues', 'list')), onchange: vi.fn(), onforeach: vi.fn() });
		for (const name of ['Text field', 'For each item of Issues', 'Remove field Issues', 'Add a field to Find', 'Add an output to Find']) {
			const press = new PointerEvent('pointerdown', { bubbles: true, cancelable: true });
			screen.getByRole('button', { name }).dispatchEvent(press);
			expect(press.defaultPrevented, name).toBe(true);
		}
	});

	it('offers For each on a list field only', async () => {
		const onforeach = vi.fn();
		render(Outcomes, { stepTitle: 'Find', outcomes: implicit(field('a', 'Issues', 'list'), field('b', 'Count', 'number')), onchange: vi.fn(), onforeach });
		expect(screen.queryByRole('button', { name: 'For each item of Count' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'For each item of Issues' }));
		expect(onforeach).toHaveBeenCalledWith('a');
	});

	it('keeps a named field when its name is emptied', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Triage', outcomes: implicit(field('a', 'Blue')), onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Blue, Text' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: '  ' } });
		await fireEvent.blur(input);
		expect(onchange).not.toHaveBeenCalled();
	});

	it('shows names only when read-only: no toolbars, no ghosts', () => {
		render(Outcomes, { stepTitle: 'Triage', outcomes: [named('o1', 'Approved', field('a', 'Summary'))], onchange: vi.fn(), readonly: true });
		// IMM-3250: only the output's node, focusable to say where it goes, and with no menu.
		expect(screen.queryAllByRole('button').map((b) => [b.getAttribute('aria-label'), b.getAttribute('aria-disabled')])).toEqual([['Output Approved', 'true']]);
		expect(screen.queryByRole('toolbar')).toBeNull();
		expect(screen.getByRole('group', { name: 'Output Approved' }).textContent).toContain('Summary');
	});
});

describe('outcomes (IMM-3196)', () => {
	afterEach(cleanup);

	it('shows each named output with its own fields beneath it, then its node', () => {
		render(Outcomes, {
			stepTitle: 'Review',
			outcomes: [named('o1', 'Approved', field('s', 'Summary')), named('o2', 'Needs changes', field('c', 'Comments', 'list'), field('r', 'Risk', 'number'))],
			onchange: vi.fn()
		});
		const groups = screen.getAllByTestId('outcome');
		expect(groups.map((g) => g.getAttribute('aria-label'))).toEqual(['Output Approved', 'Output Needs changes']);
		// IMM-3250: each ends in its node, after its fields.
		const node = within(groups[0]).getByRole('button', { name: 'Output Approved' });
		expect(within(groups[0]).getByTestId('output-field').compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(within(groups[0]).getAllByTestId('output-field').map(rowText)).toEqual(['Summary · Aa']);
		expect(within(groups[1]).getAllByTestId('output-field').map(rowText)).toEqual(['Comments · [Aa]', 'Risk · #']);
		// Each field keeps its own toolbar.
		expect(within(groups[1]).getAllByRole('toolbar').map((t) => t.getAttribute('aria-label'))).toEqual(['Field Comments', 'Field Risk']);
	});

	it('adding a second outcome names the implicit one Done, keeping its id and fields, and starts naming the new one', async () => {
		const onchange = live(implicit(field('a', 'Summary')));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Review' }));
		const [done, added] = onchange.mock.lastCall![0] as Outcome[];
		expect(done).toEqual({ id: 'o0', label: 'Done', fields: [field('a', 'Summary')] });
		expect(added).toEqual(expect.objectContaining({ label: '', fields: [] }));
		const input = await screen.findByRole('textbox', { name: 'Output name' });
		expect(document.activeElement).toBe(input);
		await fireEvent.input(input, { target: { value: 'Needs changes' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect((onchange.mock.lastCall![0] as Outcome[]).map((o) => o.label)).toEqual(['Done', 'Needs changes']);
		expect(screen.getByRole('button', { name: 'Edit output: Done' })).toBeTruthy();
	});

	it('drops a new outcome left unnamed, and a lone Done is implicit again', async () => {
		const onchange = live(implicit(field('a', 'Summary')));
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Review' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Output name' }), { key: 'Escape' });
		expect(onchange).toHaveBeenLastCalledWith(implicit(field('a', 'Summary')), 'drop');
		expect(screen.queryByRole('button', { name: /^Edit output/ })).toBeNull();
	});

	it('renames an outcome in place; Escape cancels, and emptying a named one keeps its name', async () => {
		const onchange = live([named('o1', 'Approved'), named('o2', 'Rejected')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output: Approved' }));
		let input = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'Nope' } });
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output: Approved' }));
		input = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: ' ' } });
		await fireEvent.blur(input);
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output: Approved' }));
		input = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'Accepted ' } });
		await fireEvent.blur(input);
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Accepted'), named('o2', 'Rejected')]);
	});

	it('adds a field to one outcome from its + field ghost', async () => {
		const onchange = live([named('o1', 'Approved'), named('o2', 'Rejected', field('c', 'Comments'))]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to output Approved' }));
		const input = await screen.findByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: 'Summary' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		const [a, b] = onchange.mock.lastCall![0] as Outcome[];
		expect(a.fields.map((f) => f.label)).toEqual(['Summary']);
		expect(b.fields).toEqual([field('c', 'Comments')]);
	});

	it('removes an outcome with its fields; back to a lone Done, the step is implicit again', async () => {
		const onchange = live([named('o1', 'Done', field('s', 'Summary')), named('o2', 'Rejected', field('c', 'Comments')), named('o3', 'Later')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove output Later' }));
		expect((onchange.mock.lastCall![0] as Outcome[]).map((o) => o.id)).toEqual(['o1', 'o2']);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove output Rejected' }));
		expect(onchange).toHaveBeenLastCalledWith([{ id: 'o1', label: null, fields: [field('s', 'Summary')] }]);
	});

	it('keeps a lone outcome with another name named', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Review', outcomes: [named('o1', 'Approved'), named('o2', 'Rejected')], onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Remove output Rejected' }));
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Approved')]);
	});

	it('removing the last field of a named outcome keeps the outcome', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Review', outcomes: [named('o1', 'Approved', field('s', 'Summary')), named('o2', 'Rejected')], onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Remove field Summary' }));
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Approved'), named('o2', 'Rejected')]);
	});

	it('offers For each on no list field of a named outcome (IMM-3191: missing when another is chosen)', () => {
		render(Outcomes, { stepTitle: 'Find', outcomes: [named('o1', 'Found', field('i', 'Issues', 'list')), named('o2', 'None')], onchange: vi.fn(), onforeach: vi.fn() });
		expect(screen.getByRole('button', { name: /Edit field: Issues/ })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'For each item of Issues' })).toBeNull();
	});

	it("keeps a tapped outcome's remove control shown until a press lands outside", async () => {
		render(Outcomes, { stepTitle: 'Review', outcomes: [named('o1', 'Approved'), named('o2', 'Rejected')], onchange: vi.fn() });
		const head = screen.getByRole('button', { name: 'Edit output: Approved' }).parentElement!;
		await fireEvent.pointerDown(head);
		expect(head.classList.contains('selected')).toBe(true);
		expect(source).toMatch(/\.head\.selected \.head-tools,\s*\.head:hover \.head-tools,\s*\.head:focus-within \.head-tools \{[^}]*opacity: 1;/);
		await fireEvent.pointerDown(document.body);
		expect(head.classList.contains('selected')).toBe(false);
	});

	it('shows its ghosts with the step\'s hover controls and on a tap', () => {
		expect(source).toMatch(/:global\(\.step:hover\) \.ghost,\s*:global\(\.step:focus-within\) \.ghost,\s*:global\(\.step\.active\) \.ghost \{[^}]*opacity: 1;/);
	});
});

describe('a step gets outputs (IMM-3184, IMM-3196)', () => {
	afterEach(cleanup);
	const step: StepNode = { id: 's1', title: 'Triage', prompt: '', outcomes: [] };

	it('has none by default, and the + Field ghost under the card adds the implicit outcome\'s first field, named straight away', async () => {
		const onchange = vi.fn();
		const { rerender } = render(StepCard, { step, onchange, ondelete: vi.fn() });
		expect(screen.queryByTestId('outcomes')).toBeNull();
		const ghost = screen.getByRole('button', { name: 'Add a field to Triage' });
		expect(ghost.textContent).toBe('+ Field');
		await fireEvent.click(ghost);
		const outcomes = onchange.mock.lastCall![0].outcomes as Outcome[];
		expect(outcomes).toEqual([{ id: expect.any(String), label: null, fields: [expect.objectContaining({ label: '', type: 'text' })] }]);
		await rerender({ step: { ...step, outcomes }, onchange, ondelete: vi.fn() });
		expect(document.activeElement).toBe(await screen.findByRole('textbox', { name: 'Field name' }));
		expect(screen.getByTestId('step-card').classList.contains('joined')).toBe(true);
	});

	it('adds a field or an outcome from the more menu, and the menu removes them all', async () => {
		const onchange = vi.fn();
		const { rerender } = render(StepCard, { step: { ...step, outcomes: implicit(field('a', 'Blue')) }, onchange, ondelete: vi.fn() });
		const more = () => fireEvent.click(screen.getByRole('button', { name: 'More actions for Triage' }));
		await more();
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Add a field' }));
		expect((onchange.mock.lastCall![0].outcomes as Outcome[])[0].fields.length).toBe(2);
		await more();
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Add an output' }));
		const two = onchange.mock.lastCall![0].outcomes as Outcome[];
		expect(two.map((o) => o.label)).toEqual(['Done', '']);
		await rerender({ step: { ...step, outcomes: two }, onchange, ondelete: vi.fn() });
		await more();
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Remove all outputs' }));
		expect(onchange).toHaveBeenLastCalledWith({ outcomes: [] });
	});

	it('adds an outcome from the menu of a step with no outputs: just the new one, named straight away (IMM-3196)', async () => {
		const onchange = vi.fn();
		const { rerender } = render(StepCard, { step, onchange, ondelete: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Triage' }));
		expect(screen.queryByRole('menuitem', { name: 'Remove all outputs' })).toBeNull();
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Add an output' }));
		const outcomes = onchange.mock.lastCall![0].outcomes as Outcome[];
		expect(outcomes.map((o) => o.label)).toEqual(['']);
		await rerender({ step: { ...step, outcomes }, onchange, ondelete: vi.fn() });
		expect(document.activeElement).toBe(await screen.findByRole('textbox', { name: 'Output name' }));
	});

	it('keeps a first outcome named Done with no fields, rather than letting it vanish (IMM-3196)', async () => {
		const onchange = live([named('o1', '')]);
		const input = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'Done' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Done')]);
		expect(screen.getByRole('button', { name: 'Edit output: Done' })).toBeTruthy();
	});
});

describe('names are unique within a step (IMM-3196)', () => {
	afterEach(cleanup);

	/** The reason a name was refused: the input's accessible description, not shown. */
	const reason = (input: HTMLElement) => {
		const id = input.getAttribute('aria-describedby');
		return id ? (document.getElementById(id)?.textContent ?? '') : '';
	};

	it('refuses a field name another field of the step has, in any outcome and any case: red, no visible message, and Enter keeps editing', async () => {
		const onchange = live([named('o1', 'Approved', field('a', 'Summary')), named('o2', 'Rejected', field('b', 'Reason'))]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Reason, Text' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: ' summary ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.getByRole('textbox', { name: 'Field name' })).toBe(input);
		expect(input.getAttribute('aria-invalid')).toBe('true');
		expect(reason(input)).toBe('Another field of this step is called that');
		const hidden = document.getElementById(input.getAttribute('aria-describedby')!)!;
		expect(hidden.classList.contains('visually-hidden')).toBe(true);
		expect(hidden.getAttribute('aria-live')).toBe('polite');
		expect(screen.queryByRole('alert')).toBeNull();
		expect(source).toMatch(/\.input\[aria-invalid='true'\] \{[^}]*border-color: var\(--red\);[^}]*color: var\(--red\);/);
		await fireEvent.input(input, { target: { value: 'Why' } });
		expect(input.getAttribute('aria-invalid')).toBe('false');
		expect(reason(input)).toBe('');
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect((onchange.mock.lastCall![0] as Outcome[])[1].fields).toEqual([field('b', 'Why')]);
	});

	it('refuses an outcome name another outcome of the step has, in any case; Escape drops a new one', async () => {
		const onchange = live([named('o1', 'Approved'), named('o2', '')]);
		const input = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'APPROVED' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(input.getAttribute('aria-invalid')).toBe('true');
		expect(reason(input)).toBe('Another output of this step is called that');
		await fireEvent.keyDown(input, { key: 'Escape' });
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Approved')], 'drop');
		expect(screen.queryByRole('textbox')).toBeNull();
	});

	it('leaving a clashing name keeps the old one and closes the input', async () => {
		const onchange = live([named('o1', 'Approved', field('a', 'Summary')), named('o2', 'Rejected', field('b', 'Reason'))]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Reason, Text' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: 'SUMMARY' } });
		await fireEvent.blur(input);
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.queryByRole('textbox')).toBeNull();
		expect(screen.getByRole('button', { name: 'Edit field: Reason, Text' })).toBeTruthy();
	});

	it('leaving a clashing name on a new outcome drops it, as Escape does', async () => {
		const onchange = live([named('o1', 'Approved'), named('o2', '')]);
		const input = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'approved' } });
		await fireEvent.blur(input);
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Approved')], 'drop');
		expect(screen.queryByRole('textbox')).toBeNull();
	});

	it('allows renaming a field or an outcome to its own name in another case', async () => {
		const onchange = live([named('o1', 'Approved', field('a', 'Summary')), named('o2', 'Rejected')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Summary, Text' }));
		let input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: 'SUMMARY' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Approved', field('a', 'SUMMARY')), named('o2', 'Rejected')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit output: Approved' }));
		input = screen.getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'approved' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'approved', field('a', 'SUMMARY')), named('o2', 'Rejected')]);
	});
});

describe('every outcomes change is tidied the same way (IMM-3196)', () => {
	afterEach(cleanup);

	it('a lone outcome named Done is implicit as soon as + field gives it a field', async () => {
		const onchange = live([named('o1', '')]);
		const input = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.input(input, { target: { value: 'Done' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Done')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to output Done' }));
		expect(onchange).toHaveBeenLastCalledWith([{ id: 'o1', label: null, fields: [expect.objectContaining({ label: '' })] }], 'add');
		const name = await screen.findByRole('textbox', { name: 'Field name' });
		await fireEvent.input(name, { target: { value: 'Summary' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([{ id: 'o1', label: null, fields: [expect.objectContaining({ label: 'Summary' })] }]);
		expect(screen.queryByRole('button', { name: /^Edit output/ })).toBeNull();
	});

	it('a field type change on a lone Done with fields makes it implicit', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Review', outcomes: [named('o1', 'Done', field('a', 'Count'))], onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Number field' }));
		expect(onchange).toHaveBeenLastCalledWith([{ id: 'o1', label: null, fields: [field('a', 'Count', 'number')] }]);
	});

	it('a field rename on a lone Done with fields makes it implicit', async () => {
		const onchange = vi.fn();
		render(Outcomes, { stepTitle: 'Review', outcomes: [named('o1', 'Done', field('a', 'Count'))], onchange });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit field: Count, Text' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: 'Total' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([{ id: 'o1', label: null, fields: [field('a', 'Total')] }]);
	});
});

describe('outputs as nodes (IMM-3250)', () => {
	afterEach(cleanup);

	const choices = [
		{ value: 'next', label: 'Next', then: 'next' as const },
		{ value: 'end', label: 'End', then: 'end' as const }
	];

	it('says Output, not Outcome, in its names, ghosts, labels and refusals', async () => {
		live([named('o1', 'Approved'), named('o2', 'Rejected')]);
		expect(screen.getByRole('group', { name: 'Output Approved' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Edit output: Approved' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Remove output Approved' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Add a field to output Approved' })).toBeTruthy();
		const add = screen.getByRole('button', { name: 'Add an output to Review' });
		expect(add.textContent).toBe('+ Output');
		await fireEvent.click(add);
		const input = screen.getByRole('textbox', { name: 'Output name' });
		expect(input.getAttribute('placeholder')).toBe('Output');
		await fireEvent.input(input, { target: { value: 'approved' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(document.getElementById(input.getAttribute('aria-describedby')!)?.textContent).toBe('Another output of this step is called that');
		expect(document.body.textContent).not.toMatch(/outcome/i);
	});

	it('gives each output its own fields, above its node, and a field added to one stays on it', async () => {
		const onchange = live([named('o1', 'Approved', field('s', 'Summary')), named('o2', 'Rejected')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to output Rejected' }));
		const input = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(input, { target: { value: 'Reason' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenLastCalledWith([named('o1', 'Approved', field('s', 'Summary')), { ...named('o2', 'Rejected'), fields: [expect.objectContaining({ label: 'Reason', type: 'text' })] }]);
		const rejected = screen.getByRole('group', { name: 'Output Rejected' });
		const node = within(rejected).getByTestId('output-node');
		const reason = within(rejected).getByTestId('output-field');
		expect(rowText(reason)).toBe('Reason · Aa');
		expect(reason.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		// Each field keeps its toolbar, Make variable included where the page offers it.
		expect(within(reason).getByRole('toolbar', { name: 'Field Reason' })).toBeTruthy();
	});

	it('draws the implicit output’s node, unlabelled, as the step’s own route, and no "other" while Any goes on', async () => {
		const onthen = vi.fn();
		render(Outcomes, { stepTitle: 'Triage', stepId: 't', outcomes: implicit(field('a', 'Blue')), onchange: vi.fn(), own: true, ownThens: choices, thens: choices, onthen });
		const node = screen.getByTestId('output-node');
		expect(node.getAttribute('aria-label')).toBe('Output of Triage, goes to the next step');
		expect(node.dataset.route).toBe('t:any');
		expect(screen.queryByTestId('other-output')).toBeNull();
		await fireEvent.click(node);
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'End' }));
		expect(onthen).toHaveBeenCalledExactlyOnceWith(null, 'end');
		cleanup();

		render(Outcomes, { stepTitle: 'Triage', stepId: 't', outcomes: [named('o1', 'Approved')], onchange: vi.fn(), own: true, ownThen: 'end', ownThens: choices, thens: choices, onthen: vi.fn() });
		expect(screen.getAllByTestId('output-node').map((n) => [n.getAttribute('aria-label'), n.dataset.route])).toEqual([
			['Output Approved, goes to the next step', 't:o1'],
			['Other output of Triage, ends the run', 't:any']
		]);
	});

	it('always shows the built-in Other beside named outputs, only where the own route can be set (IMM-3273)', () => {
		const props = { stepTitle: 'Triage', stepId: 't', onchange: vi.fn(), thens: choices, onthen: vi.fn() };
		render(Outcomes, { ...props, outcomes: [named('o1', 'Approved')], own: true, ownThens: choices });
		const other = screen.getByTestId('other-output');
		expect(other.textContent).toContain('Other');
		expect(other.getAttribute('title')).toBe('Other: when the agent picks none of the named outputs');
		expect(within(other).getByTestId('output-node').getAttribute('aria-label')).toBe('Other output of Triage, goes to the next step');
		expect(within(other).queryByRole('button', { name: /remove|delete/i })).toBeNull();
		expect(screen.queryByRole('button', { name: /^\+ Other/ })).toBeNull();
		cleanup();

		// A parallel group's or a Repeat's step cannot set its own route: no choices.
		render(Outcomes, { ...props, outcomes: [named('o1', 'Approved')], own: true, ownThens: [] });
		expect(screen.queryByTestId('other-output')).toBeNull();
		cleanup();

		// A gate has no Any, and a step with no named output keeps its one unlabelled output.
		render(Outcomes, { ...props, outcomes: [named('o1', 'Approve')], mode: 'answers' });
		expect(screen.queryByTestId('other-output')).toBeNull();
		cleanup();
		render(Outcomes, { ...props, outcomes: implicit(field('a', 'Blue')), own: true, ownThens: choices });
		expect(screen.queryByTestId('other-output')).toBeNull();
	});

	it('has no nodes on a gate’s shared fields', () => {
		render(Outcomes, { stepTitle: 'Sign off', mode: 'fields', outcomes: implicit(field('r', 'Risk')), onchange: vi.fn(), stepId: 'g' });
		expect(screen.queryByTestId('output-node')).toBeNull();
	});

	it('sets the outputs side by side in one row, each its label, fields and node stacked, "other" the last column', () => {
		render(Outcomes, { stepTitle: 'Triage', stepId: 't', outcomes: [named('o1', 'Approved', field('s', 'Summary')), named('o2', 'Rejected')], onchange: vi.fn(), own: true, ownThen: 'end', ownThens: choices, thens: choices, onthen: vi.fn() });
		const row = document.querySelector<HTMLElement>('.cols')!;
		expect([...row.children].map((c) => c.getAttribute('aria-label'))).toEqual(['Output Approved', 'Output Rejected', 'Other output of Triage']);
		// The row runs across and wraps; each column stacks and centres, its node pushed to the foot on the bottom edge.
		expect(source).toMatch(/\.cols \{[^}]*display: flex;[^}]*flex-wrap: wrap;[^}]*justify-content: center;/);
		expect(source).toMatch(/\.outcome \{[^}]*flex: 1 1 0;[^}]*flex-direction: column;[^}]*align-items: center;/);
		expect(source).toMatch(/\.node-row \{[^}]*margin-top: auto;/);
		// Three columns keep the card's usual width; a fourth lets it grow, so 4 to 6 outputs stay on one row.
		expect(row.classList.contains('wide')).toBe(false);
		expect(source).toMatch(/:global\(\.step:has\(\.outcomes > \.cols\.wide\)\) \{\s*max-width: max\(var\(--node-max, 24rem\), 44rem\);/);
		cleanup();
		render(Outcomes, { stepTitle: 'Triage', outcomes: ['a', 'b', 'c', 'd'].map((x) => named(x, x.toUpperCase())), onchange: vi.fn() });
		expect(document.querySelector('.cols')!.classList.contains('wide')).toBe(true);
	});

	it('merges the lines from each node that goes on to the next step under the card’s centre', async () => {
		// jsdom lays nothing out: the section 0-300 across, its bottom edge (the merge's top) at 100, and three nodes along
		// it, centres 50, 150 and 250, 82-98 down. The first two go on; the third ends the run.
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			const el = this as HTMLElement;
			const at = (left: number, top: number, width: number, height: number) => ({ x: left, y: top, left, top, width, height, right: left + width, bottom: top + height, toJSON: () => ({}) }) as DOMRect;
			const x = { 't:o1': 42, 't:o2': 142, 't:o3': 242 }[el.dataset?.route ?? ''];
			if (x !== undefined) return at(x, 82, 16, 16);
			if (el.dataset?.testid === 'outcomes') return at(0, 0, 300, 100);
			if (el.getAttribute('data-testid') === 'output-merge') return at(0, 100, 300, 1);
			return at(0, 0, 0, 0);
		});
		const outcomes = [{ ...named('o1', 'A'), then: 'next' as const }, named('o2', 'B'), { ...named('o3', 'C'), then: 'end' as const }];
		render(Outcomes, { stepTitle: 'Triage', stepId: 't', outcomes, onchange: vi.fn(), thens: choices, onthen: vi.fn() });
		const path = () => screen.getByTestId('output-merge').querySelector('path')?.getAttribute('d');
		// Each down to MERGE (6) under the edge, then one line across from the leftmost to the centre (150).
		await vi.waitFor(() => expect(path()).toBe('M50 -2V6M150 -2V6M50 6H150'));
		vi.restoreAllMocks();
	});

	it('draws merge lines only from the bottom line of a row that wrapped, never across the labels below', async () => {
		// A, B and C wrapped: A on the line above (its node 40 higher), B and C on the bottom edge; all three go on.
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			const el = this as HTMLElement;
			const at = (left: number, top: number, width: number, height: number) => ({ x: left, y: top, left, top, width, height, right: left + width, bottom: top + height, toJSON: () => ({}) }) as DOMRect;
			const n = { 't:o1': at(142, 42, 16, 16), 't:o2': at(42, 82, 16, 16), 't:o3': at(242, 82, 16, 16) }[el.dataset?.route ?? ''];
			if (n) return n;
			if (el.dataset?.testid === 'outcomes') return at(0, 0, 300, 100);
			if (el.getAttribute('data-testid') === 'output-merge') return at(0, 100, 300, 1);
			return at(0, 0, 0, 0);
		});
		render(Outcomes, { stepTitle: 'Triage', stepId: 't', outcomes: [named('o1', 'A'), named('o2', 'B'), named('o3', 'C')], onchange: vi.fn(), thens: choices, onthen: vi.fn() });
		const path = () => screen.getByTestId('output-merge').querySelector('path')?.getAttribute('d');
		await vi.waitFor(() => expect(path()).toBe('M50 -2V6M250 -2V6M50 6H250'));
		vi.restoreAllMocks();
	});
});

/** jsdom has no layout: a box's rect and the panel's width are set by hand. */
const rect = (left: number, right: number, top = 0, bottom = 20) => ({ left, right, top, bottom, width: right - left, height: bottom - top, x: left, y: top, toJSON() {} }) as DOMRect;
function stub(el: Element, r: DOMRect) {
	vi.spyOn(el, 'getBoundingClientRect').mockReturnValue(r);
}

describe('fields as aligned columns (IMM-3271)', () => {
	afterEach(cleanup);

	it('lists the fields as rows of one list, each row its cells in order', () => {
		render(Outcomes, { stepTitle: 'Review', outcomes: implicit(field('a', 'Blue'), field('b', 'Issues', 'list')), onchange: vi.fn() });
		const rows = screen.getAllByTestId('output-field');
		expect(rows.every((r) => r.parentElement === rows[0].parentElement && r.parentElement!.classList.contains('fields'))).toBe(true);
		expect(rows.map(rowText)).toEqual(['Blue · Aa', 'Issues · [Aa]']);
	});

	it('keeps a refused name on one row: its message follows the cells and takes its own row', async () => {
		render(Outcomes, { stepTitle: 'Review', outcomes: implicit(field('a', 'Blue')), onchange: vi.fn(), reserved: () => 'That name is taken' });
		await fireEvent.click(screen.getByRole('button', { name: /Edit field: Blue/ }));
		const input = screen.getByLabelText('Field name');
		await fireEvent.input(input, { target: { value: 'Other' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		const row = screen.getByTestId('output-field');
		const message = row.querySelector('.refused') as HTMLElement;
		expect(message.textContent).toBe('That name is taken');
		// the name, the dot and the mark are placed in row 1 and the message in row 2, so the message cannot split the row.
		expect(source).toMatch(/\.field > \.name,\s*\.field > \.sep,\s*\.field > \.mark,\s*\.field > \.subs-toggle,\s*\.field > \.var-mark \{\s*grid-row: 1;/);
		expect(source).toMatch(/\.field > \.refused \{\s*grid-column: 1 \/ -1;\s*grid-row: 2;/);
		expect(message.parentElement).toBe(row);
		expect(message.classList.contains('refused')).toBe(true);
		expect(row.querySelector('.sep')).not.toBeNull();
		expect(row.querySelector('.mark')).not.toBeNull();
	});

	it('keeps a refused variable on one row: the name, dot, mark and variable mark, then the message', async () => {
		const variables = { name: () => 'blue', blocked: '', problem: () => 'blue is reserved' };
		render(Outcomes, { stepTitle: 'Review', outcomes: implicit({ ...field('a', 'Blue'), variable: false }), onchange: vi.fn(), variables });
		const row = screen.getByTestId('output-field');
		await fireEvent.click(within(row).getByRole('button', { name: /Make Blue a variable/ }));
		const message = within(row).getByText('blue is reserved');
		expect(message.parentElement).toBe(row);
		expect(message.classList.contains('refused')).toBe(true);
		expect(source).toMatch(/\.field > \.refused \{[^}]*grid-row: 2;/);
	});

	it('caps the list at the step so a long name ellipsizes inside it', () => {
		expect(source).toMatch(/\.fields \{[^}]*width: 100%;[^}]*min-width: 0;/);
		expect(source).toMatch(/\.field > \.name:not\(\.input\) \{[^}]*text-overflow: ellipsis;/);
	});
});

describe('field panel position (IMM-3270)', () => {
	afterEach(() => {
		cleanup();
		vi.restoreAllMocks();
		document.querySelector('[data-testid="editor-panel"]')?.remove();
	});

	/** A step 100..400 wide, a field row at 110, a panel 200 wide; `place` runs `act` on the field row and reads the panel's left. */
	function setup() {
		const view = render(Outcomes, { stepTitle: 'Review', outcomes: implicit(field('a', 'Blue')), onchange: vi.fn() });
		const host = view.container;
		host.classList.add('step');
		const row = screen.getByTestId('output-field');
		const tools = row.querySelector('.tools') as HTMLElement;
		stub(host, rect(100, 400));
		stub(row, rect(110, 180, 40, 60));
		Object.defineProperty(tools, 'offsetWidth', { configurable: true, value: 200 });
		Object.defineProperty(tools, 'offsetHeight', { configurable: true, value: 30 });
		return { row, tools, host, view };
	}

	it('centres the panel on the step, as an offset from the field row', async () => {
		const { row, tools } = setup();
		await fireEvent.pointerEnter(row);
		// step 100-400 centre 250, panel 200 wide: left edge 150, 40 right of the row at 110.
		expect(tools.style.left).toBe('40px');
	});

	it('places it on keyboard focus too', async () => {
		const { row, tools } = setup();
		await fireEvent.focusIn(row);
		expect(tools.style.left).toBe('40px');
	});

	it('clamps it inside the step, a margin from its edge', async () => {
		const { row, tools, host } = setup();
		stub(host, rect(100, 240));
		await fireEvent.pointerEnter(row);
		// a 200 wide panel in a 140 wide step starts a margin in from the step's left edge: 104, 6 left of the row.
		expect(tools.style.left).toBe('-6px');
	});

	it('keeps it left of the editor\'s floating right-hand panel when level with it', async () => {
		const { row, tools } = setup();
		const float = document.createElement('div');
		float.dataset.testid = 'editor-panel';
		stub(float, rect(300, 500, 0, 300));
		document.body.append(float);
		await fireEvent.pointerEnter(row);
		// the step runs under the editor panel, so it ends at its left, 300: centre 200, a 200 wide panel clamps to 104.
		expect(tools.style.left).toBe('-6px');
	});

	it('places the selected field again when the window is resized', async () => {
		const { row, tools, host } = setup();
		await fireEvent.pointerDown(row);
		expect(tools.style.left).toBe('40px');
		stub(host, rect(100, 300));
		await fireEvent(window, new Event('resize'));
		expect(tools.style.left).toBe('-6px');
	});
});
