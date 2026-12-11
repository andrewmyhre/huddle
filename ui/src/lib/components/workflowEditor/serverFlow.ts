import { ApiError } from '$lib/api';
import { outputsProblem, previewNames, toFields, type FieldRow, type OutputField } from '$lib/api/outputFields';
import { workflowLinkErrorText, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowStepErrorText, type StepFields, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { hasNamedOutcome, steps as flowSteps, type Flow, type OutputType, type StepNode } from './flow';

/**
 * Loading and saving the new editor's flow (IMM-3189). The server keeps steps
 * in order and links between their outputs; the editor keeps rows. For now the
 * editor draws and saves only a plain sequence: prompt steps with no declared
 * answers, each step's Any output linked to the next one. The last step's Any
 * is left unlinked, which the server treats as the end of the run (an explicit
 * End link found there on load is kept: it means the same).
 *
 * The pure parts: `fromServer` (server state to a flow, or a read-only flow
 * when it is not a sequence) and `planSave` (a flow and the last saved state to
 * a list of operations). `applyPlan` runs the operations, keeping the saved
 * state and the id maps up to date after each one, so a failure part way leaves
 * them true to the server and a retry plans only what is left.
 */

/** What the server holds, as last read or written: steps in order, and every link. */
export interface Saved {
	steps: WorkflowStep[];
	links: WorkflowStepLink[];
}

/** Editor step id to server step id, and output tab id to its saved field name (kept once saved: later steps read it). */
export interface Ids {
	steps: Map<string, string>;
	fields: Map<string, string>;
}

const FROM_SERVER: Partial<Record<OutputField['type'], OutputType>> = {
	text: 'text',
	number: 'number',
	text_list: 'list'
};
const TO_SERVER: Record<OutputType, OutputField['type']> = {
	text: 'text',
	number: 'number',
	list: 'text_list'
};

const kindOf = (s: WorkflowStep) => s.kind ?? 'prompt';
const fieldsOf = (s: WorkflowStep | undefined): OutputField[] => s?.output_fields ?? [];
const savedFieldId = (stepId: string, name: string) => `saved-${stepId}-${name}`;

/**
 * The steps in the order the new editor draws them, or null when the graph is
 * not a plain sequence: every step a prompt step with no declared answers,
 * outputs it can show and no visual group, and Any links that walk from the first step (by
 * position) through every step once, with no split, join or loop.
 */
export function chainOf(steps: WorkflowStep[], links: WorkflowStepLink[]): WorkflowStep[] | null {
	const ordered = [...steps].sort((a, b) => a.position - b.position);
	// A step in a visual group (group_id) is not drawn by the new editor yet, so it is read-only too (IMM-3189).
	const plain = (s: WorkflowStep) => kindOf(s) === 'prompt' && (s.answers ?? []).length === 0 && fieldsOf(s).every((f) => FROM_SERVER[f.type]) && !s.group_id;
	if (!ordered.every(plain)) return null;
	const byId = new Map(ordered.map((s) => [s.id, s]));
	const next = new Map<string, string | null>();
	for (const l of links) {
		if (l.answer_id || !byId.has(l.from_step_id) || next.has(l.from_step_id)) return null;
		next.set(l.from_step_id, l.to_step_id);
	}
	const chain: WorkflowStep[] = [];
	for (let at: string | null = ordered[0]?.id ?? null; at !== null; at = next.get(at) ?? null) {
		const s = byId.get(at);
		if (!s || chain.includes(s)) return null;
		chain.push(s);
	}
	return chain.length === ordered.length ? chain : null;
}

/**
 * The flow for what the server holds. `editable` is false when it is not a
 * plain sequence: the flow then shows its steps in position order, with the
 * outputs it can show, for reading only.
 */
export function fromServer(steps: WorkflowStep[], links: WorkflowStepLink[]): { flow: Flow; ids: Ids; editable: boolean } {
	const chain = chainOf(steps, links);
	const shown = chain ?? [...steps].sort((a, b) => a.position - b.position);
	const ids: Ids = { steps: new Map(), fields: new Map() };
	const rows = shown.map((s, i) => {
		ids.steps.set(s.id, s.id);
		const output = fieldsOf(s)
			.filter((f) => FROM_SERVER[f.type])
			.map((f) => {
				const id = savedFieldId(s.id, f.name);
				ids.fields.set(id, f.name);
				return { id, label: f.label, type: FROM_SERVER[f.type]! };
			});
		const step: StepNode = {
			id: s.id,
			title: s.name,
			prompt: s.prompt ?? '',
			// Its fields as the implicit outcome (IMM-3196); a step with answers is read-only and shows none of them.
			outcomes: output.length > 0 ? [{ id: `saved-${s.id}-outcome`, label: null, fields: output }] : []
		};
		return { id: `row-${i + 1}`, steps: [step] };
	});
	return { flow: { rows }, ids, editable: chain !== null };
}

/**
 * Forgets the server ids of editor steps the flow no longer has (IMM-3189).
 * Call it on every edit: a new step can reuse a deleted step's editor id
 * before the save runs, and must be created afresh, not patched onto the
 * deleted step's server row (which the next save then removes).
 */
export function forgetGone(flow: Flow, ids: Ids): void {
	const present = new Set(flowSteps(flow).map((s) => s.id));
	for (const k of [...ids.steps.keys()]) if (!present.has(k)) ids.steps.delete(k);
}

type Body = Partial<Pick<StepFields, 'name' | 'kind' | 'prompt' | 'output_fields'>>;

/** One write. Steps are named by editor id (a step created earlier in the same plan has no server id until then). */
export type Op =
	| { op: 'remove'; serverId: string }
	| {
			op: 'create';
			stepId: string;
			body: Body & { name: string };
			fieldNames: [string, string][];
	  }
	| { op: 'patch'; stepId: string; body: Body; fieldNames: [string, string][] }
	| { op: 'move'; stepId: string; position: number }
	| { op: 'link'; stepId: string; to: string }
	| { op: 'unlink'; linkId: string };

export type Plan = { ops: Op[] } | { problem: string };

export const GROUPS_NOT_SAVED = "Groups and for-each aren't saved yet";
/** Named outcomes wait for the server's answers with fields (IMM-3195, IMM-3197); only the implicit one saves (IMM-3196). */
export const OUTCOMES_NOT_SAVED = "Outcomes aren't saved yet";

/** The output declaration of a step, and each tab's field name, or a problem in the person's words. */
function outputOf(step: StepNode, saved: WorkflowStep | undefined, ids: Ids): { fields: OutputField[]; names: [string, string][] } | { problem: string } {
	// The implicit outcome's fields (IMM-3196): planSave pauses before here while a step has named outcomes.
	const drafts = step.outcomes.length === 1 && step.outcomes[0].label === null ? step.outcomes[0].fields : [];
	const savedFields = fieldsOf(saved);
	const rows: FieldRow[] = drafts.map((d, key) => {
		const name = ids.fields.get(d.id);
		const stored = name === undefined ? undefined : savedFields.find((f) => f.name === name);
		// A saved field keeps its answer (IMM-3195), as it keeps its description; a new one never gets one here.
		return {
			key,
			name: name ?? '',
			saved: name !== undefined,
			label: d.label,
			type: TO_SERVER[d.type],
			description: stored?.description ?? '',
			fields: [],
			...(stored?.answer_id ? { answer_id: stored.answer_id } : {})
		};
	});
	const problem = outputsProblem(rows);
	if (problem) return { problem };
	const names = previewNames(rows);
	return {
		fields: toFields(rows),
		names: drafts.flatMap((d, i): [string, string][] => (names[i] ? [[d.id, names[i]]] : []))
	};
}

const sameFields = (a: OutputField[], b: OutputField[]) => {
	const norm = (fs: OutputField[]) => JSON.stringify(fs.map((f) => [f.name, f.label, f.type, f.description ?? '', f.answer_id ?? '']));
	return norm(a) === norm(b);
};

/**
 * The writes that make the server hold the flow: removes, field changes,
 * creates, moves, then links, in that order (a removed step frees its name
 * before another takes it, and a create appends, so moves come after). Or a
 * problem to show instead, when the flow cannot be saved as it is.
 */
export function planSave(flow: Flow, saved: Saved, ids: Ids): Plan {
	if (flow.rows.some((r) => r.forEach || r.steps.length > 1)) return { problem: GROUPS_NOT_SAVED };
	const order = flowSteps(flow);
	if (order.some(hasNamedOutcome)) return { problem: OUTCOMES_NOT_SAVED };
	const seen = new Map<string, string>();
	for (const s of order) {
		const name = s.title.trim();
		if (name === '') return { problem: 'Give every step a name to save.' };
		const key = name.toLowerCase();
		if (seen.has(key)) return { problem: `Two steps are called “${name}”. Rename one to save.` };
		seen.set(key, name);
	}

	const byServerId = new Map(saved.steps.map((s) => [s.id, s]));
	const kept = new Set(order.map((s) => ids.steps.get(s.id)).filter((id): id is string => id !== undefined && byServerId.has(id)));
	const removes: Op[] = saved.steps.filter((s) => !kept.has(s.id)).map((s) => ({ op: 'remove', serverId: s.id }));
	const patches: Extract<Op, { op: 'patch' }>[] = [];
	const creates: Op[] = [];

	for (const s of order) {
		const serverId = ids.steps.get(s.id);
		const before = serverId ? byServerId.get(serverId) : undefined;
		const out = outputOf(s, before, ids);
		if ('problem' in out) return out;
		const name = s.title.trim();
		if (!before) {
			const body: Body & { name: string } = {
				name,
				kind: 'prompt',
				prompt: s.prompt
			};
			if (out.fields.length > 0) body.output_fields = out.fields;
			creates.push({ op: 'create', stepId: s.id, body, fieldNames: out.names });
			continue;
		}
		const body: Body = {};
		if (name !== before.name) body.name = name;
		if (s.prompt !== (before.prompt ?? '')) body.prompt = s.prompt;
		if (!sameFields(out.fields, fieldsOf(before))) body.output_fields = out.fields;
		if (Object.keys(body).length > 0) patches.push({ op: 'patch', stepId: s.id, body, fieldNames: out.names });
	}

	// The server's order once the removes and creates are done (a create appends), moved step by step into the flow's.
	const toEditor = new Map(order.flatMap((s) => (ids.steps.has(s.id) ? [[ids.steps.get(s.id)!, s.id] as const] : [])));
	const current = saved.steps.filter((s) => kept.has(s.id)).map((s) => toEditor.get(s.id)!);
	current.push(...creates.map((c) => (c as Extract<Op, { op: 'create' }>).stepId));
	const moves: Op[] = [];
	order.forEach((s, i) => {
		if (current[i] === s.id) return;
		current.splice(current.indexOf(s.id), 1);
		current.splice(i, 0, s.id);
		moves.push({ op: 'move', stepId: s.id, position: i });
	});

	// Each step's Any goes to the next row's step; the last one's is left unlinked (an End link there stays: it means the same).
	const anyLinks = saved.links.filter((l) => l.answer_id === null && kept.has(l.from_step_id) && (l.to_step_id === null || kept.has(l.to_step_id)));
	const links: Op[] = [];
	order.forEach((s, i) => {
		const serverId = ids.steps.get(s.id);
		const from = serverId && kept.has(serverId) ? anyLinks.filter((l) => l.from_step_id === serverId) : [];
		const next = order[i + 1];
		if (next) {
			const to = ids.steps.get(next.id);
			if (!(from.length === 1 && to !== undefined && from[0].to_step_id === to)) links.push({ op: 'link', stepId: s.id, to: next.id });
		} else {
			for (const l of from) if (l.to_step_id !== null) links.push({ op: 'unlink', linkId: l.id });
		}
	});

	return { ops: [...removes, ...renameOrder(patches, saved, kept, ids, seen), ...creates, ...moves, ...links] };
}

const MAX_STEP_NAME = 100;
const runes = (s: string) => Array.from(s).length;

/**
 * The patches in an order the server takes (IMM-3189). Step names are unique
 * ignoring case, so a rename to a name another kept step still holds must wait
 * until that step gives it up. Patches go in flow order, each as soon as the
 * name it takes is free; what is left is a cycle (a swap, say), broken by first
 * giving one step a temporary name no step holds, which frees its old name.
 * Removed steps are gone by then, so their names are free.
 */
function renameOrder(patches: Extract<Op, { op: 'patch' }>[], saved: Saved, kept: Set<string>, ids: Ids, wanted: Map<string, string>): Op[] {
	// Lower-cased name to the server step holding it, as the patches so far leave it.
	const held = new Map(saved.steps.filter((s) => kept.has(s.id)).map((s) => [s.name.toLowerCase(), s.id]));
	const free = (name: string, serverId: string) => (held.get(name.toLowerCase()) ?? serverId) === serverId;
	const rename = (serverId: string, from: string, to: string) => {
		if (held.get(from.toLowerCase()) === serverId) held.delete(from.toLowerCase());
		held.set(to.toLowerCase(), serverId);
	};
	const current = new Map(saved.steps.map((s) => [s.id, s.name]));
	const out: Op[] = [];
	let pending = patches;
	while (pending.length > 0) {
		const left: typeof pending = [];
		for (const p of pending) {
			const serverId = ids.steps.get(p.stepId)!;
			if (p.body.name !== undefined && !free(p.body.name, serverId)) {
				left.push(p);
				continue;
			}
			if (p.body.name !== undefined) {
				rename(serverId, current.get(serverId)!, p.body.name);
				current.set(serverId, p.body.name);
			}
			out.push(p);
		}
		if (left.length === pending.length) {
			// A cycle: park the first step on a temporary name, cut to the server's limit and unique ignoring case.
			const p = left[0];
			const serverId = ids.steps.get(p.stepId)!;
			const taken = (n: string) => held.has(n.toLowerCase()) || wanted.has(n.toLowerCase());
			let temp = '';
			for (let n = 1; temp === '' || taken(temp); n++) {
				const suffix = n === 1 ? ' (saving)' : ` (saving ${n})`;
				temp = Array.from(p.body.name!).slice(0, MAX_STEP_NAME - runes(suffix)).join('').trimEnd() + suffix;
			}
			out.push({ op: 'patch', stepId: p.stepId, body: { name: temp }, fieldNames: [] });
			rename(serverId, current.get(serverId)!, temp);
			current.set(serverId, temp);
		}
		pending = left;
	}
	return out;
}

/** A write that failed, with what to tell the person. */
export class SaveFailed extends Error {}

const gone = (e: unknown) => e instanceof ApiError && e.status === 404;

/**
 * Runs a plan's writes in order, updating `saved` and `ids` after each, and
 * stops at the first failure with a SaveFailed in the person's words. A remove
 * of something already gone counts as done.
 */
export async function applyPlan(ops: Op[], saved: Saved, ids: Ids, stepsApi: WorkflowStepsRegistry, linksApi: WorkflowLinksRegistry): Promise<void> {
	const serverId = (stepId: string) => {
		const id = ids.steps.get(stepId);
		if (!id) throw new SaveFailed('Something went wrong. Please try again.');
		return id;
	};
	const replace = (step: WorkflowStep) => (saved.steps = saved.steps.map((s) => (s.id === step.id ? step : s)));
	for (const o of ops) {
		try {
			switch (o.op) {
				case 'remove':
					try {
						await stepsApi.remove(o.serverId);
					} catch (e) {
						if (!gone(e)) throw e;
					}
					saved.steps = saved.steps.filter((s) => s.id !== o.serverId);
					saved.links = saved.links.filter((l) => l.from_step_id !== o.serverId && l.to_step_id !== o.serverId);
					for (const [k, v] of ids.steps) if (v === o.serverId) ids.steps.delete(k);
					break;
				case 'create': {
					const step = await stepsApi.create(o.body);
					saved.steps = [...saved.steps, step];
					ids.steps.set(o.stepId, step.id);
					for (const [k, v] of o.fieldNames) ids.fields.set(k, v);
					break;
				}
				case 'patch': {
					replace(await stepsApi.patch(serverId(o.stepId), o.body));
					for (const [k, v] of o.fieldNames) ids.fields.set(k, v);
					break;
				}
				case 'move': {
					const step = await stepsApi.patch(serverId(o.stepId), {
						position: o.position
					});
					const rest = saved.steps.filter((s) => s.id !== step.id);
					saved.steps = [...rest.slice(0, o.position), step, ...rest.slice(o.position)];
					break;
				}
				case 'link': {
					const from = serverId(o.stepId);
					const link = await linksApi.set(from, null, serverId(o.to));
					saved.links = [...saved.links.filter((l) => !(l.from_step_id === from && l.answer_id === null)), link];
					break;
				}
				case 'unlink':
					try {
						await linksApi.remove(o.linkId);
					} catch (e) {
						if (!gone(e)) throw e;
					}
					saved.links = saved.links.filter((l) => l.id !== o.linkId);
					break;
			}
		} catch (e) {
			if (e instanceof SaveFailed) throw e;
			throw new SaveFailed(o.op === 'link' || o.op === 'unlink' ? workflowLinkErrorText(e) : workflowStepErrorText(e));
		}
	}
}
