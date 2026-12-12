import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import type { OutputField } from '$lib/api/outputFields';
import { toRows } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { ApiError } from '$lib/api';
import Outcomes from './Outcomes.svelte';
import { steps as stepsOf, updateStep, type Flow, type Outcome, type OutputFieldDraft } from './flow';
import { conditionProblem, declarationProblem, DECLARATION_TOO_LARGE, goJSONBytes } from './fieldRules';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, fromServer, markSaved, planSave, type Ids, type Saved } from './serverFlow';

// IMM-3244: an output's answer condition in the new editor (shown, edited, cleared, checked in the server's words,
// saved in the answers patch), the fake server's condition rules, and the field-row follow-ups from PR #212.

const A1 = '00000000-0000-4000-8000-0000000000a1';
const A2 = '00000000-0000-4000-8000-0000000000a2';

const named = (id: string, label: string, condition?: string): Outcome => ({ id, label, fields: [], saved: true, ...(condition !== undefined ? { condition } : {}) });

/** Renders the outcomes with a parent that keeps what they change, as the graph does. */
function live(outcomes: Outcome[], extra: Record<string, unknown> = {}) {
	const onchange = vi.fn();
	const view = render(Outcomes, { stepTitle: 'Review', outcomes, onchange, ...extra });
	onchange.mockImplementation((next: Outcome[]) => view.rerender({ stepTitle: 'Review', outcomes: next, onchange, ...extra }));
	return onchange;
}
const last = (onchange: ReturnType<typeof vi.fn>) => onchange.mock.lastCall![0] as Outcome[];

describe('an output’s condition in the outputs (IMM-3244)', () => {
	afterEach(cleanup);

	it('shows a condition as an "if ..." line under its label, edits it on a press, and clears it when emptied', async () => {
		const onchange = live([named('o1', 'Approved', 'When it is fine'), named('o2', 'Rejected', '')]);
		const line = screen.getByTestId('condition');
		expect(line.textContent).toBe('if When it is fine');
		expect(line.getAttribute('title')).toBe('When it is fine');
		// One line per output with a condition: Rejected has none.
		expect(screen.getAllByTestId('condition')).toHaveLength(1);
		await fireEvent.click(screen.getByRole('button', { name: 'Edit when to pick Approved: When it is fine' }));
		let box = screen.getByRole('textbox', { name: 'When to pick Approved' }) as HTMLTextAreaElement;
		expect(document.activeElement).toBe(box);
		expect(box.value).toBe('When it is fine');
		await fireEvent.input(box, { target: { value: '  When it looks good\nto ship  ' } });
		// IMM-3275: Shift+Enter adds a line; Enter saves, trimmed as the server stores it.
		await fireEvent.keyDown(box, { key: 'Enter', shiftKey: true });
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(last(onchange)[0]).toEqual(named('o1', 'Approved', 'When it looks good\nto ship'));
		expect(last(onchange)[1]).toEqual(named('o2', 'Rejected', ''));

		await fireEvent.click(screen.getByRole('button', { name: /^Edit when to pick Approved/ }));
		box = screen.getByRole('textbox', { name: 'When to pick Approved' }) as HTMLTextAreaElement;
		await fireEvent.input(box, { target: { value: '   ' } });
		await fireEvent.blur(box);
		expect(last(onchange)[0].condition).toBe('');
		expect(screen.queryByTestId('condition')).toBeNull();
	});

	it('adds one from the label’s menu; Escape cancels, and leaving with no change sends nothing', async () => {
		const onchange = live([named('o1', 'Approved'), named('o2', 'Rejected', 'When broken')]);
		// Only an output with no condition offers to add one.
		expect(screen.queryByRole('button', { name: 'Add when to pick Rejected' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Add when to pick Approved' }));
		let box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		expect(document.activeElement).toBe(box);
		await fireEvent.input(box, { target: { value: 'When fine' } });
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(screen.queryByRole('textbox', { name: 'When to pick Approved' })).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Add when to pick Approved' }));
		await fireEvent.blur(screen.getByRole('textbox', { name: 'When to pick Approved' }));
		expect(onchange).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Add when to pick Approved' }));
		box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		await fireEvent.input(box, { target: { value: 'When fine' } });
		await fireEvent.blur(box);
		expect(last(onchange)[0]).toEqual(named('o1', 'Approved', 'When fine'));
		expect(screen.getByRole('button', { name: 'Edit when to pick Approved: When fine' })).toBeTruthy();
	});

	it('refuses, in the server’s words, a condition over 1000 characters or with a NUL, keeping what was typed', async () => {
		const onchange = live([named('o1', 'Approved')]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add when to pick Approved' }));
		const box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		// 1000 characters counted as code points, once trimmed, is fine.
		await fireEvent.input(box, { target: { value: ` ${'😀'.repeat(1000)} ` } });
		expect(box.getAttribute('aria-invalid')).toBe('false');
		expect(screen.queryByText(/condition must/)).toBeNull();
		await fireEvent.input(box, { target: { value: 'a'.repeat(1001) } });
		expect(box.getAttribute('aria-invalid')).toBe('true');
		expect(screen.getByRole('alert').textContent).toBe("An answer's condition must be at most 1000 characters.");
		await fireEvent.input(box, { target: { value: 'a\u0000b' } });
		expect(screen.getByRole('alert').textContent).toBe("An answer's condition must not contain a NUL character.");
		await fireEvent.blur(box);
		expect(last(onchange)[0].condition).toBe('a\u0000b');
		expect(screen.getByRole('button', { name: /^Edit when to pick Approved/ }).classList.contains('invalid')).toBe(true);
		expect(screen.getByRole('alert').textContent).toBe("An answer's condition must not contain a NUL character.");
	});

	it('shows it read-only as text, and not at all on a gate’s answers', () => {
		render(Outcomes, { stepTitle: 'Review', outcomes: [named('o1', 'Approved', 'When fine')], onchange: vi.fn(), readonly: true });
		expect(screen.getByTestId('condition').textContent).toBe('if When fine');
		expect(screen.queryByRole('button', { name: /when to pick/ })).toBeNull();
		cleanup();
		render(Outcomes, { stepTitle: 'Sign off', mode: 'answers', outcomes: [named('o1', 'Approve', 'When fine'), named('o2', 'Reject')], onchange: vi.fn() });
		expect(screen.queryByTestId('condition')).toBeNull();
		expect(screen.queryByRole('button', { name: /when to pick/ })).toBeNull();
	});

	it('conditionProblem is the server’s cleanStepAnswers check', () => {
		expect(conditionProblem('')).toBe('');
		expect(conditionProblem(`  ${'x'.repeat(1000)}\n`)).toBe('');
		expect(conditionProblem('x'.repeat(1001))).toBe("an answer's condition must be at most 1000 characters");
		expect(conditionProblem('x\u0000')).toBe("an answer's condition must not contain a NUL character");
	});
});

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null) => ({ id, from_step_id: from, to_step_id: to, answer_id: null }) as WorkflowStepLink;

type State = { flow: Flow; ids: Ids; saved: Saved };
function open(server: ReturnType<typeof workflowStepsServer>): State {
	const saved = server.state() as Saved;
	const { flow, ids, editable, reasons } = fromServer(saved.steps, saved.links);
	expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
	return { flow, ids, saved };
}
const plan = (st: State) => {
	const p = planSave(st.flow, st.saved, st.ids);
	if ('problem' in p) throw new Error(p.problem);
	return p.ops;
};
const problem = (st: State) => {
	const p = planSave(st.flow, st.saved, st.ids);
	return 'problem' in p ? p.problem : null;
};
async function saveAndReload(server: ReturnType<typeof workflowStepsServer>, st: State) {
	const ops = plan(st);
	await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups);
	st.flow = markSaved(st.flow, st.ids);
	expect(plan(st)).toEqual([]);
	const back = server.state() as Saved;
	const again = fromServer(back.steps, back.links);
	expect(again.editable).toBe(true);
	expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	return ops;
}
/** The body of the first operation of a save. */
const firstBody = (ops: ReturnType<typeof plan>) => (ops[0] as { body?: unknown }).body;
const outcomesOf = (st: State, id = 'a') => stepsOf(st.flow).find((s) => s.id === id)!.outcomes;
const setOutcomes = (st: State, fn: (os: Outcome[]) => Outcome[], id = 'a') => {
	st.flow = updateStep(st.flow, id, { outcomes: fn(outcomesOf(st, id)) });
};
const answersHeld = (server: ReturnType<typeof workflowStepsServer>, id = 'a') => (server.state() as Saved).steps.find((s) => s.id === id)!.answers;

describe('saving conditions (IMM-3244)', () => {
	const reviewed = () =>
		workflowStepsServer(
			[step('a', 0, { answers: [{ id: A1, label: 'Approved', condition: 'When it is fine' }, { id: A2, label: 'Rejected', condition: '' }] }), step('b', 1)],
			[link('l1', 'a', 'b'), link('l2', 'b', null)]
		);

	it('loads each answer with its condition, and a save with no edit writes nothing', () => {
		const st = open(reviewed());
		expect(outcomesOf(st).map((o) => [o.label, o.condition])).toEqual([
			['Approved', 'When it is fine'],
			['Rejected', '']
		]);
		expect(plan(st)).toEqual([]);
	});

	it('sends a changed condition in the answers patch by id, trimmed, and only the changed one', async () => {
		const server = reviewed();
		const st = open(server);
		setOutcomes(st, (os) => os.map((o, i) => (i === 1 ? { ...o, condition: '  When it is broken ' } : o)));
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([expect.objectContaining({ op: 'patch', stepId: 'a', body: { answers: [{ id: A1, label: 'Approved' }, { id: A2, label: 'Rejected', condition: 'When it is broken' }] } })]);
		expect(answersHeld(server)).toEqual([
			{ id: A1, label: 'Approved', condition: 'When it is fine' },
			{ id: A2, label: 'Rejected', condition: 'When it is broken' }
		]);
		// Cleared: sent as '', which the server clears.
		setOutcomes(st, (os) => os.map((o, i) => (i === 0 ? { ...o, condition: '' } : o)));
		const cleared = await saveAndReload(server, st);
		expect(firstBody(cleared)).toEqual({ answers: [{ id: A1, label: 'Approved', condition: '' }, { id: A2, label: 'Rejected' }] });
		expect(answersHeld(server)![0].condition).toBe('');
		// A rename alone sends no condition, so the server keeps it.
		setOutcomes(st, (os) => os.map((o, i) => (i === 1 ? { ...o, label: 'Broken' } : o)));
		const renamed = await saveAndReload(server, st);
		expect(firstBody(renamed)).toEqual({ answers: [{ id: A1, label: 'Approved' }, { id: A2, label: 'Broken' }] });
		expect(answersHeld(server)![1]).toEqual({ id: A2, label: 'Broken', condition: 'When it is broken' });
	});

	it('sends a new answer’s condition when it has one, and none when it has none', async () => {
		const server = reviewed();
		const st = open(server);
		setOutcomes(st, (os) => [...os, { id: 'n1', label: 'Unsure', fields: [], condition: ' When in doubt ' }, { id: 'n2', label: 'Later', fields: [] }]);
		const ops = await saveAndReload(server, st);
		expect(firstBody(ops)).toEqual({ answers: [{ id: A1, label: 'Approved' }, { id: A2, label: 'Rejected' }, { label: 'Unsure', condition: 'When in doubt' }, { label: 'Later' }] });
		expect(answersHeld(server)!.map((a) => [a.label, a.condition])).toEqual([
			['Approved', 'When it is fine'],
			['Rejected', ''],
			['Unsure', 'When in doubt'],
			['Later', '']
		]);
	});

	it('pauses saving on a condition the server refuses, in its words, naming the output', () => {
		const st = open(reviewed());
		setOutcomes(st, (os) => os.map((o, i) => (i === 0 ? { ...o, condition: 'x'.repeat(1001) } : o)));
		expect(problem(st)).toBe("Output “Approved”: an answer's condition must be at most 1000 characters.");
		setOutcomes(st, (os) => os.map((o, i) => (i === 0 ? { ...o, condition: 'a\u0000' } : o)));
		expect(problem(st)).toBe("Output “Approved”: an answer's condition must not contain a NUL character.");
		setOutcomes(st, (os) => os.map((o, i) => (i === 0 ? { ...o, condition: `${'x'.repeat(1000)}   ` } : o)));
		expect(problem(st)).toBeNull();
	});

	it('keeps a gate’s conditions, unshown, when its answers change', async () => {
		const server = workflowStepsServer(
			[step('g', 0, { kind: 'approval', prompt: 'Sign off', answers: [{ id: A1, label: 'Approve', condition: 'When it reads well' }, { id: A2, label: 'Request changes', condition: '' }] })],
			[link('l1', 'g', null)]
		);
		const st = open(server);
		expect(plan(st)).toEqual([]);
		setOutcomes(st, (os) => os.map((o, i) => (i === 0 ? { ...o, label: 'Approved' } : o)), 'g');
		const ops = await saveAndReload(server, st);
		expect(firstBody(ops)).toEqual({ answers: [{ id: A1, label: 'Approved' }, { id: A2, label: 'Request changes' }] });
		expect(answersHeld(server, 'g')![0]).toEqual({ id: A1, label: 'Approved', condition: 'When it reads well' });
	});
});

describe('the fake server’s condition and declaration rules (IMM-3244)', () => {
	const refused = async (server: ReturnType<typeof workflowStepsServer>, body: unknown) => {
		try {
			await server.steps.patch('a', body as never);
		} catch (e) {
			return (e as ApiError).problem?.detail ?? String(e);
		}
		return 'accepted';
	};

	it('trims a condition sent, clears it on null or blank, keeps it when omitted, and refuses what the server does', async () => {
		const server = workflowStepsServer([step('a', 0, { answers: [{ id: A1, label: 'Yes', condition: 'When so' }] })], []);
		expect(await refused(server, { answers: [{ id: A1, label: 'Yes', condition: 'x'.repeat(1001) }] })).toBe("an answer's condition must be at most 1000 characters");
		expect(await refused(server, { answers: [{ label: 'No', condition: 'a\u0000' }] })).toBe("an answer's condition must not contain a NUL character");
		expect(answersHeld(server)).toEqual([{ id: A1, label: 'Yes', condition: 'When so' }]);
		expect(await refused(server, { answers: [{ id: A1, label: 'Yes' }] })).toBe('accepted');
		expect(answersHeld(server)![0].condition).toBe('When so');
		expect(await refused(server, { answers: [{ id: A1, label: 'Yes', condition: `  ${'😀'.repeat(1000)}  ` }] })).toBe('accepted');
		expect(answersHeld(server)![0].condition).toBe('😀'.repeat(1000));
		expect(await refused(server, { answers: [{ id: A1, label: 'Yes', condition: null }] })).toBe('accepted');
		expect(answersHeld(server)![0].condition).toBe('');
		expect(await refused(server, { answers: [{ id: A1, label: 'Yes', condition: ' When so ' }] })).toBe('accepted');
		expect(await refused(server, { answers: [{ id: A1, label: 'Yes', condition: '   ' }] })).toBe('accepted');
		expect(answersHeld(server)![0].condition).toBe('');
	});

	it('refuses a declaration over 60000 bytes as JSON, in the server’s words', async () => {
		const server = workflowStepsServer([step('a', 0)], []);
		expect(await refused(server, { output_fields: big(7) })).toBe(DECLARATION_TOO_LARGE);
		expect(await refused(server, { output_fields: big(1) })).toBe('accepted');
	});
});

/** `n` lists of objects with 20 fields each, every description 500 characters: about 11 KB of JSON apiece. */
const big = (n: number): OutputField[] =>
	Array.from({ length: n }, (_, i) => ({
		name: `list_${i}`,
		label: `List ${i}`,
		type: 'object_list' as const,
		description: 'd'.repeat(500),
		fields: Array.from({ length: 20 }, (_, j) => ({ name: `f${j}`, label: `F ${j}`, type: 'text' as const, description: 'e'.repeat(500) }))
	}));

describe('field-row follow-ups from PR #212 (IMM-3244)', () => {
	afterEach(cleanup);

	it('pauses on a declaration over the server’s 60000 bytes, counting as Go’s json.Marshal does', () => {
		expect(goJSONBytes('é')).toBe(4);
		// Go escapes <, > and & as < and so on.
		expect(goJSONBytes('<&>')).toBe(2 + 18);
		expect(declarationProblem(toRows(big(1)))).toBeNull();
		expect(declarationProblem(toRows(big(7)))).toBe('The output declaration is too large: shorten the labels and descriptions or declare fewer fields.');
	});

	it('cuts a description at 500 code points, never splitting a character', async () => {
		const onchange = vi.fn();
		const outcomes: Outcome[] = [{ id: 'o0', label: null, fields: [{ id: 'a', label: 'Mood', type: 'text' } as OutputFieldDraft] }];
		const view = render(Outcomes, { stepTitle: 'Review', outcomes, onchange });
		onchange.mockImplementation((next: Outcome[]) => view.rerender({ stepTitle: 'Review', outcomes: next, onchange }));
		await fireEvent.click(screen.getByRole('button', { name: 'Describe Mood' }));
		const box = screen.getByRole('textbox', { name: 'Description of Mood' });
		await fireEvent.input(box, { target: { value: '😀'.repeat(501) } });
		await fireEvent.blur(box);
		const description = last(onchange)[0].fields[0].description!;
		expect(Array.from(description)).toHaveLength(500);
		expect(description).toBe('😀'.repeat(500));
	});

	it('says in a yes/no variable’s tooltip that {{name}} renders true or false', () => {
		const variables = { name: (id: string) => id, problem: () => '', blocked: '' };
		const outcomes: Outcome[] = [
			{
				id: 'o0',
				label: null,
				fields: [{ id: 'done', label: 'Done', type: 'yes_no', variable: true } as OutputFieldDraft, { id: 'note', label: 'Note', type: 'text', variable: true } as OutputFieldDraft]
			}
		];
		render(Outcomes, { stepTitle: 'Review', outcomes, onchange: vi.fn(), variables });
		const [done, note] = screen.getAllByTestId('variable-mark');
		expect(done.getAttribute('title')).toBe('Variable: later steps read it as {{done}}, which renders true or false');
		expect(note.getAttribute('title')).toBe('Variable: later steps read it as {{note}}');
		expect(within(done.closest('li')!).getByText('{{done}}')).toBeTruthy();
	});
});
