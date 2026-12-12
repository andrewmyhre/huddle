import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import FlowGraph, { type GraphRun } from './FlowGraph.svelte';
import ThenControl from './ThenControl.svelte';
import { runGraph } from './runGraph';
import { thenChoices, type Flow, type Outcome, type StepNode, type Then } from './flow';

const out = (id: string, label: string | null, then?: Then): Outcome => ({ id, label, fields: [], ...(then ? { then } : {}) });
const node = (id: string, outcomes: Outcome[] = [], then?: Then): StepNode => ({ id, title: id[0].toUpperCase() + id.slice(1), prompt: '', outcomes, ...(then ? { then } : {}) });

/** IMM-3238: Plan, Review (Approve on to Ship, Again back to Plan, Stop ends, Later next), Docs, Ship. */
const flow = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [node('plan')] },
		{ id: 'row-2', steps: [node('review', [out('o-ok', 'Approve', { step: 'ship' }), out('o-again', 'Again', { loop: 'plan' }), out('o-stop', 'Stop', 'end'), out('o-later', 'Later')])] },
		{ id: 'row-3', steps: [node('docs')] },
		{ id: 'row-4', steps: [node('ship')] }
	]
});

function graph(f: Flow, extra: Record<string, unknown> = {}) {
	const onthen = vi.fn();
	render(FlowGraph, { flow: f, onthen, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn(), ...extra });
	return { onthen };
}

const drawn = () => [...document.querySelectorAll<SVGGElement>('[data-testid="branches"] [data-branch]')];

describe('the then control (IMM-3238)', () => {
	afterEach(cleanup);

	const choices = () => thenChoices(flow(), 'review');

	it('shows Next as a dim link that opens a focused picker of Next, End, later steps and earlier steps', async () => {
		const onthen = vi.fn();
		render(ThenControl, { name: 'Later', choices: choices(), onthen });
		const link = screen.getByRole('button', { name: 'Then, after Later: Next. Change' });
		expect(link.textContent).toBe('Then: Next');
		expect(screen.queryByRole('combobox')).toBeNull();

		await fireEvent.click(link);
		const select = screen.getByRole('combobox', { name: 'Then, after Later' }) as HTMLSelectElement;
		// Keyboard: the link is a button, and opening it puts the focus on the picker.
		expect(document.activeElement).toBe(select);
		expect(select.value).toBe('next');
		expect(select.dataset.thenKind).toBe('next');
		const plain = [...select.children].filter((c) => c.tagName === 'OPTION').map((c) => c.textContent);
		expect(plain).toEqual(['Next', 'End']);
		const groups = [...select.querySelectorAll('optgroup')].map((g) => [g.label, [...g.querySelectorAll('option')].map((o) => o.textContent)]);
		// Go to: only later rows of the scope; Back to: earlier ones, its own row included.
		expect(groups).toEqual([
			['Go to step…', ['→ Docs', '→ Ship']],
			['Back to step…', ['↺ Plan', '↺ Review']]
		]);

		for (const [value, then] of [
			['end', 'end'],
			['to:ship', { step: 'ship' }],
			['to:plan', { loop: 'plan' }],
			['to:review', { loop: 'review' }],
			['next', 'next']
		] as const) {
			await fireEvent.change(select, { target: { value } });
			expect(onthen).toHaveBeenLastCalledWith(then);
		}
	});

	it('shows a picked target as a chip of its kind, and only reads it when read-only', () => {
		render(ThenControl, { name: 'Again', value: { loop: 'plan' }, choices: choices(), onthen: vi.fn() });
		const chip = screen.getByRole('combobox', { name: 'Then, after Again' }) as HTMLSelectElement;
		expect(chip.dataset.thenKind).toBe('back');
		expect(chip.selectedOptions[0].textContent).toBe('↺ Plan');
		cleanup();

		render(ThenControl, { name: 'Approve', value: { step: 'ship' }, choices: choices(), readonly: true });
		const ro = screen.getByRole('combobox', { name: 'Then, after Approve' }) as HTMLSelectElement;
		expect(ro.disabled).toBe(true);
		expect(ro.dataset.thenKind).toBe('forward');
		cleanup();

		// Read-only and Next: nothing, so a card in run mode stays clean.
		render(ThenControl, { name: 'Later', choices: choices(), readonly: true });
		expect(screen.queryByRole('button')).toBeNull();
		expect(screen.queryByRole('combobox')).toBeNull();
	});

	it('limits a body step’s picker to its body', async () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('list')] },
				{ id: 'row-2', steps: [], forEach: { stepId: 'list', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [node('x')] }, { id: 'row-4', steps: [node('y')] }] } },
				{ id: 'row-5', steps: [node('after')] }
			]
		};
		render(ThenControl, { name: 'Y', value: 'end', choices: thenChoices(f, 'y'), onthen: vi.fn() });
		const labels = [...screen.getByRole('combobox').querySelectorAll('option')].map((o) => o.textContent);
		expect(labels).toEqual(['Next', 'End', '↺ X', '↺ Y']);
	});
});

describe('drawn branches (IMM-3238)', () => {
	afterEach(() => {
		cleanup();
		vi.unstubAllGlobals();
	});

	it('draws a forward connector, a loop back and an End marker, each labelled, in lanes, and none for Next', async () => {
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		const g = drawn().map((x) => [x.dataset.branch, x.dataset.kind, x.dataset.lane, x.dataset.target ?? null, x.querySelector('text')?.textContent ?? null]);
		expect(g).toEqual([
			['review:o-ok', 'forward', '0', 'ship', 'Approve'],
			['review:o-again', 'back', '0', 'plan', 'Again'],
			// End's label shows when the step is the last card of its row: here it is alone.
			['review:o-stop', 'end', '0', null, 'End']
		]);
		for (const x of drawn()) {
			expect(x.querySelector('path.line')?.getAttribute('d')).toMatch(/^M/);
			expect(x.querySelector('path.head')).not.toBeNull();
		}
		// Each drawn branch starts at its row's chip.
		expect(document.querySelectorAll('[data-route="review:o-ok"][data-then-kind="forward"]')).toHaveLength(1);
		expect(document.querySelectorAll('[data-route="review:o-later"]')[0]?.tagName).toBe('BUTTON');
	});

	it('draws a step’s own route too, in a lane of its own beside a connector it overlaps', async () => {
		const f = flow();
		f.rows[0].steps[0] = node('plan', [], { step: 'ship' });
		graph(f);
		await vi.waitFor(() => expect(drawn()).toHaveLength(4));
		const lanes = Object.fromEntries(drawn().map((x) => [x.dataset.branch, x.dataset.lane]));
		expect(lanes['plan:any']).toBe('1');
		expect(lanes['review:o-ok']).toBe('0');
	});

	it('draws nothing without onthen, as for a flow loaded read-only with a reason', async () => {
		render(FlowGraph, { flow: flow(), readonly: true, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() });
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByTestId('branches')).toBeNull();
		expect(document.querySelector('[data-route]')).toBeNull();
	});

	it('on a phone draws no lanes, and each branch shows as a chip on its row', async () => {
		graph(flow(), { phone: true });
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByTestId('branches')).toBeNull();
		const chip = (name: string) => screen.getByRole('combobox', { name: `Then, after ${name}` }) as HTMLSelectElement;
		expect([chip('Approve'), chip('Again'), chip('Stop')].map((c) => [c.dataset.thenKind, c.selectedOptions[0].textContent])).toEqual([
			['forward', '→ Ship'],
			['back', '↺ Plan'],
			['end', 'End']
		]);
	});

	it('highlights the target card while a chip or a connector is hovered', async () => {
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		const cell = (id: string) => document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!;
		expect(document.querySelector('[data-branch-target]')).toBeNull();

		const chip = screen.getByRole('combobox', { name: 'Then, after Again' });
		await fireEvent.pointerEnter(chip);
		expect(cell('plan').hasAttribute('data-branch-target')).toBe(true);
		await fireEvent.pointerLeave(chip);
		expect(cell('plan').hasAttribute('data-branch-target')).toBe(false);
		// Focus does the same, for a keyboard.
		await fireEvent.focus(chip);
		expect(cell('plan').hasAttribute('data-branch-target')).toBe(true);
		await fireEvent.blur(chip);

		const line = drawn().find((x) => x.dataset.branch === 'review:o-ok')!;
		await fireEvent.pointerEnter(line);
		expect(cell('ship').hasAttribute('data-branch-target')).toBe(true);
		expect(line.classList.contains('hovered')).toBe(true);
		await fireEvent.pointerLeave(line);
		expect(document.querySelector('[data-branch-target]')).toBeNull();
	});

	it('in run mode highlights the connector and the chip of the answer the latest execution chose', async () => {
		const f = flow();
		const ids = new Map(['plan', 'review', 'docs', 'ship'].map((id) => [id, id]));
		const snapshot = { steps: [...ids.keys()].map((id, i) => ({ id, name: id, position: i, kind: 'prompt' })), links: [] } as unknown as WorkflowRunDetail['snapshot'];
		const exec = (step: string, seq: number, answer: string) => ({ id: `x-${seq}`, seq, step_id: step, step_name: step, step_kind: 'prompt', status: 'finished', answer, error: '', branch: '', created_at: '' }) as WorkflowRunStep;
		// Review ran twice: Again first, then Approve; the latest counts.
		const steps = [exec('plan', 0, 'Any'), exec('review', 1, 'Again'), exec('plan', 2, 'Any'), exec('review', 3, 'Approve')];
		const g = runGraph(f, (id) => ids.get(id), { status: 'running', snapshot, steps, children: [] } as unknown as WorkflowRunDetail);
		const run: GraphRun = { graph: g, now: 0, menu: createRawSnippet(() => ({ render: () => '<p>menu</p>' })) };
		graph(f, { run, readonly: true });
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		expect(drawn().filter((x) => x.hasAttribute('data-taken')).map((x) => x.dataset.branch)).toEqual(['review:o-ok']);
		const review = within(document.querySelector<HTMLElement>('[data-step-id="review"]')!);
		expect(review.getByRole('combobox', { name: 'Then, after Approve' }).hasAttribute('data-taken')).toBe(true);
		expect(review.getByRole('combobox', { name: 'Then, after Again' }).hasAttribute('data-taken')).toBe(false);
	});
});
