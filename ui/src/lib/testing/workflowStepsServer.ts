import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { AnswerInput, StepFields, WorkflowStep, WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import type { WorkflowLinksRegistry, WorkflowStepLink } from '$lib/api/workflowLinks';
import type { GroupColor, WorkflowGroup, WorkflowGroupsRegistry } from '$lib/api/workflowGroups';

type Body = Partial<StepFields> & { position?: number; group_id?: string | null };

/**
 * A fake steps and links API holding one workflow's graph (IMM-3197), with the server's rules for answers and their
 * fields (IMM-3195, docs/workflows.md): a create naming an answer is a 422; `answers` replaces the list (an entry with
 * an id keeps that answer and its condition unless one is sent, one without an id is new, one left out is removed with
 * its fields); a sent field naming an id that was never one of the step's answers is a 422; field names are unique in
 * the list as sent and answer labels unique ignoring case. As strict as the server on the rest too: at most 20 answers
 * and 20 fields, a label of 1 to 50 characters with no NUL, answer ids that are uuids and not listed twice; answer ids
 * it makes are uuids. Every write is in `calls`, and `failNext` makes the next one fail.
 *
 * IMM-3190: links, join steps and groups as the server holds them (server/workflow_links.go, workflow_groups.go,
 * workflow_steps.go): step names unique ignoring case (409); a kind fixed at create, a join with no prompt, answers or
 * fields (422); a position in 0 to n-1; a link's ends of this workflow and its answer of the from step (422); `add`
 * adds a target (409 if linked already, 422 past 10 links or for End beside step links), otherwise the link replaces
 * the output's; a group label of 1 to 100 characters trimmed with no NUL, at most 50 groups; `group_id` a group of
 * this workflow (422) or null; deleting a group keeps its steps, in no group. The links list carries the server's
 * `join_without_split` warning (server/workflow_graph.go), and only that one: a join with no split upstream, except a
 * start split (the join at position 0 with two or more step links from its Any).
 */
export function workflowStepsServer(initial: WorkflowStep[] = [], initialLinks: WorkflowStepLink[] = [], initialGroups: WorkflowGroup[] = []) {
	const steps = new Map<string, WorkflowStep>(initial.map((s) => [s.id, clone(s)]));
	let links = initialLinks.map(clone);
	let groups = initialGroups.map(clone);
	let n = 0;
	const calls: [string, ...unknown[]][] = [];
	let failing: ApiError | null = null;
	const refuse = (detail: string) => new ApiError(422, 'PATCH', { detail } as ConstructorParameters<typeof ApiError>[2]);
	const conflict = (detail: string) => new ApiError(409, 'POST', { detail } as ConstructorParameters<typeof ApiError>[2]);
	/** A step name the server takes: 1 to 100 characters trimmed, no other step's ignoring case (IMM-3190). */
	const checkName = (name: string, self?: string) => {
		const n = name.trim();
		if (n === '' || Array.from(n).length > 100) throw refuse('name must be 1 to 100 characters');
		if ([...steps.values()].some((s) => s.id !== self && s.name.toLowerCase() === n.toLowerCase())) throw conflict('a step with that name already exists in this workflow');
	};
	/** A join step has only Any: no prompt, answers or fields (IMM-3190). */
	const checkKind = (s: WorkflowStep) => {
		if (s.kind !== 'join') return;
		if ((s.prompt ?? '') !== '') throw refuse('a join step has no prompt');
		if ((s.answers ?? []).length > 0) throw refuse('a join step has no answers: it has only the implicit Any output');
		if ((s.output_fields ?? []).length > 0) throw refuse('a join step has no output_fields');
	};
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
			checkName(body.name);
			const blank = { id: `s${++n}`, name: body.name, prompt: '', position: steps.size, kind: body.kind ?? 'prompt', answers: [], output_fields: [] } as unknown as WorkflowStep;
			const step = settle(blank, body);
			checkKind(step);
			steps.set(step.id, step);
			return clone(step);
		},
		async patch(id, body: Body) {
			write(['patch', id, body]);
			const cur = steps.get(id);
			if (!cur) throw new ApiError(404, 'PATCH');
			if (body.kind !== undefined && body.kind !== cur.kind) throw refuse('a step kind cannot change');
			if (body.name !== undefined) checkName(body.name, id);
			if (body.position !== undefined && (body.position < 0 || body.position >= steps.size)) throw refuse('position is out of range');
			if (body.group_id && !groups.some((g) => g.id === body.group_id)) throw refuse('group_id is not a group of this workflow');
			const step = settle(cur, body);
			checkKind(step);
			if (body.group_id !== undefined) step.group_id = body.group_id;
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

	/** As validateGraph: a split is an output (Any or an answer) that reaches two or more steps; an answer with no link follows Any. */
	function joinWithoutSplit() {
		const targets = (from: string, answer: string | null) =>
			links.filter((l) => l.from_step_id === from && l.answer_id === answer && l.to_step_id !== null && steps.has(l.to_step_id)).map((l) => l.to_step_id!);
		const outputs = (s: WorkflowStep) => {
			const any = targets(s.id, null);
			const own = (s.answers ?? []).map((a) => (links.some((l) => l.from_step_id === s.id && l.answer_id === a.id) ? targets(s.id, a.id) : any));
			return [any, ...own];
		};
		const reach = (from: string) => {
			const seen = new Set([from]);
			for (const stack = [from]; stack.length > 0; )
				for (const t of outputs(steps.get(stack.pop()!)!).flat())
					if (!seen.has(t)) {
						seen.add(t);
						stack.push(t);
					}
			return seen;
		};
		const splits = ordered().flatMap((s) => outputs(s).filter((o) => o.length >= 2));
		const first = ordered()[0];
		return ordered()
			.filter((j) => j.kind === 'join')
			.filter((j) => !(j === first && targets(j.id, null).length >= 2))
			.filter((j) => !splits.some((group) => group.some((t) => reach(t).has(j.id))))
			.map((j) => ({ kind: 'join_without_split', step_id: j.id, message: `join "${j.name}" has no split upstream of it, so it waits for nothing and passes through` }));
	}

	const linksApi = {
		async list() {
			const warnings = joinWithoutSplit();
			return { links: clone(links), validation: { ok: warnings.length === 0, warnings } };
		},
		async set(from: string, answer: string | null, to: string | null, add = false) {
			write(add ? ['link', from, answer, to, true] : ['link', from, answer, to]);
			const source = steps.get(from);
			if (!source) throw refuse('from_step_id is not a step of this workflow');
			if (to !== null && !steps.has(to)) throw refuse('to_step_id is not a step of this workflow');
			if (answer !== null && !(source.answers ?? []).some((a) => a.id === answer)) throw refuse('answer_id is not an answer of the from step');
			const output = links.filter((l) => l.from_step_id === from && l.answer_id === answer);
			if (add) {
				if (output.some((l) => l.to_step_id === to)) throw conflict('the output already links to that target');
				if (output.length >= 10) throw refuse('an output may hold at most 10 links');
				if (output.length > 0 && (to === null || output.some((l) => l.to_step_id === null))) throw refuse('an End link may not share an output with step links');
			}
			const link = { id: `link-${++n}`, from_step_id: from, answer_id: answer, to_step_id: to } as WorkflowStepLink;
			links = [...(add ? links : links.filter((l) => !output.includes(l))), link];
			return clone(link);
		},
		async remove(id: string) {
			write(['unlink', id]);
			if (!links.some((l) => l.id === id)) throw new ApiError(404, 'DELETE');
			links = links.filter((l) => l.id !== id);
		}
	} as unknown as WorkflowLinksRegistry;

	const label = (l: string) => {
		const t = l.trim();
		if (t === '' || Array.from(t).length > 100 || t.includes('\u0000')) throw refuse('label must be 1 to 100 characters with no NUL character');
		return t;
	};
	const groupsApi: WorkflowGroupsRegistry = {
		async list() {
			return clone(groups);
		},
		async create(body) {
			write(['group', body]);
			if (groups.length >= 50) throw refuse('a workflow may have at most 50 groups');
			const group = { id: uuid(), label: label(body.label), color: body.color ?? ('gray' as GroupColor) } as WorkflowGroup;
			groups = [...groups, group];
			return clone(group);
		},
		async patch(id, body) {
			write(['patch group', id, body]);
			const cur = groups.find((g) => g.id === id);
			if (!cur) throw new ApiError(404, 'PATCH');
			const next = { ...cur, ...(body.label !== undefined ? { label: label(body.label) } : {}), ...(body.color ? { color: body.color } : {}) };
			groups = groups.map((g) => (g.id === id ? next : g));
			return clone(next);
		},
		async remove(id) {
			write(['ungroup', id]);
			if (!groups.some((g) => g.id === id)) throw new ApiError(404, 'DELETE');
			groups = groups.filter((g) => g.id !== id);
			for (const s of steps.values()) if (s.group_id === id) s.group_id = null;
		}
	};

	return {
		steps: stepsApi,
		links: linksApi,
		groups: groupsApi,
		calls,
		/** The graph as the server holds it now. */
		state: () => ({ steps: clone(ordered()), links: clone(links), groups: clone(groups) }),
		failNext(e: ApiError = new ApiError(500, 'PATCH')) {
			failing = e;
		}
	};
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
