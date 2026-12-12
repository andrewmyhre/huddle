import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import type { ValueOption } from '$lib/workflowValues';
import WorkflowStepCard from './WorkflowStepCard.svelte';
import type { CalledWorkflow, ForEachCalls } from './calls';
import type { StepNode } from './flow';
import { PROMPT_HELP, type PromptHelp } from './prompts';

// IMM-3227: the Workflow step card: picker, read-as-nested preview, input mapping (required, chips, scope in a body,
// limits, leftovers), the server's warnings and its answers as outcomes.

const W1 = 'w1';
const fix: CalledWorkflow = { id: W1, name: 'Fix one issue', inputs: [{ name: 'issue', label: 'Issue', required: true }, { name: 'note', label: 'Note', required: false }] };
const one: CalledWorkflow = { id: 'w2', name: 'Triage', inputs: [{ name: 'item', label: 'Item', required: true }] };

const opt = (path: string, source: ValueOption['source'], group = source === 'input' ? 'Workflow inputs' : 'Plan'): ValueOption => ({ path, group, label: path, type: 'text', source });
const TOP: ValueOption[] = [opt('topic', 'input'), opt('steps.plan.answer', 'step')];
const BODY: ValueOption[] = [...TOP, opt('item', 'item', 'Current item'), opt('item.title', 'item', 'Current item'), opt('item_index', 'item', 'Current item')];

function calls(extra: Partial<ForEachCalls> = {}, list: CalledWorkflow[] = [fix, one]): ForEachCalls {
	return {
		workflows: vi.fn().mockResolvedValue(list),
		steps: vi.fn().mockResolvedValue(['Read the issue', 'Fix it']),
		href: (id) => `/orgs/acme/workflows/${id}/editor?parent=p1`,
		open: vi.fn().mockResolvedValue(null),
		create: vi.fn().mockResolvedValue(null),
		...extra
	};
}

const node = (extra: Partial<StepNode> = {}): StepNode => ({ id: 's1', title: 'Call', prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: null, inputMap: {}, ...extra });

function setup(step: StepNode, opts: { calls?: ForEachCalls; values?: ValueOption[]; inBody?: boolean; readonly?: boolean } = {}) {
	const onchange = vi.fn();
	const c = opts.calls ?? calls();
	const help: PromptHelp = { values: () => opts.values ?? TOP, inputCount: () => 1 };
	render(WorkflowStepCard, { props: { step, calls: c, onchange, ondelete: vi.fn(), inBody: opts.inBody, readonly: opts.readonly }, context: new Map([[PROMPT_HELP, help]]) });
	return { onchange, calls: c };
}

describe('WorkflowStepCard (IMM-3227)', () => {
	afterEach(cleanup);

	it('reads as a Workflow card in the step frame', () => {
		setup(node());
		const card = screen.getByTestId('workflow-step-card');
		expect(card.dataset.kind).toBe('workflow');
		expect(card.querySelector('.kind')!.textContent).toContain('Workflow');
		expect(card.querySelector('.kind svg')).not.toBeNull();
	});

	describe('picker', () => {
		it('picks one of the organization’s workflows, starting with nothing mapped outside a body', async () => {
			const { onchange } = setup(node());
			const list = await screen.findByRole('list', { name: 'Workflows to run' });
			await fireEvent.click(await within(list).findByRole('button', { name: 'Triage' }));
			expect(onchange).toHaveBeenCalledWith({ callWorkflowId: 'w2', inputMap: {} });
		});

		it('maps a single input to the item in a for-each body', async () => {
			const { onchange } = setup(node(), { inBody: true, values: BODY });
			await fireEvent.click(await screen.findByRole('button', { name: 'Triage' }));
			expect(onchange).toHaveBeenCalledWith({ callWorkflowId: 'w2', inputMap: { item: '{{item}}' } });
		});

		it('is searchable when the list is long', async () => {
			const many = Array.from({ length: 8 }, (_, i) => ({ id: `w${i}`, name: i === 3 ? 'Deploy' : `Flow ${i}`, inputs: [] }));
			setup(node(), { calls: calls({}, many) });
			const search = await screen.findByRole('searchbox', { name: 'Search workflows' });
			await fireEvent.input(search, { target: { value: 'dep' } });
			const list = screen.getByRole('list', { name: 'Workflows to run' });
			expect(within(list).getAllByRole('button').map((b) => b.textContent)).toEqual(['Deploy', 'New workflow…']);
		});

		it('has no search for a short list', async () => {
			setup(node());
			await screen.findByRole('button', { name: 'Triage' });
			expect(screen.queryByRole('searchbox')).toBeNull();
		});

		it('makes a new workflow for this step through the page, saying why not when it can’t', async () => {
			const c = calls({ create: vi.fn().mockResolvedValue('Name every outcome to save.') });
			setup(node(), { calls: c });
			await fireEvent.click(await screen.findByRole('button', { name: 'New workflow…' }));
			expect(c.create).toHaveBeenCalledWith('s1');
			expect((await screen.findByRole('alert')).textContent).toContain('Name every outcome to save.');
		});

		it('changes the workflow, clearing the map', async () => {
			const { onchange } = setup(node({ callWorkflowId: W1, inputMap: { issue: 'x' } }));
			await fireEvent.click(await screen.findByRole('button', { name: 'Change' }));
			expect(onchange).toHaveBeenCalledWith({ callWorkflowId: null, inputMap: {} });
		});
	});

	describe('preview', () => {
		it('shows the called workflow’s steps read only, and opens it through the page', async () => {
			const { calls: c } = setup(node({ callWorkflowId: W1, inputMap: { issue: 'x' } }));
			const steps = await screen.findByRole('list', { name: 'Steps of Fix one issue' });
			expect(within(steps).getAllByRole('listitem').map((l) => l.textContent)).toEqual(['Read the issue', 'Fix it']);
			const preview = screen.getByRole('link', { name: 'Open Fix one issue' });
			expect(preview.getAttribute('href')).toBe('/orgs/acme/workflows/w1/editor?parent=p1');
			await fireEvent.click(preview);
			expect(c.open).toHaveBeenCalledWith(W1);
		});
	});

	describe('mapping', () => {
		it('lists each declared input with its required flag, and warns of an unmapped required one as the server does', async () => {
			setup(node({ callWorkflowId: W1, inputMap: {} }));
			const mapping = await screen.findByRole('region', { name: 'Inputs' });
			await waitFor(() => expect(within(mapping).getAllByTestId('map-row').map((r) => r.dataset.input)).toEqual(['issue', 'note']));
			const [issue, note] = within(mapping).getAllByTestId('map-row');
			expect(issue.textContent).toContain('required');
			expect(note.textContent).not.toContain('required');
			expect(screen.getByTestId('call-warnings').textContent).toBe('step "Call" does not map the required input "issue" of "Fix one issue"');
		});

		it('shows a value as chips: an input, a value the step can see, and red for one it can’t', async () => {
			setup(node({ callWorkflowId: W1, inputMap: { issue: '{{topic}} {{steps.plan.answer}} {{steps.gone.answer}} {{item}}' } }));
			const row = await screen.findByRole('button', { name: /^Value of issue:/ });
			expect([...row.querySelectorAll('.chip')].map((c) => (c as HTMLElement).dataset.kind)).toEqual(['input', 'step', 'unknown', 'unknown']);
			expect(screen.queryByTestId('call-warnings')).toBeNull();
		});

		it('in a body reads the item, and offers it in the {{ list', async () => {
			const { onchange } = setup(node({ callWorkflowId: W1, inputMap: { issue: '{{item.title}}' } }), { inBody: true, values: BODY });
			const view = await screen.findByRole('button', { name: /^Value of issue:/ });
			expect((view.querySelector('.chip') as HTMLElement).dataset.kind).toBe('step');
			await fireEvent.click(screen.getByRole('button', { name: /^Value of note:/ }));
			const box = screen.getByRole('region', { name: 'Inputs' }).querySelector('textarea')!;
			await fireEvent.input(box, { target: { value: '{{', selectionStart: 2, selectionEnd: 2 } });
			box.setSelectionRange(2, 2);
			await fireEvent.input(box);
			const options = within(screen.getByRole('listbox', { name: 'Variables' })).getAllByRole('option').map((o) => o.querySelector('code')!.textContent);
			expect(options).toEqual(expect.arrayContaining(['{{item}}', '{{item.title}}', '{{item_index}}', '{{topic}}', '{{steps.plan.answer}}']));
			await fireEvent.input(box, { target: { value: 'At {{item_index}}' } });
			await fireEvent.keyDown(box, { key: 'Enter' });
			expect(onchange).toHaveBeenCalledWith({ callWorkflowId: W1, inputMap: { issue: '{{item.title}}', note: 'At {{item_index}}' } });
		});

		it('takes a cleared value out of the map, and puts an edit back on Escape', async () => {
			const { onchange } = setup(node({ callWorkflowId: W1, inputMap: { issue: 'x', note: 'y' } }));
			await fireEvent.click(await screen.findByRole('button', { name: /^Value of note:/ }));
			let box = screen.getByRole('region', { name: 'Inputs' }).querySelector('textarea')!;
			await fireEvent.input(box, { target: { value: 'z' } });
			await fireEvent.keyDown(box, { key: 'Escape' });
			expect(onchange).not.toHaveBeenCalled();
			await fireEvent.click(screen.getByRole('button', { name: /^Value of note:/ }));
			box = screen.getByRole('region', { name: 'Inputs' }).querySelector('textarea')!;
			await fireEvent.input(box, { target: { value: '' } });
			await fireEvent.keyDown(box, { key: 'Enter' });
			expect(onchange).toHaveBeenCalledWith({ callWorkflowId: W1, inputMap: { issue: 'x' } });
		});

		it('holds the server’s limits: 2000 characters, a well-formed template, 20 entries', async () => {
			const leftovers = Object.fromEntries(Array.from({ length: 19 }, (_, i) => [`old_${i}`, 'x']));
			const { onchange } = setup(node({ callWorkflowId: W1, inputMap: { issue: 'Hi {{topic', ...leftovers } }));
			// A template the server refuses is said under its value.
			expect((await screen.findAllByRole('alert')).map((a) => a.textContent)).toContain('This value has a {{ that is never closed. Close it with }}.');
			await fireEvent.click(screen.getByRole('button', { name: /^Value of note:/ }));
			const box = screen.getByRole('region', { name: 'Inputs' }).querySelector('textarea')!;
			expect(box.getAttribute('maxlength')).toBe('2000');
			// A 21st key is refused, saying why.
			await fireEvent.input(box, { target: { value: 'more' } });
			await fireEvent.keyDown(box, { key: 'Enter' });
			expect(onchange).not.toHaveBeenCalled();
			expect(screen.getByText(/maps at most 20 inputs/)).toBeTruthy();
		});

		it('shows a key the callee no longer declares as removable, with the server’s warning', async () => {
			const { onchange } = setup(node({ callWorkflowId: W1, inputMap: { issue: 'x', old: 'y' } }));
			const remove = await screen.findByRole('button', { name: 'Remove the mapping of old, no longer an input' });
			expect(screen.getByTestId('call-warnings').textContent).toBe('step "Call" maps the input "old", which "Fix one issue" does not declare');
			await fireEvent.click(remove);
			expect(onchange).toHaveBeenCalledWith({ callWorkflowId: W1, inputMap: { issue: 'x' } });
		});

		it('reads only when read-only: no picker, no remove, values as text', async () => {
			setup(node({ callWorkflowId: W1, inputMap: { issue: '{{topic}}', old: 'y' } }), { readonly: true });
			await screen.findByRole('list', { name: 'Steps of Fix one issue' });
			expect(screen.queryByRole('button', { name: /Remove/ })).toBeNull();
			expect(screen.queryByRole('button', { name: /^Value of/ })).toBeNull();
			expect(screen.queryByRole('button', { name: 'Change' })).toBeNull();
			setup(node(), { readonly: true });
			expect(screen.queryByRole('list', { name: 'Workflows to run' })).toBeNull();
		});
	});

	describe('answers', () => {
		it('shows its answers as outcomes, and adds the first one', async () => {
			const { onchange } = setup(node({ callWorkflowId: W1, inputMap: { issue: 'x' } }));
			await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Call' }));
			const [change, unnamed] = onchange.mock.calls.at(-1)!;
			expect(change.outcomes).toHaveLength(1);
			expect(change.outcomes[0].label).toBe('');
			expect(unnamed).toBe('add');
			cleanup();
			setup(node({ callWorkflowId: W1, inputMap: { issue: 'x' }, outcomes: [{ id: 'a1', label: 'Passed', fields: [], saved: true }] }));
			const answers = screen.getByRole('region', { name: 'Answers of Call' });
			expect(within(answers).getByRole('group', { name: 'Answer Passed' }).textContent).toContain('→');
			// A Workflow step may drop its last answer, unlike a gate.
			expect(within(answers).getByRole('button', { name: 'Remove answer Passed' })).toBeTruthy();
		});
	});
});
