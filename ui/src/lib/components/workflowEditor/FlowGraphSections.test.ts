import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import FlowGraph from './FlowGraph.svelte';
import graphSource from './FlowGraph.svelte?raw';
import labelSource from './SectionLabel.svelte?raw';
import type { Flow } from './flow';
import { sectionKey } from './search';
import type { SectionDraft, SectionOps } from './sections';

const step = (id: string) => ({ id, title: id, prompt: '', outcomes: [] });
const flow: Flow = { rows: [{ id: 'row-a', steps: [step('a')] }, { id: 'row-b', steps: [step('b')] }, { id: 'row-c', steps: [step('c')] }] };
const sections: SectionDraft[] = [
	{ key: 's1', name: 'Gather data', color: 'teal', first: 'a' },
	{ key: 's2', name: 'Consolidate', color: 'amber', first: 'c' }
];

function ops(): SectionOps {
	return { add: vi.fn(), addAtEnd: vi.fn(), rename: vi.fn(), recolor: vi.fn(), move: vi.fn(), remove: vi.fn() };
}

function setup(extra: { sections?: SectionDraft[]; sectionOps?: SectionOps; readonly?: boolean; sectionFocus?: string } = {}) {
	render(FlowGraph, { flow, sections, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn(), ...extra });
}

describe('section bands (IMM-3259)', () => {
	afterEach(cleanup);

	it('draws a band per section in its tone, with its name in the colour, and no literal colour', () => {
		setup();
		const bands = screen.getAllByTestId('section-band');
		expect(bands.map((b) => b.dataset.color)).toEqual(['teal', 'amber']);
		expect(bands[0].style.getPropertyValue('--tone')).toBe('var(--tone-teal)');
		const labels = screen.getAllByTestId('section-label');
		expect(labels.map((l) => l.textContent?.trim())).toEqual(['Gather data', 'Consolidate']);
		expect(labels[1].style.getPropertyValue('--tone')).toBe('var(--tone-amber)');
		expect(document.body.innerHTML).not.toContain('rgb(');
	});

	it('draws no label or band with no sections, and still offers to add one', async () => {
		const o = ops();
		setup({ sections: [], sectionOps: o });
		expect(screen.queryAllByTestId('section-band')).toHaveLength(0);
		expect(screen.queryAllByTestId('section-label')).toHaveLength(0);
		expect(screen.queryByRole('button', { name: 'Name this section' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a section with a new step' }));
		expect(o.addAtEnd).toHaveBeenCalled();
	});

	it('draws the rows above the first section as an initial section with an editable label that stays', async () => {
		const o = ops();
		const one: SectionDraft[] = [{ key: 's2', name: 'Consolidate', color: 'amber', first: 'c' }];
		setup({ sections: one, sectionOps: o });
		expect(screen.getAllByTestId('section-band')).toHaveLength(2);
		expect(screen.getAllByTestId('section-label').map((l) => l.textContent?.trim())).toEqual(['Section 1', 'Consolidate']);
		// Renaming it asks for the initial section by its key; it has no delete.
		await fireEvent.click(screen.getByText('Section 1'));
		const box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Intro' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(o.rename).toHaveBeenCalledWith('__initial', 'Intro');
		await fireEvent.click(screen.getByRole('button', { name: /^Colour of section Section 1/ }));
		expect(screen.queryByRole('button', { name: 'Delete section' })).toBeNull();
		await fireEvent.click(screen.getByRole('radio', { name: 'Green' }));
		expect(o.recolor).toHaveBeenCalledWith('__initial', 'green');
	});

	it('shows the bands but no editing when read-only', () => {
		setup({ readonly: true, sectionOps: ops() });
		expect(screen.getAllByTestId('section-band')).toHaveLength(2);
		expect(screen.queryByRole('button', { name: 'Name this section' })).toBeNull();
		expect(screen.queryByRole('button', { name: /^Colour of section/ })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Rename this section' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Add a section with a new step' })).toBeNull();
	});

	it('renames in place: Enter keeps the name, Escape puts it back, a blank name is not taken', async () => {
		const o = ops();
		setup({ sectionOps: o });
		await fireEvent.click(screen.getByText('Gather data'));
		let box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Collect' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(o.rename).toHaveBeenCalledWith('s1', 'Collect');
		await fireEvent.click(screen.getByText('Consolidate'));
		box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Nope' } });
		await fireEvent.keyDown(box, { key: 'Escape' });
		await fireEvent.click(screen.getByText('Consolidate'));
		box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: '   ' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(o.rename).toHaveBeenCalledTimes(1);
	});

	it('opens the palette with a named swatch each, moves with the arrow keys and picks with Enter; Escape closes it', async () => {
		const o = ops();
		setup({ sectionOps: o });
		const open = screen.getByRole('button', { name: 'Colour of section Gather data: Teal' });
		await fireEvent.click(open);
		const group = await screen.findByRole('radiogroup', { name: 'Colour of section Gather data' });
		const radios = within(group).getAllByRole('radio');
		expect(radios.map((r) => r.getAttribute('aria-label'))).toEqual(['Gray', 'Blue', 'Green', 'Amber', 'Red', 'Orange', 'Purple', 'Teal', 'Pink']);
		expect(document.activeElement).toBe(radios[7]);
		await fireEvent.keyDown(radios[7], { key: 'ArrowRight' });
		expect(document.activeElement).toBe(radios[8]);
		await fireEvent.keyDown(radios[8], { key: 'ArrowRight' });
		expect(document.activeElement).toBe(radios[0]);
		await fireEvent.keyDown(radios[0], { key: 'End' });
		expect(document.activeElement).toBe(radios[8]);
		await fireEvent.click(radios[8]);
		expect(o.recolor).toHaveBeenCalledWith('s1', 'pink');
		expect(screen.queryByRole('radiogroup')).toBeNull();
		await fireEvent.click(open);
		await fireEvent.keyDown(screen.getAllByRole('radio')[0], { key: 'Escape' });
		expect(screen.queryByRole('radiogroup')).toBeNull();
		expect(document.activeElement).toBe(open);
	});

	it('keeps a blank rename open with "Name is required", and strips NUL from a name', async () => {
		const o = ops();
		setup({ sectionOps: o });
		await fireEvent.click(screen.getByText('Gather data'));
		const box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: '   ' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(screen.getByRole('alert').textContent).toBe('Name is required');
		expect(screen.getByRole('textbox', { name: 'Section name' })).toBeTruthy();
		expect(o.rename).not.toHaveBeenCalled();
		await fireEvent.input(box, { target: { value: 'Ga\0ther' } });
		expect(screen.queryByRole('alert')).toBeNull();
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(o.rename).toHaveBeenCalledWith('s1', 'Gather');
		await fireEvent.click(screen.getByText('Consolidate'));
		await fireEvent.input(screen.getByRole('textbox', { name: 'Section name' }), { target: { value: '\0' } });
		await fireEvent.keyDown(screen.getByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		expect(screen.getByRole('alert').textContent).toBe('Name is required');
		expect(o.rename).toHaveBeenCalledTimes(1);
	});

	it('keeps Delete outside the colour radiogroup, with one tab stop among the chips, and closes when focus leaves', async () => {
		setup({ sectionOps: ops() });
		await fireEvent.click(screen.getByRole('button', { name: 'Colour of section Gather data: Teal' }));
		const group = await screen.findByRole('radiogroup', { name: 'Colour of section Gather data' });
		const radios = within(group).getAllByRole('radio');
		expect(within(group).queryByRole('button', { name: 'Delete section' })).toBeNull();
		expect(radios.map((r) => r.tabIndex)).toEqual([-1, -1, -1, -1, -1, -1, -1, 0, -1]);
		await fireEvent.keyDown(radios[7], { key: 'ArrowLeft' });
		expect(radios.map((r) => r.tabIndex)).toEqual([-1, -1, -1, -1, -1, -1, 0, -1, -1]);
		await fireEvent.focusOut(radios[6], { relatedTarget: document.body });
		expect(screen.queryByRole('radiogroup')).toBeNull();
	});

	it('gives the swatches, chips and name controls a 44px hit area, and uses no literal colours', () => {
		expect(labelSource).toMatch(/\.swatch::before,\s*\.chip::before \{[^}]*width: var\(--touch, 44px\);\s*height: var\(--touch, 44px\);/);
		expect(labelSource).toMatch(/\.swatch,\s*\.chip \{\s*position: relative;/);
		expect(labelSource).toMatch(/@media \(pointer: coarse\) \{\s*\.name\.editable,\s*\.remove \{\s*min-height: var\(--touch, 44px\);/);
		// "+ Section" is a .add button: 44px in all pointers.
		expect(graphSource).toMatch(/\t\.add \{[^}]*min-width: var\(--touch, 44px\);\s*min-height: var\(--touch, 44px\);/);
		const style = labelSource.slice(labelSource.indexOf('<style>'));
		expect(style).not.toMatch(/#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(/);
	});

	it('deletes a section from the palette', async () => {
		const o = ops();
		setup({ sectionOps: o });
		await fireEvent.click(screen.getByRole('button', { name: 'Colour of section Consolidate: Amber' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete section' }));
		expect(o.remove).toHaveBeenCalledWith('s2');
	});

	it('offers section items on a step menu: new section here, and moving the nearest boundaries', async () => {
		const o = ops();
		setup({ sectionOps: o });
		const menuOf = async (title: string) => {
			await fireEvent.click(screen.getByRole('button', { name: `More actions for ${title}` }));
			return screen.getByRole('menu', { name: 'More actions' });
		};
		// b is in Gather data, below its start and above Consolidate.
		let menu = await menuOf('b');
		expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent?.trim()).filter((t) => /ection|“/.test(t ?? ''))).toEqual(['New section here', 'Start “Gather data” here', 'Start “Consolidate” here']);
		await fireEvent.click(within(menu).getByRole('menuitem', { name: 'New section here' }));
		expect(o.add).toHaveBeenCalledWith('row-b');
		menu = await menuOf('b');
		await fireEvent.click(within(menu).getByRole('menuitem', { name: 'Start “Consolidate” here' }));
		expect(o.move).toHaveBeenCalledWith('s2', 'row-b');
		cleanup();
		setup({ sectionOps: o });
		// a starts a section: no new section here.
		menu = await menuOf('a');
		expect(within(menu).queryByRole('menuitem', { name: 'New section here' })).toBeNull();
	});

	it('adds a section with a new step from the end', async () => {
		const o = ops();
		setup({ sectionOps: o });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a section with a new step' }));
		expect(o.addAtEnd).toHaveBeenCalled();
	});

	it('marks a section the search matches (IMM-3256)', () => {
		setup({ search: { hits: new Set([sectionKey('s2')]), current: sectionKey('s1') } } as never);
		const marks = [...document.querySelectorAll<HTMLElement>('.band-label')].map((e) => e.dataset.search);
		expect(marks).toEqual(['current', 'match']);
	});
});
