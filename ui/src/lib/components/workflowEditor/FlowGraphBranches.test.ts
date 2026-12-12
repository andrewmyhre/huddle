import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import FlowGraph, { type GraphRun } from './FlowGraph.svelte';
import OutputNode from './OutputNode.svelte';
import { runGraph } from './runGraph';
import { thenChoices, type Flow, type Outcome, type StepNode, type Then } from './flow';
import { BRANCHES, BranchView } from './branchView.svelte';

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

describe('the output node (IMM-3250)', () => {
	afterEach(cleanup);

	const choices = () => thenChoices(flow(), 'review');
	const items = () => screen.getAllByRole('menuitemradio');

	it('says where it goes, and opens a focused menu of Next, End, later steps and earlier steps', async () => {
		const onthen = vi.fn();
		render(OutputNode, { name: 'Output Later', choices: choices(), onthen });
		const node = screen.getByRole('button', { name: 'Output Later, goes to the next step' });
		expect(node.getAttribute('aria-haspopup')).toBe('menu');
		expect(node.getAttribute('aria-expanded')).toBe('false');
		expect(node.dataset.thenKind).toBe('next');
		expect(screen.queryByRole('menu')).toBeNull();

		await fireEvent.click(node);
		expect(node.getAttribute('aria-expanded')).toBe('true');
		expect(screen.getByRole('menu', { name: 'Where Output Later goes' })).not.toBeNull();
		// Go to: only later rows of the scope; Back to: earlier ones, its own row included. The current one is checked and focused.
		expect(items().map((i) => [i.textContent, i.getAttribute('aria-checked')])).toEqual([
			['Next', 'true'],
			['End', 'false'],
			['Go to Docs', 'false'],
			['Go to Ship', 'false'],
			['Back to Plan', 'false'],
			['Back to Review', 'false']
		]);
		expect(document.activeElement).toBe(items()[0]);

		await fireEvent.click(items()[3]);
		expect(onthen).toHaveBeenLastCalledWith({ step: 'ship' });
		// Picking closes the menu and puts the focus back on the node.
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(node);
		// The current target picked again changes nothing.
		await fireEvent.click(node);
		await fireEvent.click(items()[0]);
		expect(onthen).toHaveBeenCalledTimes(1);
	});

	it('changes the target from the keyboard: arrows move, Escape closes, the picked item is pressed', async () => {
		const onthen = vi.fn();
		render(OutputNode, { name: 'Output Later', choices: choices(), onthen });
		const node = screen.getByRole('button', { name: 'Output Later, goes to the next step' });
		node.focus();
		// Enter or Space on a button presses it.
		await fireEvent.click(node);
		const menu = screen.getByRole('menu');
		await fireEvent.keyDown(menu, { key: 'ArrowDown' });
		await fireEvent.keyDown(menu, { key: 'ArrowDown' });
		expect(document.activeElement?.textContent).toBe('Go to Docs');
		await fireEvent.keyDown(menu, { key: 'ArrowUp' });
		await fireEvent.keyDown(menu, { key: 'ArrowUp' });
		await fireEvent.keyDown(menu, { key: 'ArrowUp' });
		// Wraps round to the last.
		expect(document.activeElement?.textContent).toBe('Back to Review');
		await fireEvent.keyDown(menu, { key: 'Home' });
		expect(document.activeElement?.textContent).toBe('Next');
		await fireEvent.keyDown(menu, { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(node);
		expect(onthen).not.toHaveBeenCalled();

		await fireEvent.click(node);
		await fireEvent.keyDown(screen.getByRole('menu'), { key: 'End' });
		await fireEvent.click(document.activeElement!);
		expect(onthen).toHaveBeenLastCalledWith({ loop: 'review' });
	});

	it('closes its menu on Tab, leaving the focus to move on, and on a press outside it', async () => {
		render(OutputNode, { name: 'Output Later', choices: choices(), onthen: vi.fn() });
		const node = screen.getByTestId('output-node');
		await fireEvent.click(node);
		await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Tab' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(node.getAttribute('aria-expanded')).toBe('false');
		expect(document.activeElement).not.toBe(node);

		await fireEvent.click(node);
		// A press inside the menu keeps it open; one outside closes it.
		await fireEvent.pointerDown(screen.getByRole('menu'));
		expect(screen.getByRole('menu')).not.toBeNull();
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('on a Repeat’s last step names the Repeat’s route, loop or exit, and has no menu', async () => {
		const view = new BranchView();
		render(OutputNode, { props: { name: 'Output Try again', choices: [], repeat: { back: 'plan', name: 'Plan' }, onthen: vi.fn() }, context: new Map([[BRANCHES, view]]) });
		const node = screen.getByRole('button', { name: 'Output Try again, goes back to Plan' });
		expect(node.dataset.thenKind).toBe('back');
		expect(node.getAttribute('aria-disabled')).toBe('true');
		expect(node.getAttribute('aria-haspopup')).toBeNull();
		await fireEvent.click(node);
		expect(screen.queryByRole('menu')).toBeNull();
		// It highlights the first step, the card it goes back to.
		await fireEvent.focus(node);
		expect(view.hover).toBe('plan');
		await fireEvent.blur(node);
		cleanup();

		render(OutputNode, { name: 'Output Done', choices: choices(), repeat: 'leave', onthen: vi.fn() });
		const leave = screen.getByRole('button', { name: 'Output Done, leaves the Repeat' });
		expect(leave.dataset.thenKind).toBe('exit');
		expect(leave.getAttribute('aria-haspopup')).toBeNull();
	});

	it('adds ", taken in the last run" to its name when the run took it', () => {
		const view = new BranchView();
		view.taken = new Set(['review:o-ok']);
		render(OutputNode, { props: { name: 'Output Approve', value: { step: 'ship' }, choices: choices(), readonly: true, route: 'review:o-ok' }, context: new Map([[BRANCHES, view]]) });
		const node = screen.getByTestId('output-node');
		expect(node.getAttribute('aria-label')).toBe('Output Approve, goes to Ship, taken in the last run');
		expect(node.hasAttribute('data-taken')).toBe(true);
	});

	it('names a picked target by its kind, and has no menu when read-only or when it may only go on', async () => {
		render(OutputNode, { name: 'Output Again', value: { loop: 'plan' }, choices: choices(), onthen: vi.fn() });
		expect(screen.getByRole('button', { name: 'Output Again, goes back to Plan' }).dataset.thenKind).toBe('back');
		cleanup();
		render(OutputNode, { name: 'Output Stop', value: 'end', choices: choices(), onthen: vi.fn() });
		expect(screen.getByRole('button', { name: 'Output Stop, ends the run' }).dataset.thenKind).toBe('end');
		cleanup();

		render(OutputNode, { name: 'Output Approve', value: { step: 'ship' }, choices: choices(), readonly: true });
		const ro = screen.getByRole('button', { name: 'Output Approve, goes to Ship' });
		expect(ro.dataset.thenKind).toBe('forward');
		expect(ro.getAttribute('aria-disabled')).toBe('true');
		expect(ro.getAttribute('aria-haspopup')).toBeNull();
		await fireEvent.click(ro);
		expect(screen.queryByRole('menu')).toBeNull();
		cleanup();

		// A step in a parallel group always goes on: no menu, but it still says where it goes.
		render(OutputNode, { name: 'Output of A', choices: [], onthen: vi.fn() });
		expect(screen.getByRole('button', { name: 'Output of A, goes to the next step' }).getAttribute('aria-haspopup')).toBeNull();
		cleanup();

		// Its target unknown (a flow the editor can't build): it says nothing of one.
		render(OutputNode, { name: 'Output of A' });
		expect(screen.getByRole('button', { name: 'Output of A' })).not.toBeNull();
	});

	it('clears the card it highlighted when it loses focus, even after a new target was picked', async () => {
		const view = new BranchView();
		const { rerender } = render(OutputNode, { props: { name: 'Output Again', value: { loop: 'plan' }, choices: choices(), onthen: vi.fn() }, context: new Map([[BRANCHES, view]]) });
		const node = screen.getByTestId('output-node');
		await fireEvent.focus(node);
		expect(view.hover).toBe('plan');
		// Picked while focused: the value is now Ship, but Plan is what was lit.
		await rerender({ value: { step: 'ship' } });
		await fireEvent.blur(node);
		expect(view.hover).toBeNull();
		// Its tooltip is its accessible name.
		await rerender({ value: 'end' });
		expect(node.getAttribute('title')).toBe('Output Again, ends the run');
	});

	it('says its target as text beside it only where no lanes are drawn, and not for Next', async () => {
		const view = new BranchView();
		const { rerender } = render(OutputNode, { props: { name: 'Output Again', value: { loop: 'plan' }, choices: choices(), onthen: vi.fn() }, context: new Map([[BRANCHES, view]]) });
		expect(screen.queryByTestId('output-target')).toBeNull();
		view.textTargets = true;
		await rerender({ value: { loop: 'plan' } });
		expect(screen.getByTestId('output-target').textContent).toBe('↺ Plan');
		await rerender({ value: 'next' });
		expect(screen.queryByTestId('output-target')).toBeNull();
	});

	it('limits a body step’s menu to its body', async () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('list')] },
				{ id: 'row-2', steps: [], forEach: { stepId: 'list', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [node('x')] }, { id: 'row-4', steps: [node('y')] }] } },
				{ id: 'row-5', steps: [node('after')] }
			]
		};
		render(OutputNode, { name: 'Output Y', value: 'end', choices: thenChoices(f, 'y'), onthen: vi.fn() });
		await fireEvent.click(screen.getByTestId('output-node'));
		expect(items().map((i) => i.textContent)).toEqual(['Next', 'Item done', 'Back to X', 'Back to Y']);
	});
});

describe('output nodes on the graph (IMM-3250)', () => {
	afterEach(cleanup);

	const cell = (id: string) => within(document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!);

	it('gives a step with no outputs one implicit, unlabelled node: its own route, picked from its menu', async () => {
		const { onthen } = graph(flow());
		const nodes = cell('plan').getAllByTestId('output-node');
		expect(nodes.map((n) => [n.getAttribute('aria-label'), n.dataset.route])).toEqual([['Output of Plan, goes to the next step', 'plan:any']]);
		expect(cell('plan').queryByTestId('outcome')).toBeNull();
		await fireEvent.click(nodes[0]);
		await fireEvent.click(cell('plan').getByRole('menuitemradio', { name: 'End' }));
		expect(onthen).toHaveBeenCalledExactlyOnceWith('plan', null, 'end');
	});

	it('draws a node per named output, centred under it, and the own route as the built-in "Other" node', async () => {
		graph(flow());
		const review = cell('review');
		expect(review.getAllByTestId('output-node').map((n) => n.getAttribute('aria-label'))).toEqual([
			'Output Approve, goes to Ship',
			'Output Again, goes back to Plan',
			'Output Stop, ends the run',
			'Output Later, goes to the next step',
			'Other output of Review, goes to the next step'
		]);
		// IMM-3273: Other is always there beside named outputs, going to Next, with no remove control.
		const own = review.getByTestId('other-output');
		expect(within(own).getByTestId('output-node').getAttribute('aria-label')).toBe('Other output of Review, goes to the next step');
		expect(own.getAttribute('title')).toBe('Other: when the agent picks none of the named outputs');
		expect(document.getElementById(within(own).getByTestId('output-node').getAttribute('aria-describedby')!)!.textContent).toBe('Other: when the agent picks none of the named outputs');
		expect(within(own).queryByRole('button', { name: /remove|delete/i })).toBeNull();
		expect(review.queryByRole('button', { name: 'Route other answers of Review' })).toBeNull();
		cleanup();

		const f = flow();
		f.rows[1].steps[0] = { ...f.rows[1].steps[0], then: { loop: 'plan' } };
		graph(f);
		const other = cell('review').getByTestId('other-output');
		expect(other.textContent).toContain('Other');
		expect(within(other).getByTestId('output-node').getAttribute('aria-label')).toBe('Other output of Review, goes back to Plan');
	});

	it('routes the always-present "Other" node like any output', async () => {
		const { onthen } = graph(flow());
		const node = within(cell('review').getByTestId('other-output')).getByTestId('output-node');
		expect(node.getAttribute('aria-label')).toBe('Other output of Review, goes to the next step');
		// Review is a plain row's only step, so its own route may take any target.
		await fireEvent.click(node);
		await fireEvent.click(cell('review').getByRole('menuitemradio', { name: 'End' }));
		expect(onthen).toHaveBeenCalledExactlyOnceWith('review', null, 'end');
	});

	/** IMM-3250: Plan, then a last step in a Repeat until its first answer; Ship after the Repeat. */
	const repeated = (last: StepNode): Flow => ({
		rows: [
			{ id: 'row-1', steps: [node('plan'), last], repeat: { untilOutcomeId: last.outcomes[0]?.id ?? null } },
			{ id: 'row-2', steps: [node('ship')] }
		]
	});
	const routes = (id: string) => cell(id).getAllByTestId('output-node').map((n) => [n.getAttribute('aria-label'), n.dataset.thenKind, n.getAttribute('aria-haspopup')]);

	it('on a prompt step last in a Repeat: the until leaves, the other outputs go back to the first step, with no menu', async () => {
		graph(repeated(node('review', [out('o-done', 'Done'), out('o-again', 'Try again')])));
		expect(routes('review')).toEqual([
			['Output Done, leaves the Repeat', 'exit', null],
			['Output Try again, goes back to Plan', 'back', null]
		]);
		await fireEvent.click(cell('review').getAllByTestId('output-node')[1]);
		expect(screen.queryByRole('menu')).toBeNull();
		// A step before the last goes on to the next one in the Repeat.
		expect(routes('plan')).toEqual([['Output of Plan, goes to the next step', 'next', null]]);
		cleanup();

		// A Repeat's only step, no answers yet: its implicit output goes round.
		graph({ rows: [{ id: 'row-1', steps: [node('solo')], repeat: { untilOutcomeId: null } }] });
		expect(routes('solo')).toEqual([['Output of Solo, goes back to Solo', 'back', null]]);
	});

	it('on a gate last in a Repeat: the until answer leaves, the other answers go back, with no menu', async () => {
		graph(repeated({ ...node('check', [out('g-ok', 'Approve'), out('g-no', 'Request changes')]), kind: 'approval' }));
		expect(routes('check')).toEqual([
			['Output Approve, leaves the Repeat', 'exit', null],
			['Output Request changes, goes back to Plan', 'back', null]
		]);
		expect(cell('check').queryByTestId('gate-continues')).toBeNull();
	});

	it('on a Workflow step last in a Repeat: the until answer leaves, the other answers go back, with no menu', async () => {
		graph(repeated({ ...node('call', [out('w-ok', 'Shipped'), out('w-no', 'Failed')]), kind: 'workflow', callWorkflowId: null, inputMap: {} }));
		expect(routes('call')).toEqual([
			['Output Shipped, leaves the Repeat', 'exit', null],
			['Output Failed, goes back to Plan', 'back', null]
		]);
	});

	it('shows the "other" node of a Workflow step with answers whose Any loops back', () => {
		const f = flow();
		f.rows[1].steps[0] = { ...node('call', [out('w-ok', 'Shipped')], { loop: 'plan' }), kind: 'workflow', callWorkflowId: null, inputMap: {} };
		graph(f);
		const other = cell('call').getByTestId('other-output');
		expect(within(other).getByTestId('output-node').getAttribute('aria-label')).toBe('Other output of Call, goes back to Plan');
	});

	it('gives a gate no Any node or connector, even with a stored Any exit', async () => {
		const f = flow();
		f.rows[1].steps[0] = { ...f.rows[1].steps[0], kind: 'approval', then: 'end' };
		graph(f);
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		expect(drawn().some((x) => x.dataset.branch === 'review:any')).toBe(false);
		expect(cell('review').queryByTestId('other-output')).toBeNull();
			});

	it('gives a step in a parallel group nodes with no menu: they always go on', () => {
		graph({ rows: [{ id: 'row-1', mode: 'parallel', steps: [node('a'), node('b')] }, { id: 'row-2', steps: [node('c')] }] });
		const a = cell('a').getByTestId('output-node');
		expect(a.getAttribute('aria-label')).toBe('Output of A, goes to the next step');
		expect(a.getAttribute('aria-haspopup')).toBeNull();
	});

	it('gives no Other node to a step in a parallel group or a Repeat, whose own route cannot be set', () => {
		graph({ rows: [{ id: 'row-1', mode: 'parallel', steps: [node('a', [out('a-1', 'Yes')]), node('b', [out('b-1', 'No')])] }, { id: 'row-2', steps: [node('c')] }] });
		expect(cell('a').queryByTestId('other-output')).toBeNull();
		expect(cell('b').queryByTestId('other-output')).toBeNull();
	});
});

describe('drawn branches (IMM-3238)', () => {
	afterEach(cleanup);

	it('draws a forward connector, a loop back and an End marker, each labelled, in lanes, and none for Next', async () => {
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		const g = drawn().map((x) => [x.dataset.branch, x.dataset.kind, x.dataset.lane, x.dataset.target ?? null, x.querySelector('text')?.textContent ?? null]);
		expect(g).toEqual([
			['review:o-ok', 'forward', '0', 'ship', 'Approve'],
			['review:o-again', 'back', '0', 'plan', 'Again'],
			// IMM-3251: End's connector reaches the End node, so its label is the output's name alone; outside Approve's lane.
			['review:o-stop', 'end', '1', null, 'Stop']
		]);
		for (const x of drawn()) {
			expect(x.querySelector('path.line')?.getAttribute('d')).toMatch(/^M/);
			expect(x.querySelector('path.head')).not.toBeNull();
		}
		// IMM-3250: each drawn branch starts at its output's node.
		expect(document.querySelectorAll('[data-testid="output-node"][data-route="review:o-ok"][data-then-kind="forward"]')).toHaveLength(1);
		expect(document.querySelector('[data-route="review:o-later"]')?.getAttribute('data-testid')).toBe('output-node');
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
		// IMM-3250: the nodes are there, saying nothing of targets they do not know, with no menu.
		const approve = screen.getByRole('button', { name: 'Output Approve' });
		expect(approve.getAttribute('aria-haspopup')).toBeNull();
	});

	it('on a phone draws no lanes, and each output node says its target as text beside it', async () => {
		graph(flow(), { phone: true });
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByTestId('branches')).toBeNull();
		expect(screen.getAllByTestId('output-target').map((t) => [t.parentElement?.querySelector('button')?.dataset.thenKind, t.textContent])).toEqual([
			['forward', '→ Ship'],
			['back', '↺ Plan'],
			['end', 'End']
		]);
	});

	it('highlights the target card while an output node or a connector is hovered', async () => {
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		const cell = (id: string) => document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!;
		expect(document.querySelector('[data-branch-target]')).toBeNull();

		const chip = screen.getByRole('button', { name: 'Output Again, goes back to Plan' });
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
		// IMM-3251: an End connector highlights the End node it reaches.
		const end = drawn().find((x) => x.dataset.branch === 'review:o-stop')!;
		await fireEvent.pointerEnter(end);
		expect(document.querySelector('[data-end=""]')!.classList.contains('branch-target')).toBe(true);
		expect(end.classList.contains('hovered')).toBe(true);
		await fireEvent.pointerLeave(end);
		expect(document.querySelector('[data-end=""]')!.classList.contains('branch-target')).toBe(false);
	});

	it('in run mode highlights the connector and the output node of the answer the latest execution chose', async () => {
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
		expect(review.getByRole('button', { name: 'Output Approve, goes to Ship, taken in the last run' }).hasAttribute('data-taken')).toBe(true);
		expect(review.getByRole('button', { name: 'Output Again, goes back to Plan' }).hasAttribute('data-taken')).toBe(false);
		// Read-only in run mode: no menu.
		expect(review.getByRole('button', { name: 'Output Approve, goes to Ship, taken in the last run' }).getAttribute('aria-haspopup')).toBeNull();
		// IMM-3251: the run did not end at End.
		expect(document.querySelector('[data-end=""]')!.hasAttribute('data-taken')).toBe(false);
	});

	it('IMM-3251: in run mode marks the End node when the latest execution took a route to it, and drags nothing', async () => {
		const f = flow();
		const ids = new Map(['plan', 'review', 'docs', 'ship'].map((id) => [id, id]));
		const snapshot = { steps: [...ids.keys()].map((id, i) => ({ id, name: id, position: i, kind: 'prompt' })), links: [] } as unknown as WorkflowRunDetail['snapshot'];
		const exec = (step: string, seq: number, answer: string) => ({ id: `x-${seq}`, seq, step_id: step, step_name: step, step_kind: 'prompt', status: 'finished', answer, error: '', branch: '', created_at: '' }) as WorkflowRunStep;
		const g = runGraph(f, (id) => ids.get(id), { status: 'finished', snapshot, steps: [exec('plan', 0, 'Any'), exec('review', 1, 'Stop')], children: [] } as unknown as WorkflowRunDetail);
		const run: GraphRun = { graph: g, now: 0, menu: createRawSnippet(() => ({ render: () => '<p>menu</p>' })) };
		const { onthen } = graph(f, { run, readonly: true });
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		expect(drawn().filter((x) => x.hasAttribute('data-taken')).map((x) => x.dataset.branch)).toEqual(['review:o-stop']);
		expect(document.querySelector('[data-end=""]')!.hasAttribute('data-taken')).toBe(true);
		const stop = document.querySelector<HTMLElement>('[data-route="review:o-stop"]')!;
		await fireEvent.pointerDown(stop, { clientX: 0, clientY: 0, button: 0, pointerType: 'mouse' });
		await fireEvent.pointerMove(document.querySelector('[data-step-id="ship"]')!, { clientX: 0, clientY: 90, buttons: 1, pointerType: 'mouse' });
		expect(screen.queryByTestId('connect-line')).toBeNull();
		expect(onthen).not.toHaveBeenCalled();
	});

	it('in run mode shows the "other" node while the latest execution took the own route to Next, so it is highlighted', async () => {
		const f = flow();
		const ids = new Map(['plan', 'review', 'docs', 'ship'].map((id) => [id, id]));
		const snapshot = { steps: [...ids.keys()].map((id, i) => ({ id, name: id, position: i, kind: 'prompt' })), links: [] } as unknown as WorkflowRunDetail['snapshot'];
		const exec = (step: string, seq: number, answer: string) => ({ id: `x-${seq}`, seq, step_id: step, step_name: step, step_kind: 'prompt', status: 'finished', answer, error: '', branch: '', created_at: '' }) as WorkflowRunStep;
		// Review finished with an answer it does not list: its own route, which goes to Next.
		const steps = [exec('plan', 0, 'Any'), exec('review', 1, 'Any')];
		const g = runGraph(f, (id) => ids.get(id), { status: 'running', snapshot, steps, children: [] } as unknown as WorkflowRunDetail);
		const run: GraphRun = { graph: g, now: 0, menu: createRawSnippet(() => ({ render: () => '<p>menu</p>' })) };
		graph(f, { run, readonly: true });
		const other = await vi.waitFor(() => within(document.querySelector<HTMLElement>('[data-step-id="review"]')!).getByTestId('other-output'));
		const n = within(other).getByTestId('output-node');
		expect(n.hasAttribute('data-taken')).toBe(true);
		expect(n.getAttribute('aria-label')).toBe('Other output of Review, goes to the next step, taken in the last run');
	});
});

/**
 * IMM-3238: connector geometry. jsdom lays nothing out, so each test gives the boxes: the graph's, each row's (by row
 * id), each card's (by step id) and each output node's (by route key, IMM-3250), in px from the graph's top left.
 */
describe('branch geometry (IMM-3238)', () => {
	type Rect = { left: number; top: number; width: number; height: number };
	const rect = (left: number, top: number, width: number, height: number): Rect => ({ left, top, width, height });
	/** IMM-3251: `ends`, each scope's End node, by scope (the top level's by ''). */
	type Layout = { width?: number; rows: Record<string, Rect>; cells: Record<string, Rect>; routes: Record<string, Rect>; ends?: Record<string, Rect> };
	let current: Layout = { rows: {}, cells: {}, routes: {} };
	let added: string[] = [];

	function layout(l: Layout) {
		current = l;
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			const el = this as HTMLElement;
			const c = current;
			const r =
				(el.classList.contains('graph') ? rect(0, 0, c.width ?? 800, 1000) : undefined) ??
				(el.dataset?.end !== undefined ? c.ends?.[el.dataset.end] : el.dataset?.route !== undefined ? c.routes[el.dataset.route] : el.dataset?.stepId !== undefined ? c.cells[el.dataset.stepId] : el.dataset?.rowId !== undefined ? c.rows[el.dataset.rowId] : undefined) ??
				rect(0, 0, 0, 0);
			return { x: r.left, y: r.top, left: r.left, top: r.top, width: r.width, height: r.height, right: r.left + r.width, bottom: r.top + r.height, toJSON: () => ({}) } as DOMRect;
		});
	}

	/** A ResizeObserver that records what it watches; `fire` runs its callback as a resize would. */
	class FakeObserver {
		static last: FakeObserver | undefined;
		watched = new Set<Element>();
		constructor(private cb: ResizeObserverCallback) {
			FakeObserver.last = this;
		}
		observe(el: Element) {
			this.watched.add(el);
		}
		unobserve(el: Element) {
			this.watched.delete(el);
		}
		disconnect() {
			this.watched.clear();
		}
		fire() {
			this.cb([], this as unknown as ResizeObserver);
		}
	}

	/** Gives every element `getAnimations`, as a browser has, returning `list()`. */
	function animations(list: () => Animation[]) {
		Object.defineProperty(Element.prototype, 'getAnimations', { configurable: true, value: list });
		added.push('getAnimations');
	}

	afterEach(() => {
		cleanup();
		vi.restoreAllMocks();
		vi.unstubAllGlobals();
		for (const k of added) delete (Element.prototype as unknown as Record<string, unknown>)[k];
		added = [];
		FakeObserver.last = undefined;
	});

	const line = (key: string) => drawn().find((x) => x.dataset.branch === key)?.querySelector('path.line')?.getAttribute('d');

	/**
	 * Plan, Review, Docs, Ship: each row 300-500 across, 60 high, 100 apart. IMM-3250: Review's three nodes side by side
	 * along its bottom edge (centres 340, 400, 460; 242-258 down, the card's bottom at 260).
	 */
	const plain = (width?: number): Layout => {
		const rows = Object.fromEntries([1, 2, 3, 4].map((i) => [`row-${i}`, rect(300, i * 100, 200, 60)]));
		return {
			width,
			rows,
			cells: { plan: rows['row-1'], review: rows['row-2'], docs: rows['row-3'], ship: rows['row-4'] },
			routes: { 'review:o-ok': rect(332, 242, 16, 16), 'review:o-again': rect(392, 242, 16, 16), 'review:o-stop': rect(452, 242, 16, 16) },
			// IMM-3251: the End node, centred under the add buttons (560-596 down).
			ends: { '': rect(360, 560, 80, 36) }
		};
	};

	it('runs a forward jump down a lane right of the scope and a loop up one left of it, into the target rows', async () => {
		layout(plain());
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		// IMM-3250: each drops from its node to below the card (2 EXIT steps, 12, clear of the next-step merge at 6), then
		// runs out past the card's edge. The target is met 20 below its row's top. Of the two leaving right, End's node is
		// nearer the edge, so it turns first (272) and the jump one SLOT lower (290), under End's node and never across its
		// line, with room for its label. The loop leaves left alone, half a SLOT lower.
		// IMM-3251: lane 0 is ROOM (12) past the scope's furthest label (Approve: 500 + 6 + 7 × 7.5, then 6), so no lane
		// crosses a label; End runs down the next lane out into the End node's side, at its middle.
		expect(line('review:o-ok')).toBe('M340 258V290H576.5V420H500');
		expect(line('review:o-again')).toBe('M400 258V281H238.5V120H300');
		expect(line('review:o-stop')).toBe('M460 258V272H586.5V578H440');
		const head = drawn().find((x) => x.dataset.branch === 'review:o-stop')!.querySelector('path.head')!;
		expect(head.getAttribute('d')).toBe('M440 578l7 -4v8z');
		// The jump's label sits just past the row's edge, over its run.
		const label = drawn().find((x) => x.dataset.branch === 'review:o-ok')!.querySelector('text.label')!;
		expect([label.getAttribute('x'), label.getAttribute('y')]).toEqual(['506', '287']);
		expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(false);
	});

	it('leaves a sequential group under its row only from a middle card, each exit at its own height', async () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('plan')] },
				{
					id: 'row-2',
					mode: 'sequential',
					steps: [node('a', [out('o-go', 'Go', { step: 'c' })]), node('b', [out('o-go', 'Go', { step: 'c' }), out('o-back', 'Back', { loop: 'plan' })])]
				},
				{ id: 'row-3', steps: [node('c')] }
			]
		};
		// The group 200-600 with 16px padding round its cards: A 216-376, B 424-584; its bottom at 200.
		layout({
			rows: { 'row-1': rect(300, 0, 200, 60), 'row-2': rect(200, 100, 400, 100), 'row-3': rect(300, 300, 200, 60) },
			cells: { plan: rect(300, 0, 200, 60), a: rect(216, 124, 160, 60), b: rect(424, 124, 160, 60), c: rect(300, 300, 200, 60) },
			// IMM-3250: the nodes along each card's bottom edge (166-182, the cards' bottoms at 184).
			routes: { 'a:o-go': rect(288, 166, 16, 16), 'b:o-go': rect(464, 166, 16, 16), 'b:o-back': rect(520, 166, 16, 16) }
		});
		graph(f);
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		// IMM-3251: a sequential group's runs all leave under its frame (200), from 2 EXIT and GROUP_DROP (4) below it.
		// A has B to its right: from its node down under the row, below B's own run (216) by a SLOT, then across to lane 0.
		expect(line('a:o-go')).toBe('M296 182V234H612V320H500');
		// B is the last card (its edge, not the row's padded one, decides): its own run first, out to its lane, the next
		// one over, and into C a step (ENTRY) below A's connector, so the two never share their last stretch.
		expect(line('b:o-go')).toBe('M472 182V216H622V328H500');
		// B's loop back has A to its left: under the row, in the next slot, so no two runs share a y.
		expect(line('b:o-back')).toBe('M528 182V252H188V20H300');
		// IMM-3251: each label just inside the frame's edge over its run (they fit short of the centre line, 400), so the
		// group, the widest row, does not push the lanes out.
		const labels = drawn().map((g) => g.querySelector('text.label')!).map((t) => [t.textContent, t.getAttribute('x'), t.getAttribute('text-anchor')]);
		expect(labels).toEqual([
			['Go', '594', 'end'],
			['Go', '594', 'end'],
			['Back', '206', 'start']
		]);
	});

	/** List, a for-each over [X, Y] (Y loops back to X), After; List skips to After. */
	const nested = (): Flow => ({
		rows: [
			{ id: 'row-1', steps: [node('list', [out('o-skip', 'Skip', { step: 'after' })])] },
			{ id: 'row-2', steps: [], forEach: { stepId: 'list', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [node('x')] }, { id: 'row-4', steps: [node('y', [out('o-again', 'Again', { loop: 'x' })])] }] } },
			{ id: 'row-5', steps: [node('after')] }
		]
	});
	const nestedLayout = (frameLeft = 150): Layout => {
		const rows = { 'row-1': rect(300, 0, 200, 60), 'row-2': rect(frameLeft, 100, 650 - frameLeft, 300), 'row-3': rect(250, 160, 300, 60), 'row-4': rect(250, 260, 300, 60), 'row-5': rect(300, 500, 200, 60) };
		return {
			rows,
			cells: { list: rows['row-1'], x: rows['row-3'], y: rows['row-4'], after: rows['row-5'] },
			routes: { 'list:o-skip': rect(392, 42, 16, 16), 'y:o-again': rect(392, 302, 16, 16) },
			ends: { '': rect(360, 640, 80, 36), 'row-2': rect(360, 340, 80, 36) }
		};
	};

	it('draws a body’s lanes inside its for-each, which makes room for them, and the outer lanes outside the frame', async () => {
		layout(nestedLayout());
		graph(nested());
		await vi.waitFor(() => expect(drawn()).toHaveLength(2));
		// The body reserves ROOM and a lane on the left for its one loop back, and (IMM-3251) its label, Again (5 × 7.5 and
		// 6); nothing on the right.
		const body = document.querySelector<HTMLElement>('[data-body="row-2"]')!;
		expect(body.style.paddingLeft).toBe('65.5px');
		expect(body.style.paddingRight).toBe('');
		// Y's loop runs 12 left of its label, inside the frame (150).
		expect(line('y:o-again')).toBe('M400 318V341H188.5V180H250');
		// List's jump runs 12 right of the for-each's frame (650), not of the body's rows.
		expect(line('list:o-skip')).toBe('M400 58V72H662V520H500');
	});

	it('draws no lanes, only targets as text by the nodes, when they would leave the graph or a body’s frame', async () => {
		layout(plain(505));
		graph(flow());
		await vi.waitFor(() => expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(true));
		expect(screen.queryByTestId('branches')).toBeNull();
		await vi.waitFor(() => expect(screen.getAllByTestId('output-target').map((t) => t.textContent)).toEqual(['→ Ship', '↺ Plan', 'End']));
		cleanup();

		// The frame's left edge (245) is inside where the body's lane would run (238).
		layout(nestedLayout(245));
		graph(nested());
		await vi.waitFor(() => expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(true));
		expect(screen.queryByTestId('branches')).toBeNull();
	});

	it('watches each row, and draws again when one is resized', async () => {
		vi.stubGlobal('ResizeObserver', FakeObserver);
		layout(plain());
		graph(flow());
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V420H500'));
		const ro = FakeObserver.last!;
		for (const row of document.querySelectorAll('[data-row-id]')) expect(ro.watched.has(row)).toBe(true);
		expect(ro.watched.has(document.querySelector('.graph')!)).toBe(true);

		// Ship's row moves down (a card above it grew taller): only a row's size changed, so the observer is what tells.
		const l = plain();
		l.rows['row-4'] = l.cells.ship = rect(300, 500, 200, 60);
		current = l;
		ro.fire();
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V520H500'));
	});

	it('draws again where the cards end up once their move animation finishes', async () => {
		let pending: Animation[] = [];
		animations(() => pending);
		layout(plain());
		const props = { flow: flow(), onthen: vi.fn(), onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() };
		const { rerender } = render(FlowGraph, props);
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V420H500'));

		// An edit starts a move: the cards still read where they were (the flip transform), until it ends.
		let finish = () => {};
		pending = [{ finished: new Promise<Animation>((r) => (finish = () => r(pending[0]))) } as Animation];
		await rerender({ ...props, flow: flow() });
		await new Promise((r) => setTimeout(r, 10));
		expect(line('review:o-ok')).toBe('M340 258V290H576.5V420H500');

		const l = plain();
		l.rows['row-4'] = l.cells.ship = rect(300, 500, 200, 60);
		current = l;
		finish();
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V520H500'));
	});

	it('IMM-3251: measures again once the move animations end when a resize, not an edit, says the layout changed', async () => {
		vi.stubGlobal('ResizeObserver', FakeObserver);
		let pending: Animation[] = [];
		animations(() => pending);
		layout(plain());
		graph(flow());
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V420H500'));
		// The list resizes while the cards move: what the resize reads is mid-move, so it is read again when they end.
		let finish = () => {};
		pending = [{ finished: new Promise<Animation>((r) => (finish = () => r(pending[0]))) } as Animation];
		const l = plain();
		l.rows['row-4'] = l.cells.ship = rect(300, 460, 200, 60);
		current = l;
		FakeObserver.last!.fire();
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V480H500'));
		const settledAt = plain();
		settledAt.rows['row-4'] = settledAt.cells.ship = rect(300, 500, 200, 60);
		current = settledAt;
		finish();
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M340 258V290H576.5V520H500'));
	});

	/**
	 * IMM-3250: Triage (Duplicate, Spam and Won't fix end), Review (Rejected ends, its own route jumps to Ship), a
	 * sequential group of Build (Blocked ends) and Docs (Skip jumps to Ship, Stop ends), then Ship.
	 */
	const crowded = (): Flow => ({
		rows: [
			{ id: 'row-1', steps: [node('triage', [out('t-bug', 'Bug'), out('t-dup', 'Duplicate', 'end'), out('t-spam', 'Spam', 'end'), out('t-wontfix', 'Won’t fix', 'end')])] },
			{ id: 'row-2', steps: [node('review', [out('v-ok', 'Approved'), out('v-no', 'Rejected', 'end')], { step: 'ship' })] },
			{ id: 'row-3', mode: 'sequential', steps: [node('build', [out('b-ok', 'Built'), out('b-blocked', 'Blocked', 'end')]), node('docs', [out('d-ok', 'Written'), out('d-skip', 'Skip', { step: 'ship' }), out('d-stop', 'Stop', 'end')])] },
			{ id: 'row-4', steps: [node('ship')] }
		]
	});
	/** Triage 300-500 (bottom 60), Review 300-500 (bottom 210), the group 200-600 (Build 216-376, Docs 424-584, bottoms 384, the row's 400), Ship 500 down. */
	const crowdedLayout = (): Layout => ({
		rows: { 'row-1': rect(300, 0, 200, 60), 'row-2': rect(300, 150, 200, 60), 'row-3': rect(200, 300, 400, 100), 'row-4': rect(300, 500, 200, 60) },
		cells: { triage: rect(300, 0, 200, 60), review: rect(300, 150, 200, 60), build: rect(216, 324, 160, 60), docs: rect(424, 324, 160, 60), ship: rect(300, 500, 200, 60) },
		routes: {
			'triage:t-dup': rect(332, 42, 16, 16),
			'triage:t-spam': rect(392, 42, 16, 16),
			'triage:t-wontfix': rect(452, 42, 16, 16),
			'review:v-no': rect(372, 192, 16, 16),
			'review:any': rect(452, 192, 16, 16),
			'build:b-blocked': rect(328, 366, 16, 16),
			'docs:d-skip': rect(472, 366, 16, 16),
			'docs:d-stop': rect(532, 366, 16, 16)
		},
		ends: { '': rect(360, 640, 80, 36) }
	});
	const labelOf = (key: string) => {
		const t = drawn().find((x) => x.dataset.branch === key)?.querySelector('text.label');
		return t ? { text: t.textContent, x: Number(t.getAttribute('x')), y: Number(t.getAttribute('y')) } : null;
	};

	it('gives every label a slot of its own, a SLOT (18) apart from any other beside the same card', async () => {
		layout(crowdedLayout());
		graph(crowded());
		await vi.waitFor(() => expect(drawn()).toHaveLength(8));
		// IMM-3251: the Ends run down the left (on the right, Docs's Stop and Build's Blocked would cross Review's Any lane).
		// Triage's three: nearest the left edge first, each run a SLOT lower (half a SLOT below where a jump's would be),
		// each label just past the row's edge over its run, out to the shared lane and down into the End node.
		expect(line('triage:t-dup')).toBe('M340 58V81H188V658H360');
		expect(line('triage:t-spam')).toBe('M400 58V99H188V658H360');
		expect(line('triage:t-wontfix')).toBe('M460 58V117H188V658H360');
		expect(['triage:t-dup', 'triage:t-spam', 'triage:t-wontfix'].map(labelOf)).toEqual([
			{ text: 'Duplicate', x: 294, y: 78 },
			{ text: 'Spam', x: 294, y: 96 },
			{ text: 'Won’t fix', x: 294, y: 114 }
		]);
		// Review's Any jump right and its Rejected End left: each side its own slot.
		expect(labelOf('review:any')).toEqual({ text: 'Other', x: 506, y: 219 });
		expect(labelOf('review:v-no')).toEqual({ text: 'Rejected', x: 294, y: 228 });
		// The group's: just inside its edges under its frame, Docs's Skip on the right, Build's Blocked and (a SLOT under
		// it) Docs's Stop on the left; none reaches the group's centre line (400).
		expect(labelOf('docs:d-skip')).toEqual({ text: 'Skip', x: 594, y: 413 });
		expect(labelOf('build:b-blocked')).toEqual({ text: 'Blocked', x: 206, y: 422 });
		expect(labelOf('docs:d-stop')).toEqual({ text: 'Stop', x: 206, y: 440 });
		// No two labels on one side of a row share a slot: any two on a side are at least a SLOT apart.
		const side = (anchor: string) => drawn().map((g) => g.querySelector('text.label')!).filter((t) => t.getAttribute('text-anchor') === anchor).map((t) => Number(t.getAttribute('y')));
		for (const ys of [side('start'), side('end')]) for (let i = 0; i < ys.length; i++) for (let j = i + 1; j < ys.length; j++) expect(Math.abs(ys[i] - ys[j])).toBeGreaterThanOrEqual(18);
	});

	it('IMM-3251: connects every End of a scope to its one End node, down one shared lane, a middle card’s End too', async () => {
		layout(crowdedLayout());
		graph(crowded());
		await vi.waitFor(() => expect(drawn()).toHaveLength(8));
		const ends = drawn().filter((g) => g.dataset.kind === 'end');
		// All six into the End node's left side at its middle (360, 658), with an arrow, each labelled with its name.
		expect(ends.map((g) => [g.dataset.branch, g.querySelector('text.label')?.textContent, g.dataset.lane, g.querySelector('path.line')?.getAttribute('d')?.endsWith('H188V658H360'), g.querySelector('path.head')?.getAttribute('d')])).toEqual([
			['triage:t-dup', 'Duplicate', '0', true, 'M360 658l-7 -4v8z'],
			['triage:t-spam', 'Spam', '0', true, 'M360 658l-7 -4v8z'],
			['triage:t-wontfix', 'Won’t fix', '0', true, 'M360 658l-7 -4v8z'],
			['review:v-no', 'Rejected', '0', true, 'M360 658l-7 -4v8z'],
			['build:b-blocked', 'Blocked', '0', true, 'M360 658l-7 -4v8z'],
			['docs:d-stop', 'Stop', '0', true, 'M360 658l-7 -4v8z']
		]);
		// Docs has Build to its left: under the row (400), a SLOT below Build's own run (425), out past the group's edge.
		expect(line('docs:d-stop')).toBe('M540 382V443H188V658H360');
		// The left lane clears the group (200) and Triage's furthest label (Duplicate, 300 - 6 - 67.5), then ROOM: 188.
		expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(false);
	});

	it('IMM-3251: keeps every label clear of every line and every card', async () => {
		layout(crowdedLayout());
		graph(crowded());
		await vi.waitFor(() => expect(drawn()).toHaveLength(8));
		// A label's box: from its anchor, 7.5 a character (the width lanes are kept clear of), 12 high above its baseline.
		type Box = { key: string; l: number; r: number; t: number; b: number };
		const labels: Box[] = drawn().map((g) => {
			const t = g.querySelector('text.label')!;
			const x = Number(t.getAttribute('x'));
			const y = Number(t.getAttribute('y'));
			const w = (t.textContent ?? '').length * 7.5;
			return t.getAttribute('text-anchor') === 'end' ? { key: g.dataset.branch!, l: x - w, r: x, t: y - 12, b: y + 2 } : { key: g.dataset.branch!, l: x, r: x + w, t: y - 12, b: y + 2 };
		});
		const l = crowdedLayout();
		const cards = Object.values(l.cells).map((c) => ({ l: c.left, r: c.left + c.width, t: c.top, b: c.top + c.height }));
		const meets = (a: { l: number; r: number; t: number; b: number }, b: { l: number; r: number; t: number; b: number }) => a.l < b.r && b.l < a.r && a.t < b.b && b.t < a.b;
		for (const a of labels) {
			for (const c of cards) expect(meets(a, c), `${a.key} on a card`).toBe(false);
			for (const b of labels) if (a !== b) expect(meets(a, b), `${a.key} on ${b.key}`).toBe(false);
			// Every line's stretches, but the label's own run (under it), drawn as thin boxes.
			for (const g of drawn()) {
				let x = 0;
				let y = 0;
				for (const [, c, v] of (g.querySelector('path.line')!.getAttribute('d') ?? '').matchAll(/([MVH])([-\d.]+(?: [-\d.]+)?)/g)) {
					const n = v.split(' ').map(Number);
					if (c === 'M') [x, y] = n;
					else if (c === 'V') {
						expect(meets(a, { l: x - 1, r: x + 1, t: Math.min(y, n[0]), b: Math.max(y, n[0]) }), `${a.key} on ${g.dataset.branch}`).toBe(false);
						y = n[0];
					} else {
						if (g.dataset.branch !== a.key) expect(meets(a, { l: Math.min(x, n[0]), r: Math.max(x, n[0]), t: y - 1, b: y + 1 }), `${a.key} on ${g.dataset.branch}`).toBe(false);
						x = n[0];
					}
				}
			}
		}
	});

	it('keeps connectors from different sources apart: their own lanes, and their own heights into a shared target', async () => {
		layout(crowdedLayout());
		graph(crowded());
		await vi.waitFor(() => expect(drawn()).toHaveLength(8));
		// Docs's Skip (the shorter span) has lane 0, Review's Any lane 1; into Ship, the inner lane enters first, a step above.
		expect(line('docs:d-skip')).toBe('M480 382V416H612V520H500');
		expect(line('review:any')).toBe('M460 208V222H622V528H500');
		// No stretch of line is shared by two connectors: no vertical at one x, or horizontal at one y, that overlap.
		type Seg = { key: string; v: boolean; at: number; a: number; z: number };
		const segs: Seg[] = [];
		for (const g of drawn()) {
			let x = 0;
			let y = 0;
			for (const [, c, v] of (g.querySelector('path.line')!.getAttribute('d') ?? '').matchAll(/([MVH])([-\d.]+(?: [-\d.]+)?)/g)) {
				const n = v.split(' ').map(Number);
				if (c === 'M') [x, y] = n;
				else if (c === 'V') segs.push({ key: g.dataset.branch!, v: true, at: x, a: Math.min(y, n[0]), z: Math.max(y, (y = n[0])) });
				else segs.push({ key: g.dataset.branch!, v: false, at: y, a: Math.min(x, n[0]), z: Math.max(x, (x = n[0])) });
			}
		}
		// IMM-3251: but a scope's Ends, which share their lane and its last stretch into the End node.
		const end = (key: string) => drawn().find((g) => g.dataset.branch === key)?.dataset.kind === 'end';
		for (const p of segs) for (const q of segs) if (p.key < q.key && p.v === q.v && p.at === q.at && !(end(p.key) && end(q.key))) expect(Math.min(p.z, q.z) <= Math.max(p.a, q.a), `${p.key} and ${q.key}`).toBe(true);
	});

	it('pushes the next row down when a row’s runs need more than the gap', async () => {
		layout(crowdedLayout());
		graph(crowded());
		await vi.waitFor(() => expect(drawn()).toHaveLength(8));
		const room = (id: string) => document.querySelector<HTMLElement>(`[data-row-id="${id}"]`)!.style.getPropertyValue('--room-above');
		// 2 EXIT (12), a SLOT per run past the first, 5 and CLEAR (13): Triage's three runs (IMM-3251: on the left, half a
		// SLOT lower) need 75.
		expect(room('row-2')).toBe('75px');
		// Review's two, one each side: 39. The group's: Build's own run left, then Docs's Stop under the row a SLOT lower,
		// all GROUP_DROP (4) lower: 61.
		expect(room('row-3')).toBe('39px');
		expect(room('row-4')).toBe('61px');
		// Ship has no exits, so the add buttons after it keep the plain gap.
		expect(document.querySelector<HTMLElement>('.add-item')!.style.getPropertyValue('--room-above')).toBe('');
		expect(room('row-1')).toBe('');
	});
});

describe('the line into the next item (IMM-3278)', () => {
	afterEach(cleanup);

	const rowEl = (id: string) => document.querySelector<HTMLElement>(`[data-row-id="${id}"]`)!;

	it('is not drawn when the step above only leads to End, and is when it goes Next', () => {
		graph({ rows: [{ id: 'row-1', steps: [node('plan', [], 'end')] }, { id: 'row-2', steps: [node('docs')] }, { id: 'row-3', steps: [node('ship')] }] });
		expect(rowEl('row-2').classList.contains('no-entry')).toBe(true);
		expect(rowEl('row-3').classList.contains('no-entry')).toBe(false);
		expect(rowEl('row-1').classList.contains('no-entry')).toBe(false);
	});

	it('is not drawn when the only output jumps to a later step', () => {
		graph({ rows: [{ id: 'row-1', steps: [node('plan', [], { step: 'ship' })] }, { id: 'row-2', steps: [node('docs')] }, { id: 'row-3', steps: [node('ship')] }] });
		expect(rowEl('row-2').classList.contains('no-entry')).toBe(true);
	});

	it('is drawn while any named output goes Next', () => {
		graph(flow());
		expect(rowEl('row-3').classList.contains('no-entry')).toBe(false);
	});

	it("is drawn while the step's own (Other) route is Next, even with every named output elsewhere", () => {
		graph({ rows: [{ id: 'row-1', steps: [node('plan', [out('a', 'Ship it', { step: 'ship' }), out('b', 'Stop', 'end')])] }, { id: 'row-2', steps: [node('docs')] }, { id: 'row-3', steps: [node('ship')] }] });
		expect(rowEl('row-2').classList.contains('no-entry')).toBe(false);
	});

	it("is not drawn when every named output and the step's own route lead elsewhere", () => {
		graph({ rows: [{ id: 'row-1', steps: [node('plan', [out('a', 'Ship it', { step: 'ship' }), out('b', 'Stop', 'end')], 'end')] }, { id: 'row-2', steps: [node('docs')] }, { id: 'row-3', steps: [node('ship')] }] });
		expect(rowEl('row-2').classList.contains('no-entry')).toBe(true);
	});

	it('is not drawn into End (or the add button) when the last step ends by a jump elsewhere', () => {
		graph({ rows: [{ id: 'row-1', steps: [node('plan')] }, { id: 'row-2', steps: [node('docs', [], { loop: 'plan' })] }] });
		expect(screen.getByTestId('flow-end').classList.contains('no-entry')).toBe(true);
		expect(document.querySelector('.add-item')!.classList.contains('no-entry')).toBe(true);
	});
});
