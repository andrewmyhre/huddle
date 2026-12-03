import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import TupleFilter, { type ValueOption } from './TupleFilter.svelte';
import type { Tuple, TupleField } from '$lib/activityTuples';
import { TONE_VAR, type RowState } from '$lib/activity';

// The smart filter panel (IMM-2785): chips, and a menu that picks field, operator and value.

afterEach(cleanup);

const t = (field: TupleField, op: Tuple['op'], value: string): Tuple => ({ field, op, value });
const VALUES: Record<TupleField, ValueOption[]> = {
	state: [
		{ value: 'live', label: 'Live states' },
		{ value: 'running', label: 'Running', hint: '3' },
		{ value: 'stopped', label: 'Stopped' }
	],
	organization: [{ value: 'o1', label: 'Acme' }],
	project: [
		{ value: 'p1', label: 'huddle-go' },
		{ value: 'p2', label: 'donk' }
	],
	model: [],
	updated: [{ value: '1h', label: 'Last hour' }]
};

function show(tuples: Tuple[] = [t('state', '=', 'live')], fields: TupleField[] = ['state', 'project', 'model', 'updated']) {
	const onchange = vi.fn();
	render(TupleFilter, { tuples, fields, values: (f: TupleField) => VALUES[f], onchange });
	return onchange;
}
const names = () => [...screen.getByRole('menu').querySelectorAll<HTMLElement>('[role^="menuitem"]')].map((e) => e.textContent!.replace(/\s+/g, ' ').trim());
const item = (name: string) => [...screen.getByRole('menu').querySelectorAll<HTMLElement>('[role^="menuitem"]')].find((e) => e.textContent!.trim().startsWith(name))!;
const click = (name: string) => fireEvent.click(item(name));
const add = () => screen.getByRole('button', { name: 'Add filter' });

describe('the chips', () => {
	it('is one chip and the add button when nothing is filtered: the empty state is one line', () => {
		show();
		expect(screen.getAllByRole('button').map((b) => b.getAttribute('aria-label') ?? b.textContent!.trim())).toEqual(['Edit filter: State is Live states', '+ Add filter']);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('shows each tuple with its field, operator and value label, and a remove button that says which', () => {
		show([t('state', '!=', 'stopped'), t('project', '=', 'p1')]);
		expect(screen.getByRole('button', { name: 'Edit filter: State is not Stopped' }).textContent!.replace(/\s+/g, ' ').trim()).toBe('State ≠ Stopped');
		expect(screen.getByRole('button', { name: 'Edit filter: Project is huddle-go' }).textContent!.replace(/\s+/g, ' ').trim()).toBe('Project = huddle-go');
		expect(screen.getByRole('button', { name: 'Remove filter: Project is huddle-go' })).toBeTruthy();
	});

	it('shows a value it has no label for as written', () => {
		show([t('state', '=', 'live'), t('model', '=', 'gpt-oss:20b')]);
		expect(screen.getByRole('button', { name: 'Edit filter: Model is gpt-oss:20b' })).toBeTruthy();
	});

	it('has no remove button on the default state chip, which can only be edited', () => {
		show([t('state', '=', 'live'), t('project', '=', 'p1')]);
		expect(screen.queryByRole('button', { name: 'Remove filter: State is Live states' })).toBeNull();
		expect(screen.getByRole('button', { name: 'Remove filter: Project is huddle-go' })).toBeTruthy();
	});

	it('removes a chip with its x, asking for the tuples without it', async () => {
		const onchange = show([t('state', '=', 'live'), t('project', '=', 'p1')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Remove filter: Project is huddle-go' }));
		expect(onchange).toHaveBeenCalledExactlyOnceWith([t('state', '=', 'live')]);
	});
});

describe('adding', () => {
	it('picks the field, then the operator for a field with two, then the value', async () => {
		const onchange = show();
		await fireEvent.click(add());
		expect(names()).toEqual(['State', 'Project', 'Model', 'Updated']);
		await click('State');
		expect(names()).toEqual(['Back', 'is', 'is not']);
		await click('is not');
		// A state with a count shows it beside the label (its own span, so the text runs together).
		expect(names()).toEqual(['Back', 'Live states', 'Running3', 'Stopped']);
		expect(item('Running').querySelector('.hint')?.textContent).toBe('3');
		await click('Stopped');
		expect(onchange).toHaveBeenCalledExactlyOnceWith([t('state', '=', 'live'), t('state', '!=', 'stopped')]);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('skips the operator step for a field with one operator', async () => {
		const onchange = show();
		await fireEvent.click(add());
		await click('Project');
		expect(names()).toEqual(['Back', 'huddle-go', 'donk']);
		await click('donk');
		expect(onchange).toHaveBeenCalledExactlyOnceWith([t('state', '=', 'live'), t('project', '=', 'p2')]);
	});

	it('does not offer a single-valued field that is already set, and offers state again', async () => {
		show([t('state', '=', 'live'), t('project', '=', 'p1')]);
		await fireEvent.click(add());
		expect(names()).toEqual(['State', 'Model', 'Updated']);
	});

	it('offers only the fields the page gives it', async () => {
		show([t('state', '=', 'live')], ['state', 'organization']);
		await fireEvent.click(add());
		expect(names()).toEqual(['State', 'Organization']);
	});

	it('hides the add button when no field is left to add', () => {
		show([t('project', '=', 'p1')], ['project']);
		expect(screen.queryByRole('button', { name: 'Add filter' })).toBeNull();
	});

	it('says so when a field has nothing to choose yet', async () => {
		const onchange = show();
		await fireEvent.click(add());
		await click('Model');
		expect(names()).toEqual(['Back']);
		expect(screen.getByText('Nothing to choose yet.')).toBeTruthy();
		expect(onchange).not.toHaveBeenCalled();
	});

	it('Back returns a step, to the operator for state and to the field for the rest', async () => {
		show();
		await fireEvent.click(add());
		await click('State');
		await click('is');
		await click('Back');
		expect(names()).toEqual(['Back', 'is', 'is not']);
		await click('Back');
		expect(names()).toEqual(['State', 'Project', 'Model', 'Updated']);
		await click('Project');
		await click('Back');
		expect(names()).toEqual(['State', 'Project', 'Model', 'Updated']);
	});
});

describe('editing in place', () => {
	it('opens the chip with its value checked, and a new value replaces the tuple', async () => {
		const onchange = show([t('state', '=', 'live'), t('project', '=', 'p1')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit filter: Project is huddle-go' }));
		expect(names()).toEqual(['huddle-go', 'donk', 'Remove filter']);
		expect(screen.getByRole('menuitemradio', { name: 'huddle-go' }).getAttribute('aria-checked')).toBe('true');
		expect(screen.getByRole('menuitemradio', { name: 'donk' }).getAttribute('aria-checked')).toBe('false');
		await click('donk');
		expect(onchange).toHaveBeenCalledExactlyOnceWith([t('state', '=', 'live'), t('project', '=', 'p2')]);
	});

	it('changes the operator of a state, keeping its value', async () => {
		const onchange = show([t('state', '=', 'stopped')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit filter: State is Stopped' }));
		expect(screen.getByRole('menuitemradio', { name: 'is' }).getAttribute('aria-checked')).toBe('true');
		await click('is not');
		expect(onchange).toHaveBeenCalledExactlyOnceWith([t('state', '!=', 'stopped')]);
	});

	it('offers a value that is not in the list (a link to one no answer has offered), checked', async () => {
		show([t('state', '=', 'live'), t('project', '=', 'p-gone')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit filter: Project is p-gone' }));
		expect(names()).toEqual(['p-gone', 'huddle-go', 'donk', 'Remove filter']);
		expect(screen.getByRole('menuitemradio', { name: 'p-gone' }).getAttribute('aria-checked')).toBe('true');
	});

	it('removes from the menu too, but not the default state chip', async () => {
		const onchange = show([t('state', '=', 'live'), t('project', '=', 'p1')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit filter: Project is huddle-go' }));
		await click('Remove filter');
		expect(onchange).toHaveBeenCalledExactlyOnceWith([t('state', '=', 'live')]);
		cleanup();
		show([t('state', '=', 'live')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit filter: State is Live states' }));
		expect(names()).not.toContain('Remove filter');
	});
});

describe('the keyboard', () => {
	const key = (k: string) => fireEvent.keyDown(screen.getByRole('menu'), { key: k });

	it('opens on Enter or ArrowDown with focus on the first item, and ArrowUp on the last', async () => {
		show();
		await fireEvent.click(add());
		expect(document.activeElement?.textContent).toBe('State');
		await key('Escape');
		await fireEvent.keyDown(add(), { key: 'ArrowUp' });
		expect(document.activeElement?.textContent).toBe('Updated');
		await key('Escape');
		await fireEvent.keyDown(add(), { key: 'ArrowDown' });
		expect(document.activeElement?.textContent).toBe('State');
	});

	it('arrows wrap, Home and End jump', async () => {
		show();
		await fireEvent.click(add());
		await key('ArrowUp');
		expect(document.activeElement?.textContent).toBe('Updated');
		await key('ArrowDown');
		expect(document.activeElement?.textContent).toBe('State');
		await key('End');
		expect(document.activeElement?.textContent).toBe('Updated');
		await key('Home');
		expect(document.activeElement?.textContent).toBe('State');
	});

	it('Escape closes and returns focus to what opened the menu', async () => {
		show();
		await fireEvent.click(add());
		await key('Escape');
		await Promise.resolve();
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(add());
	});

	it('ArrowLeft goes back a step, and does nothing on the first', async () => {
		show();
		await fireEvent.click(add());
		await key('ArrowLeft');
		expect(names()).toEqual(['State', 'Project', 'Model', 'Updated']);
		await click('Project');
		await key('ArrowLeft');
		expect(names()).toEqual(['State', 'Project', 'Model', 'Updated']);
	});

	it('opens a chip with focus on the checked value', async () => {
		show([t('state', '=', 'live'), t('project', '=', 'p2')]);
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Edit filter: Project is donk' }), { key: 'ArrowDown' });
		expect(document.activeElement?.textContent).toBe('donk');
	});

	it('Tab closes the menu without taking focus back, and a click outside closes it', async () => {
		show();
		await fireEvent.click(add());
		await key('Tab');
		expect(screen.queryByRole('menu')).toBeNull();
		await fireEvent.click(add());
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('a click inside the menu does not close it', async () => {
		show();
		await fireEvent.click(add());
		await fireEvent.pointerDown(screen.getByRole('menu'));
		expect(screen.getByRole('menu')).toBeTruthy();
	});

	it('a second click on the button closes the menu', async () => {
		show();
		await fireEvent.click(add());
		await fireEvent.click(add());
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('every control is a real button, and the menu buttons are menu items', async () => {
		show([t('state', '=', 'live'), t('project', '=', 'p1')]);
		expect(document.querySelectorAll('[tabindex]:not(button)').length).toBe(0);
		expect(add().getAttribute('aria-haspopup')).toBe('menu');
		await fireEvent.click(add());
		expect(add().getAttribute('aria-expanded')).toBe('true');
		for (const e of screen.getByRole('menu').querySelectorAll('button')) expect(e.getAttribute('role')).toMatch(/^menuitem/);
	});
});

// The state dots (IMM-2809): the same tone and marker the activity rows use, decorative.
describe('the state dots', () => {
	const STATES = ['running', 'queued', 'waiting', 'stopping', 'idle', 'lost', 'stopped', 'failed', 'interrupted'] as const;
	const MARKER: Record<string, string> = { stopping: 'square', lost: 'diamond' };
	const stateValues = [
		{ value: 'live', label: 'Live states' },
		{ value: 'all', label: 'Any state' },
		...STATES.map((s) => ({ value: s, label: s }))
	];
	const showAll = (tuples: Tuple[]) => render(TupleFilter, { tuples, fields: ['state', 'project'], values: (f: TupleField) => (f === 'state' ? stateValues : VALUES[f]), onchange: vi.fn() });

	for (const s of STATES) {
		it(`gives ${s} its own tone and marker on the chip and in the menu, hidden from assistive tech`, async () => {
			showAll([t('state', '=', s)]);
			const chip = screen.getByRole('button', { name: new RegExp(`^Edit filter: State is ${s}$`) });
			const dot = chip.querySelector<HTMLElement>('.dot')!;
			expect(dot.dataset.state).toBe(s);
			expect(dot.dataset.marker).toBe(MARKER[s] ?? 'dot');
			expect(dot.getAttribute('aria-hidden')).toBe('true');
			expect(chip.getAttribute('aria-label')).toBe(`Edit filter: State is ${s}`);
			await fireEvent.click(chip);
			const opt = item(s);
			expect(opt.querySelector<HTMLElement>('.dot')!.dataset.state).toBe(s);
			expect(opt.querySelector('.dot')!.getAttribute('aria-hidden')).toBe('true');
		});
	}

	it('has no dot on the state sets or on other fields', async () => {
		showAll([t('state', '=', 'live'), t('project', '=', 'p1')]);
		expect(document.querySelector('.tuples .edit .dot')).toBeNull();
		await fireEvent.click(add());
		await fireEvent.click(item('State'));
		await fireEvent.click(item('is'));
		expect(item('Live states').querySelector('.dot')).toBeNull();
		expect(item('Any state').querySelector('.dot')).toBeNull();
		expect(item('running').querySelector('.dot')).not.toBeNull();
	});

	it('maps every state to its literal tone variable', () => {
		const tones: Record<RowState, string> = { running: 'green', starting: 'gray', queued: 'teal', waiting: 'amber', stopping: 'orange', idle: 'blue', lost: 'pink', stopped: 'gray', failed: 'red', interrupted: 'purple', done: 'teal' };
		expect(Object.keys(TONE_VAR).sort()).toEqual(Object.keys(tones).sort());
		for (const [s, tone] of Object.entries(tones)) expect(TONE_VAR[s as RowState]).toBe(`var(--tone-${tone})`);
	});
});
