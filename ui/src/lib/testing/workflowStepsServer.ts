import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { AnswerInput, StepFields, WorkflowStep, WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import type { WorkflowLinksRegistry, WorkflowStepLink } from '$lib/api/workflowLinks';

type Body = Partial<StepFields> & { position?: number; group_id?: string | null };

/**
 * A fake steps and links API holding one workflow's graph (IMM-3197), with the server's rules for answers and their
 * fields (IMM-3195, docs/workflows.md): a create naming an answer is a 422; `answers` replaces the list (an entry with
 * an id keeps that answer and its condition unless one is sent, one without an id is new, one left out is removed with
 * its fields); a sent field naming an id that was never one of the step's answers is a 422; field names are unique in
 * the list as sent and answer labels unique ignoring case. As strict as the server on the rest too: at most 20 answers
 * and 20 fields, a label of 1 to 50 characters with no NUL, answer ids that are uuids and not listed twice; answer ids
 * it makes are uuids. Every write is in `calls`, and `failNext` makes the next one fail.
 */
export function workflowStepsServer(initial: WorkflowStep[] = [], initialLinks: WorkflowStepLink[] = []) {
	const steps = new Map<string, WorkflowStep>(initial.map((s) => [s.id, clone(s)]));
	let links = initialLinks.map(clone);
	let n = 0;
	const calls: [string, ...unknown[]][] = [];
	let failing: ApiError | null = null;
	const refuse = (detail: string) => new ApiError(422, 'PATCH', { detail } as ConstructorParameters<typeof ApiError>[2]);
	const write = (call: [string, ...unknown[]]) => {
		calls.push(clone(call));
		if (failing) {
			const e = failing;
			failing = null;
			throw e;
		}
	};
	const uuid = () => `00000000-0000-4000-8000-${String(++n).padStart(12, '0')}`;
	const ordered = () => [...steps.values()].sort((a, b) => a.position - b.position);
	const renumber = (order: WorkflowStep[]) => order.forEach((s, i) => (s.position = i));

	function settle(cur: WorkflowStep, body: Body): WorkflowStep {
		const before = (cur.answers ?? []).map((a) => a.id);
		let answers = cur.answers ?? [];
		if (body.answers) {
			if (body.answers.length > 20) throw refuse('a step may declare at most 20 answers');
			const labels = new Set<string>();
			const listed = new Set<string>();
			answers = body.answers.map((a: AnswerInput) => {
				const label = a.label.trim();
				const len = Array.from(label).length;
				if (len === 0 || len > 50 || label.includes('\u0000') || label.toLowerCase() === 'any' || labels.has(label.toLowerCase())) throw refuse(`answer ${label}`);
				labels.add(label.toLowerCase());
				if (a.id !== undefined) {
					if (!UUID.test(a.id)) throw refuse('an answer id is not a uuid');
					if (listed.has(a.id)) throw refuse('an answer id is listed twice');
					listed.add(a.id);
					const had = (cur.answers ?? []).find((x) => x.id === a.id);
					if (!had) throw refuse('answer id is not one of the step’s');
					return { id: a.id, label, condition: a.condition === undefined ? had.condition : (a.condition ?? '') };
				}
				return { id: uuid(), label, condition: a.condition ?? '' };
			});
		}
		const after = answers.map((a) => a.id);
		let fields: OutputField[] = cur.output_fields ?? [];
		if (body.output_fields) {
			// As the server does: the list as sent is checked, before an answer removed takes its fields.
			if (body.output_fields.length > 20) throw refuse('a step declares at most 20 output fields');
			if (new Set(body.output_fields.map((f) => f.name)).size !== body.output_fields.length) throw refuse('output field names must be unique');
			const known = new Set([...before, ...after]);
			for (const f of body.output_fields) {
				if (f.answer_id && !UUID.test(f.answer_id)) throw refuse(`output field ${f.name}: answer_id is not a uuid`);
				if (f.answer_id && !known.has(f.answer_id)) throw refuse(`output field ${f.name}: answer_id is not one of the step's answers`);
			}
			fields = body.output_fields;
		}
		fields = fields.filter((f) => !f.answer_id || after.includes(f.answer_id));
		const next = { ...cur, answers, output_fields: fields } as WorkflowStep;
		if (body.name !== undefined) next.name = body.name;
		if (body.prompt !== undefined) next.prompt = body.prompt;
		return next;
	}

	const stepsApi: WorkflowStepsRegistry = {
		async list() {
			return clone(ordered());
		},
		async create(body) {
			write(['create', body]);
			if ((body.output_fields ?? []).some((f) => f.answer_id)) throw refuse('a new step has no answers to name');
			if ((body.answers ?? []).some((a) => a.id)) throw refuse('a new step has no answer ids');
			const blank = { id: `s${++n}`, name: body.name, prompt: '', position: steps.size, kind: body.kind ?? 'prompt', answers: [], output_fields: [] } as unknown as WorkflowStep;
			const step = settle(blank, body);
			steps.set(step.id, step);
			return clone(step);
		},
		async patch(id, body) {
			write(['patch', id, body]);
			const cur = steps.get(id);
			if (!cur) throw new ApiError(404, 'PATCH');
			const step = settle(cur, body);
			steps.set(id, step);
			if (body.position !== undefined) {
				const rest = ordered().filter((s) => s.id !== id);
				renumber([...rest.slice(0, body.position), step, ...rest.slice(body.position)]);
			}
			return clone(step);
		},
		async remove(id) {
			write(['remove', id]);
			if (!steps.delete(id)) throw new ApiError(404, 'DELETE');
			links = links.filter((l) => l.from_step_id !== id && l.to_step_id !== id);
			renumber(ordered());
		},
		async setLayout() {
			throw new Error('not in this fake');
		}
	};

	const linksApi = {
		async list() {
			return { links: clone(links), validation: { ok: true, warnings: [] } };
		},
		async set(from: string, answer: string | null, to: string | null) {
			write(['link', from, answer, to]);
			const link = { id: `link-${++n}`, from_step_id: from, answer_id: answer, to_step_id: to } as WorkflowStepLink;
			links = [...links.filter((l) => !(l.from_step_id === from && l.answer_id === answer)), link];
			return clone(link);
		},
		async remove(id: string) {
			write(['unlink', id]);
			links = links.filter((l) => l.id !== id);
		}
	} as unknown as WorkflowLinksRegistry;

	return {
		steps: stepsApi,
		links: linksApi,
		calls,
		/** The graph as the server holds it now. */
		state: () => ({ steps: clone(ordered()), links: clone(links) }),
		failNext(e: ApiError = new ApiError(500, 'PATCH')) {
			failing = e;
		}
	};
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
