import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import source from './StepCard.svelte?raw';
import StepCard from './StepCard.svelte';
import { deleteStep, emptyFlow, updateStep, type StepNode } from './flow';

const step: StepNode = { id: 's1', kind: 'step', title: 'Plan', prompt: '' };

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
		const area = screen.getByRole('textbox', { name: 'Step prompt' }) as HTMLTextAreaElement;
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

	it('shows the prompt cut to three lines while not editing, and all of it in the field', async () => {
		const long = 'one\ntwo\nthree\nfour\nfive';
		setup({ ...step, prompt: long });
		expect(screen.getByTestId('prompt-text').classList.contains('clamp')).toBe(true);
		expect(source).toMatch(/\.clamp \{[^}]*-webkit-line-clamp: 3;[^}]*overflow: hidden;/);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit prompt' }));
		expect((screen.getByRole('textbox', { name: 'Step prompt' }) as HTMLTextAreaElement).value).toBe(long);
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

describe('flow edits (IMM-3184)', () => {
	it('updates one step and deletes a step without touching Start', () => {
		const nodes = emptyFlow();
		const renamed = updateStep(nodes, 'step-1', { title: 'Plan' });
		expect(renamed[1]).toMatchObject({ title: 'Plan', prompt: '' });
		expect(nodes[1]).toMatchObject({ title: 'First step' });
		expect(deleteStep(renamed, 'step-1').map((n) => n.kind)).toEqual(['start']);
		expect(deleteStep(renamed, 'start')).toHaveLength(2);
	});
});
