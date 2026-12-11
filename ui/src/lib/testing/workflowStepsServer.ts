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
 *
 * Step kinds as the server has them (IMM-3191, server/workflow_steps.go): the kind is fixed at create; only a prompt
 * (or approval) step has a prompt, and only a prompt step output fields; a for_each has no answers; only sub_workflow and
 * for_each have `call_workflow_id` (a uuid, and with `workflows` given one of them) and `input_map` (at most 20 entries,
 * input-name keys, well-formed templates of at most 2000 characters); only for_each has `list_path` (a bare
 * steps.<slug>.<path>, at most 500 characters, empty a draft) and `concurrency` other than 1 (1 to 4). A patch may not
 * send null for input_map or concurrency; null call_workflow_id or list_path clears it. Step names are unique ignoring
 * case (409).
 */
export function workflowStepsServer(initial: WorkflowStep[] = [], initialLinks: WorkflowStepLink[] = [], opts: { workflows?: string[] } = {}) {
	const steps = new Map<string, WorkflowStep>(initial.map((s) => [s.id, clone(s)]));
	let links = initialLinks.map(clone);
	let n = 0;
	const calls: [string, ...unknown[]][] = [];
	let failing: ApiError | null = null;
	const refuse = (detail: string) => new ApiError(422, 'PATCH', { detail } as ConstructorParameters<typeof ApiError>[2]);
	const clash = (detail: string) => new ApiError(409, 'PATCH', { detail } as ConstructorParameters<typeof ApiError>[2]);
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
		if (body.name !== undefined) {
			const name = body.name.trim();
			const len = Array.from(name).length;
			if (len === 0 || len > 100 || name.includes('\u0000')) throw refuse('name');
			if ([...steps.values()].some((s) => s.id !== cur.id && s.name.toLowerCase() === name.toLowerCase())) throw clash('a step with that name already exists in this workflow');
			next.name = name;
		}
		if (body.prompt !== undefined) next.prompt = body.prompt ?? '';
		// IMM-3191: the fields of sub_workflow and for_each steps.
		if (body.call_workflow_id !== undefined) {
			const id = body.call_workflow_id;
			if (id !== null && !UUID.test(id)) throw refuse('call_workflow_id must be a uuid');
			if (id !== null && opts.workflows && !opts.workflows.includes(id)) throw refuse('call_workflow_id is not a workflow of this organization');
			next.call_workflow_id = id;
		}
		if (body.input_map !== undefined) {
			if (body.input_map === null) throw refuse('input_map may be left out but not null');
			next.input_map = cleanInputMap(body.input_map, refuse);
		}
		if (body.list_path !== undefined) next.list_path = cleanListPath(body.list_path ?? '', refuse);
		if (body.concurrency !== undefined) {
			if (body.concurrency === null || body.concurrency < 1 || body.concurrency > 4) throw refuse('concurrency must be from 1 to 4');
			next.concurrency = body.concurrency;
		}
		checkKindFields(next, refuse);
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
			const kind = body.kind ?? 'prompt';
			if (!['prompt', 'join', 'sub_workflow', 'for_each', 'approval'].includes(kind)) throw refuse('kind must be one of prompt, join, sub_workflow, for_each, approval');
			const blank = {
				id: `s${++n}`,
				name: '',
				prompt: '',
				position: steps.size,
				kind,
				answers: [],
				output_fields: [],
				call_workflow_id: null,
				input_map: {},
				list_path: '',
				concurrency: 1
			} as unknown as WorkflowStep;
			const step = settle(blank, body);
			steps.set(step.id, step);
			return clone(step);
		},
		async patch(id, body) {
			write(['patch', id, body]);
			const cur = steps.get(id);
			if (!cur) throw new ApiError(404, 'PATCH');
			if (body.kind !== undefined && body.kind !== (cur.kind ?? 'prompt')) throw refuse(`a step's kind cannot change (it is ${cur.kind})`);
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

const INPUT_NAME = /^[a-z][a-z0-9_]*$/;
const PATH_KEY = /^[A-Za-z_][A-Za-z0-9_-]*$/;
const PATH_INDEX = /^[0-9]+$/;
const STEP_SLUG = /^[a-z0-9_]+$/;

/** A dotted path, every segment a key or an index (server parsePath). */
const pathOk = (p: string) => p.split('.').every((seg) => PATH_KEY.test(seg) || PATH_INDEX.test(seg));

/** What is between the braces of one expression (server parseExpression). */
function expressionOk(raw: string): boolean {
	const e = raw.trim();
	if (e === '') return false;
	if (e === 'item' || e === 'item_index') return true;
	if (e.startsWith('item.')) return pathOk(e.slice('item.'.length));
	if (e.startsWith('steps.')) {
		const rest = e.slice('steps.'.length);
		const dot = rest.indexOf('.');
		const slug = dot < 0 ? rest : rest.slice(0, dot);
		const path = dot < 0 ? '' : rest.slice(dot + 1);
		return STEP_SLUG.test(slug) && path !== '' && pathOk(path);
	}
	return INPUT_NAME.test(e) && e.length <= 40;
}

/** A well-formed template: every {{ closed, every expression one of the forms (server parseTemplate). */
function templateOk(v: string): boolean {
	let s = v;
	for (;;) {
		const open = s.indexOf('{{');
		if (open < 0) return true;
		const rest = s.slice(open + 2);
		const end = rest.indexOf('}}');
		if (end < 0 || !expressionOk(rest.slice(0, end))) return false;
		s = rest.slice(end + 2);
	}
}

/** The server's cleanInputMap. */
function cleanInputMap(m: Record<string, string>, refuse: (d: string) => ApiError): Record<string, string> {
	if (Object.keys(m).length > 20) throw refuse('input_map takes at most 20 entries');
	for (const [k, v] of Object.entries(m)) {
		if (k.length > 40 || !INPUT_NAME.test(k)) throw refuse(`input_map: ${k} is not an input name`);
		if (v.includes('\u0000') || Array.from(v).length > 2000 || !templateOk(v)) throw refuse(`input_map: the value of ${k}`);
	}
	return { ...m };
}

/** The server's cleanListPath: trimmed, empty a draft, else steps.<slug>.<path>. */
function cleanListPath(raw: string, refuse: (d: string) => ApiError): string {
	const p = raw.trim();
	if (Array.from(p).length > 500 || p.includes('\u0000')) throw refuse('list_path');
	if (p === '') return '';
	if (!p.startsWith('steps.') || !expressionOk(p)) throw refuse('list_path: the list path must look like steps.<step>.output.<field>, without braces');
	return p;
}

/** The server's checkKindFields: a field the step's kind does not have is a 422. */
function checkKindFields(s: WorkflowStep, refuse: (d: string) => ApiError): void {
	const kind = s.kind ?? 'prompt';
	const bad = (what: string) => refuse(`a ${kind} step has no ${what}`);
	if (kind !== 'prompt' && kind !== 'approval' && (s.prompt ?? '') !== '') throw bad('prompt');
	if ((kind === 'join' || kind === 'for_each') && (s.answers ?? []).length > 0) throw refuse(`a ${kind} step has no answers: it has only the implicit Any output`);
	if (kind !== 'sub_workflow' && kind !== 'for_each') {
		if (s.call_workflow_id) throw bad('called workflow');
		if (Object.keys(s.input_map ?? {}).length > 0) throw bad('input_map');
	}
	if (kind !== 'prompt' && kind !== 'approval' && (s.output_fields ?? []).length > 0) throw bad('output_fields');
	if (kind !== 'for_each') {
		if (s.list_path) throw bad('list_path');
		if ((s.concurrency ?? 1) > 1) throw bad('concurrency');
	}
}

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
