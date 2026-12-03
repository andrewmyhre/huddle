import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import OrgFilter from './OrgFilter.svelte';
import { ALL_ORGANIZATIONS } from '$lib/orgFilter.svelte';

// IMM-2715: the shared organization filter, a link that becomes a combobox.
const orgs = [
	{ id: 'o-1', name: 'Acme' },
	{ id: 'o-2', name: 'Bolt Industries' },
	{ id: 'o-3', name: 'acorn labs' }
];

afterEach(cleanup);

function setup(value = 'o-1') {
	const onchange = vi.fn();
	render(OrgFilter, { organizations: orgs, value, onchange });
	return onchange;
}
const link = (name: RegExp = /^Showing:/) => screen.getByRole('button', { name });
const openIt = async () => {
	await fireEvent.click(link());
	return screen.findByRole('combobox', { name: 'Filter organizations' });
};
const names = () => screen.getAllByRole('option').map((o) => o.textContent?.replace('✓', '').trim());

describe('the organization filter link', () => {
	it('names the selected organization, or All Organizations, and offers a listbox', () => {
		setup();
		expect(link().textContent).toBe('Acme');
		expect(link().getAttribute('aria-haspopup')).toBe('listbox');
		cleanup();
		setup(ALL_ORGANIZATIONS);
		expect(link().textContent).toBe('All Organizations');
	});

	it('becomes a combobox in place of the link when pressed, with the input focused', async () => {
		setup();
		const box = await openIt();
		expect(screen.queryByRole('button', { name: /^Showing:/ })).toBeNull();
		expect(box.getAttribute('aria-expanded')).toBe('true');
		await waitFor(() => expect(document.activeElement).toBe(box));
		expect(box.getAttribute('aria-controls')).toBe(screen.getByRole('listbox').id);
	});

	it('lists All Organizations first and then every organization, marking the current one', async () => {
		setup('o-2');
		await openIt();
		expect(names()).toEqual(['All Organizations', 'Acme', 'Bolt Industries', 'acorn labs']);
		expect(screen.getAllByRole('option').map((o) => o.getAttribute('aria-selected'))).toEqual(['false', 'false', 'true', 'false']);
	});

	it('filters by name, case-insensitively, and says so when nothing matches', async () => {
		setup();
		const box = await openIt();
		await fireEvent.input(box, { target: { value: 'AC' } });
		expect(names()).toEqual(['Acme', 'acorn labs']);
		await fireEvent.input(box, { target: { value: 'industries' } });
		expect(names()).toEqual(['Bolt Industries']);
		await fireEvent.input(box, { target: { value: 'zzz' } });
		expect(screen.queryAllByRole('option')).toHaveLength(0);
		expect(screen.getByRole('status').textContent).toContain('No organization matches');
		expect(box.getAttribute('aria-activedescendant')).toBeNull();
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(screen.getByRole('combobox')).toBeTruthy();
	});

	it('starts the highlight on the current value and names it in aria-activedescendant', async () => {
		setup('o-2');
		const box = await openIt();
		const opts = screen.getAllByRole('option');
		expect(box.getAttribute('aria-activedescendant')).toBe(opts[2].id);
	});

	it('moves the highlight with Down and Up, stopping at either end', async () => {
		setup(ALL_ORGANIZATIONS);
		const box = await openIt();
		const opts = () => screen.getAllByRole('option');
		await fireEvent.keyDown(box, { key: 'ArrowUp' });
		expect(box.getAttribute('aria-activedescendant')).toBe(opts()[0].id);
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		expect(box.getAttribute('aria-activedescendant')).toBe(opts()[2].id);
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		expect(box.getAttribute('aria-activedescendant')).toBe(opts()[3].id);
		expect(opts()[3].classList.contains('active')).toBe(true);
	});

	it('chooses the highlighted option on Enter, returns to the link and gives focus back', async () => {
		const onchange = setup();
		const box = await openIt();
		await fireEvent.keyDown(box, { key: 'ArrowDown' });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange).toHaveBeenCalledExactlyOnceWith('o-2');
		expect(screen.queryByRole('combobox')).toBeNull();
		await waitFor(() => expect(document.activeElement).toBe(link()));
	});

	it('chooses All Organizations from the top of the list', async () => {
		const onchange = setup();
		const box = await openIt();
		await fireEvent.keyDown(box, { key: 'ArrowUp' });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange).toHaveBeenCalledExactlyOnceWith(ALL_ORGANIZATIONS);
	});

	it('chooses the first match of a filter on Enter', async () => {
		const onchange = setup();
		const box = await openIt();
		await fireEvent.input(box, { target: { value: 'bolt' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange).toHaveBeenCalledExactlyOnceWith('o-2');
	});

	it('chooses an option by click, and the pointer does not take focus from the input first', async () => {
		const onchange = setup();
		await openIt();
		const opt = screen.getByRole('option', { name: 'Bolt Industries' });
		expect(fireEvent.mouseDown(opt)).resolves.toBe(false);
		await fireEvent.click(opt);
		expect(onchange).toHaveBeenCalledExactlyOnceWith('o-2');
		expect(screen.queryByRole('combobox')).toBeNull();
	});

	it('does not report a choice of the value it already has', async () => {
		const onchange = setup();
		const box = await openIt();
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		expect(screen.queryByRole('combobox')).toBeNull();
	});

	it('returns to the link on Escape keeping the old value, and does not let the Escape reach a popout around it', async () => {
		const onchange = setup();
		const outer = vi.fn((e: Event) => void e);
		document.body.addEventListener('keydown', outer);
		try {
			const box = await openIt();
			await fireEvent.keyDown(box, { key: 'ArrowDown' });
			await fireEvent.input(box, { target: { value: 'bolt' } });
			await fireEvent.keyDown(box, { key: 'Escape' });
			expect(onchange).not.toHaveBeenCalled();
			expect(link().textContent).toBe('Acme');
			await waitFor(() => expect(document.activeElement).toBe(link()));
			expect(outer.mock.calls.filter(([e]) => (e as KeyboardEvent).key === 'Escape')).toHaveLength(0);
			// The filter text does not outlive the combobox.
			expect((await openIt() as HTMLInputElement).value).toBe('');
		} finally {
			document.body.removeEventListener('keydown', outer);
		}
	});

	it('returns to the link without a choice when focus leaves it', async () => {
		const onchange = setup();
		const box = await openIt();
		await fireEvent.focusOut(box, { relatedTarget: document.body });
		expect(screen.queryByRole('combobox')).toBeNull();
		expect(onchange).not.toHaveBeenCalled();
	});

});

describe('the organization filter when something other than the input loses focus', () => {
	it('stays open: Chromium reports the link leaving focus as it is replaced, and only the input leaving closes it', async () => {
		setup();
		await fireEvent.click(link());
		const box = await screen.findByRole('combobox', { name: 'Filter organizations' });
		await fireEvent.focusOut(screen.getByRole('listbox'), { relatedTarget: null });
		expect(screen.getByRole('combobox', { name: 'Filter organizations' })).toBe(box);
		await fireEvent.focusOut(box, { relatedTarget: null });
		expect(screen.queryByRole('combobox')).toBeNull();
	});
});

describe('the organization filter without All Organizations (IMM-2756)', () => {
	it('lists the organizations only, and names the value as its organization', async () => {
		render(OrgFilter, { organizations: orgs, value: 'o-2', onchange: vi.fn(), allowAll: false });
		expect(link(/^Organization:/).textContent).toBe('Bolt Industries');
		await fireEvent.click(link(/^Organization:/));
		expect(names()).toEqual(['Acme', 'Bolt Industries', 'acorn labs']);
		await fireEvent.input(screen.getByRole('combobox'), { target: { value: 'all' } });
		expect(screen.queryAllByRole('option')).toHaveLength(0);
	});
});

describe('the organization filter touch targets', () => {
	it('gives the link, the input and each option the 44px floor', async () => {
		const { readFileSync } = await import('node:fs');
		const src = readFileSync('src/lib/components/OrgFilter.svelte', 'utf8');
		for (const sel of ['.link', '.filter', 'li']) {
			const block = src.slice(src.indexOf(`\t${sel} {`));
			expect(block.slice(0, block.indexOf('}'))).toContain('min-height: var(--touch, 44px)');
		}
	});
});
