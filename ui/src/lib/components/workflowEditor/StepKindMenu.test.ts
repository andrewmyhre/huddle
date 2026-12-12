import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import StepCard from './StepCard.svelte';
import WorkflowStepCard from './WorkflowStepCard.svelte';
import { GATE_ANSWERS, newOutcome, type StepNode } from './flow';

// IMM-3252: the type selector at a step card's top left: its name, menu, keyboard and focus, and where it is hidden.

const plain: StepNode = { id: 's1', title: 'Plan', prompt: '', outcomes: [] };
const gate: StepNode = { id: 's2', title: 'Sign off', prompt: '', kind: 'approval', outcomes: GATE_ANSWERS.map((l) => newOutcome(l)), showOutputs: [], gateFields: [] };
const wf: StepNode = { id: 's3', title: 'Fix it', prompt: '', kind: 'workflow', outcomes: [], callWorkflowId: null, inputMap: {} };

const trigger = () => screen.getByRole('button', { name: /^Type of / });
const items = () => screen.getAllByRole('menuitemradio');

describe('StepKindMenu (IMM-3252)', () => {
	afterEach(cleanup);

	it('shows the kind as an icon and a short label, named for the step, with the current kind checked in its menu', async () => {
		const onkind = vi.fn();
		render(StepCard, { step: plain, onchange: vi.fn(), ondelete: vi.fn(), onkind });
		expect(trigger().getAttribute('aria-label')).toBe('Type of Plan: Regular step. Change type');
		expect(trigger().textContent?.trim()).toBe('Step');
		expect(trigger().getAttribute('aria-haspopup')).toBe('menu');
		expect(trigger().getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(trigger());
		expect(trigger().getAttribute('aria-expanded')).toBe('true');
		const menu = screen.getByRole('menu', { name: 'Step type' });
		expect(within(menu).getAllByRole('menuitemradio').map((b) => [b.textContent?.trim(), b.getAttribute('aria-checked')])).toEqual([
			['Regular step', 'true'],
			['Approval gate', 'false'],
			['Workflow step', 'false']
		]);
		// Focus goes to the checked kind.
		expect(document.activeElement).toBe(items()[0]);
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Approval gate' }));
		expect(onkind).toHaveBeenCalledWith('approval');
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(trigger());
	});

	it('works from the keyboard: arrows, Home and End move, Escape closes with focus back on the button', async () => {
		const onkind = vi.fn();
		render(StepCard, { step: gate, onchange: vi.fn(), ondelete: vi.fn(), onkind });
		expect(trigger().textContent?.trim()).toBe('Approval');
		trigger().focus();
		await fireEvent.keyDown(trigger(), { key: 'ArrowDown' });
		expect(document.activeElement).toBe(items()[1]);
		await fireEvent.keyDown(document.activeElement!, { key: 'ArrowDown' });
		expect(document.activeElement).toBe(items()[2]);
		await fireEvent.keyDown(document.activeElement!, { key: 'ArrowDown' });
		expect(document.activeElement).toBe(items()[0]);
		await fireEvent.keyDown(document.activeElement!, { key: 'End' });
		expect(document.activeElement).toBe(items()[2]);
		await fireEvent.keyDown(document.activeElement!, { key: 'Home' });
		expect(document.activeElement).toBe(items()[0]);
		await fireEvent.keyDown(document.activeElement!, { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(trigger());
		expect(onkind).not.toHaveBeenCalled();
		// Picking the kind it is changes nothing.
		await fireEvent.click(trigger());
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Approval gate' }));
		expect(onkind).not.toHaveBeenCalled();
	});

	it('closes on a press outside, and on a Workflow step reads Workflow', async () => {
		render(WorkflowStepCard, { step: wf, onchange: vi.fn(), ondelete: vi.fn(), onkind: vi.fn() });
		expect(trigger().textContent?.trim()).toBe('Workflow');
		await fireEvent.click(trigger());
		expect(screen.getByRole('menu')).toBeTruthy();
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('is hidden when read-only and without onkind: the kind is a plain label again', () => {
		render(StepCard, { step: gate, onchange: vi.fn(), ondelete: vi.fn(), onkind: vi.fn(), readonly: true });
		expect(screen.queryByRole('button', { name: /^Type of / })).toBeNull();
		expect(screen.getByTestId('step-kind').textContent?.trim()).toBe('Approval');
		cleanup();
		render(WorkflowStepCard, { step: wf, onchange: vi.fn(), ondelete: vi.fn() });
		expect(screen.queryByRole('button', { name: /^Type of / })).toBeNull();
	});
});
