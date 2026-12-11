import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import source from './StepCard.svelte?raw';
import StepCard from './StepCard.svelte';
import type { StepNode } from './flow';

const step: StepNode = { id: 's1', title: 'Plan', prompt: '', outcomes: [] };

function setup(s: StepNode = step) {
	const onchange = vi.fn();
	const ondelete = vi.fn();
	render(StepCard, { step: s, onchange, ondelete });
	return { onchange, ondelete };
}

describe('StepCard (IMM-3184)', () => {
	afterEach(cleanup);

	it('has its actions, more and delete, in a panel shown on hover or focus', () => {
		const { ondelete } = setup();
		expect(source).toMatch(/\.card:hover \.actions,\s*\.card:focus-within \.actions/);
		fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
		expect(ondelete).toHaveBeenCalledOnce();
	});

	it('opens the more menu from the ellipsis', async () => {
		setup();
		const more = screen.getByRole('button', { name: 'More actions for Plan' });
		expect(more.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(more);
		expect(screen.getByRole('menu', { name: 'More actions' })).toBeTruthy();
		await fireEvent.keyDown(more, { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('turns the title into a text field on click; Enter saves, trimmed', async () => {
		const { onchange } = setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
		const input = screen.getByRole('textbox', { name: 'Step title' }) as HTMLInputElement;
		expect(input.value).toBe('Plan');
		await fireEvent.input(input, { target: { value: '  Review  ' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(onchange).toHaveBeenCalledWith({ title: 'Review' });
		expect(screen.queryByRole('textbox')).toBeNull();
	});

	it('keeps the title on Escape, and an emptied title falls back to the old one', async () => {
		const { onchange } = setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
		let input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: 'Other' } });
		await fireEvent.keyDown(input, { key: 'Escape' });
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
		input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: '   ' } });
		await fireEvent.blur(input);
		expect(onchange).not.toHaveBeenCalled();
	});

	it('edits the prompt in a multi-line field that sizes itself; leaving it saves', async () => {
		const { onchange } = setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a prompt' }));
		const area = screen.getByRole('combobox', { name: 'Step prompt' }) as HTMLTextAreaElement;
		expect(area.tagName).toBe('TEXTAREA');
		expect(area.getAttribute('rows')).toBe('1');
		await fireEvent.input(area, { target: { value: 'Read the issue\nthen plan\n' } });
		expect(area.style.height).not.toBe('');
		await fireEvent.keyDown(area, { key: 'Enter' });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.blur(area);
		expect(onchange).toHaveBeenCalledWith({ prompt: 'Read the issue\nthen plan' });
	});

	it('shows its actions on a tap (no hover on touch) until something outside is tapped, which also closes the menu', async () => {
		setup();
		const card = screen.getByTestId('step-card');
		expect(card.classList.contains('active')).toBe(false);
		await fireEvent.pointerDown(card);
		expect(card.classList.contains('active')).toBe(true);
		expect(source).toMatch(/\.card\.active \.actions \{[^}]*opacity: 1;/);
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		await fireEvent.pointerDown(document.body);
		expect(card.classList.contains('active')).toBe(false);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('joins its outcomes under the card, and a tap on them shows the step\'s hover controls (IMM-3196)', async () => {
		const outcomes = [
			{ id: 'o1', label: 'Approved', fields: [{ id: 'f1', label: 'Summary', type: 'text' as const }] },
			{ id: 'o2', label: 'Needs changes', fields: [] }
		];
		setup({ ...step, outcomes });
		const card = screen.getByTestId('step-card');
		expect(card.classList.contains('joined')).toBe(true);
		expect(source).toMatch(/\.card\.joined \{[^}]*border-bottom-left-radius: 0;/);
		expect(screen.getAllByTestId('outcome').map((o) => o.getAttribute('aria-label'))).toEqual(['Outcome Approved', 'Outcome Needs changes']);
		expect(screen.queryByRole('button', { name: 'Add a field to Plan' })).toBeNull();
		const wrap = card.parentElement!;
		await fireEvent.pointerDown(screen.getByTestId('outcomes'));
		expect(wrap.classList.contains('active')).toBe(true);
		await fireEvent.pointerDown(document.body);
		expect(wrap.classList.contains('active')).toBe(false);
	});

	it('shows the prompt cut to three lines while not editing, and all of it in the field', async () => {
		const long = 'one\ntwo\nthree\nfour\nfive';
		setup({ ...step, prompt: long });
		expect(screen.getByTestId('prompt-text').classList.contains('clamp')).toBe(true);
		expect(source).toMatch(/\.clamp \{[^}]*-webkit-line-clamp: 3;[^}]*overflow: hidden;/);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit prompt' }));
		expect((screen.getByRole('combobox', { name: 'Step prompt' }) as HTMLTextAreaElement).value).toBe(long);
	});

	it('shows a dashed placeholder card until the step has a prompt', () => {
		setup();
		expect(screen.getByTestId('step-card').classList.contains('empty')).toBe(true);
		cleanup();
		setup({ ...step, prompt: 'Do it' });
		expect(screen.getByTestId('step-card').classList.contains('empty')).toBe(false);
		expect(screen.getByRole('button', { name: 'Edit prompt' }).textContent).toBe('Do it');
	});
});

describe('StepCard: Repeat (IMM-3194)', () => {
	afterEach(cleanup);

	it('offers Repeat in the more menu only where the step may repeat', async () => {
		const onrepeat = vi.fn();
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn(), onrepeat });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Repeat' }));
		expect(onrepeat).toHaveBeenCalledOnce();
		expect(screen.queryByRole('menu')).toBeNull();
		cleanup();
		render(StepCard, { step, onchange: vi.fn(), ondelete: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'More actions for Plan' }));
		expect(screen.queryByRole('menuitem', { name: 'Repeat' })).toBeNull();
	});
});
