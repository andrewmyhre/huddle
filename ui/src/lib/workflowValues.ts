import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import type { Workflow, WorkflowDeclaredInput } from '$lib/api/workflows';
import type { PromptSuggestion } from '$lib/promptPlaceholders';
import { kindOf } from '$lib/workflowKinds';
import { stepSlug, TYPE_WORDS } from '$lib/api/workflowOutputs';

/**
 * The values available at a point in a workflow (IMM-3178, ADR 0005 6.1 and 5.6): the one list every picker and the
 * `{{` autocomplete read, so a value is chosen from a menu and the stored template or path is built here, never typed.
 * It mirrors the server (`server/workflow_templates.go`, `workflow_graph.go`, `workflow_foreach.go`): a step is offered
 * only when a path of links leads from it to the step being edited (the steps that can run before it), a step whose
 * name another step shares is left out (its path would be ambiguous), and a for-each's item is `item`, `item.<field>`
 * and `item_index`. The server still checks what is saved and reports a stale reference as a warning on the step.
 */

/** The type of a value. `object` is a whole output, or an item with no known fields: it is written as JSON. */
export type ValueType = 'text' | 'number' | 'yes_no' | 'text_list' | 'number_list' | 'yes_no_list' | 'object_list' | 'object' | 'one_object';

export const isListType = (t: ValueType) => t.endsWith('_list');

/**
 * IMM-3274: the picker type of a declared field, from its base type and list flag (the legacy `text_list` and
 * `object_list` read as text and object lists). A declared object is `one_object`: `object` here is a whole output.
 */
export function valueTypeOf(type: string, list?: boolean): ValueType {
	if (type === 'text_list' || type === 'object_list') return type;
	if (type === 'object') return list ? 'object_list' : 'one_object';
	return (list ? `${type}_list` : type) as ValueType;
}
export const typeWords = (t: string): string => (t === 'object' ? 'everything it returned' : (TYPE_WORDS[t] ?? t));

/** One value a field may be wired to. */
export interface ValueOption {
	/** The bare path the server stores: `issue`, `steps.assess_size.output.ids`, `item.title`, `item_index`. */
	path: string;
	/** What the menu groups it under: "Workflow inputs", a step's name, or "Current item". */
	group: string;
	label: string;
	type: ValueType;
	/** Where it comes from: an input of this workflow, a step, the current for-each item, or (IMM-3234) a workflow variable. */
	source: 'input' | 'step' | 'item' | 'variable';
	/** For a list of objects: the fields each item has, which the for-each's item offers. */
	itemFields?: { name: string; label: string; type: ValueType }[];
	/** True for a step's whole output, which is only offered where a field is not required. */
	whole?: boolean;
}

/** The text a pick writes into a template. */
export const templateOf = (o: Pick<ValueOption, 'path'>): string => `{{${o.path}}}`;

export const INPUTS_GROUP = 'Workflow inputs';
export const ITEM_GROUP = 'Current item';

/**
 * `slug`, when given, is the step's name as the server reads it in a path (IMM-3200: the new editor passes Go's
 * Unicode lowercasing); else it is `stepSlug(name)`.
 */
type StepLike = Pick<WorkflowStep, 'id' | 'name'> & Partial<Pick<WorkflowStep, 'kind' | 'output_fields' | 'call_workflow_id'>> & { slug?: string };
type LinkLike = Pick<WorkflowStepLink, 'from_step_id'> & { to_step_id?: string | null };

/**
 * The ids of the steps that can run before `selfID`: every step a path of links leads from to it. A step in a loop
 * can see its own earlier round, so it is in its own set only when it lies on a cycle. Any link counts (the server
 * decides at run time which answer is taken), so this is the superset the server can show.
 */
export function precedingStepIDs(links: LinkLike[], selfID: string): Set<string> {
	const into = new Map<string, string[]>();
	for (const l of links) {
		if (!l.to_step_id) continue;
		into.set(l.to_step_id, [...(into.get(l.to_step_id) ?? []), l.from_step_id]);
	}
	const seen = new Set<string>();
	const stack = [...(into.get(selfID) ?? [])];
	while (stack.length > 0) {
		const id = stack.pop() as string;
		if (seen.has(id)) continue;
		seen.add(id);
		stack.push(...(into.get(id) ?? []));
	}
	return seen;
}

export interface ValueContext {
	steps: StepLike[];
	links?: LinkLike[];
	/** The workflows the steps may call, for a sub-workflow step's declared outputs. */
	workflows?: Pick<Workflow, 'id' | 'outputs'>[];
	/** The workflow's own declared inputs. Left out when not given (the outputs form has none). */
	inputs?: WorkflowDeclaredInput[];
	/**
	 * The step being edited. Only the steps that can precede it are offered. Omit for "after the run": every step,
	 * as the outputs form needs. A step not yet saved has no links, so it sees the inputs alone.
	 */
	selfID?: string | null;
}

/** A step's whole path-able values: its answer, then its declared fields, the called workflow's outputs, or the counts. */
function stepValues(s: StepLike, slug: string, workflows: ValueContext['workflows']): ValueOption[] {
	const group = s.name;
	const base = (path: string, label: string, type: ValueType, extra: Partial<ValueOption> = {}): ValueOption => ({ path, group, label, type, source: 'step', ...extra });
	const out: ValueOption[] = [base(`steps.${slug}.answer`, 'Answer chosen', 'text')];
	const kind = kindOf(s as { kind?: WorkflowStep['kind'] });
	if (kind === 'sub_workflow') {
		const outs = workflows?.find((w) => w.id === s.call_workflow_id)?.outputs ?? [];
		for (const o of outs) out.push(base(`steps.${slug}.output.${o.name}`, o.label, valueTypeOf(o.type, o.list), { itemFields: itemFieldsOf(o.fields) }));
		if (outs.length === 0) out.push(base(`steps.${slug}.output`, 'Everything it returned', 'object', { whole: true }));
	} else if (kind === 'for_each') {
		for (const c of ['count', 'finished', 'failed', 'skipped']) out.push(base(`steps.${slug}.output.${c}`, `Items ${c === 'count' ? 'in total' : c}`, 'number'));
	} else if (kind === 'join') {
		return [];
	} else {
		const fields = s.output_fields ?? [];
		for (const f of fields) out.push(base(`steps.${slug}.output.${f.name}`, f.label, valueTypeOf(f.type, f.list), { itemFields: itemFieldsOf(f.fields) }));
		if (fields.length === 0) out.push(base(`steps.${slug}.output`, 'Everything it returned', 'object', { whole: true }));
	}
	return out;
}

function itemFieldsOf(fields: { name: string; label: string; type: string; list?: boolean }[] | null | undefined): ValueOption['itemFields'] {
	return fields && fields.length > 0 ? fields.map((f) => ({ name: f.name, label: f.label, type: valueTypeOf(f.type, f.list) })) : undefined;
}

/** What is available at a step (or after the run), in the order a person reads: inputs, then steps in workflow order. */
export function availableValues(ctx: ValueContext): ValueOption[] {
	const out: ValueOption[] = (ctx.inputs ?? []).map((i) => ({ path: i.name, group: INPUTS_GROUP, label: i.label || i.name, type: 'text' as const, source: 'input' as const }));
	const count = new Map<string, number>();
	const slugOf = (s: StepLike) => s.slug ?? stepSlug(s.name);
	for (const s of ctx.steps) count.set(slugOf(s), (count.get(slugOf(s)) ?? 0) + 1);
	const before = ctx.selfID === undefined ? null : precedingStepIDs(ctx.links ?? [], ctx.selfID ?? '');
	for (const s of ctx.steps) {
		const slug = slugOf(s);
		if (slug === '' || (count.get(slug) ?? 0) > 1) continue;
		if (before && !before.has(s.id)) continue;
		out.push(...stepValues(s, slug, ctx.workflows));
	}
	return out;
}

/** Only the values of these types. */
export const ofTypes = (options: ValueOption[], types: ValueType[]): ValueOption[] => options.filter((o) => types.includes(o.type));
/** The lists a for-each can go over. A step's whole output is not offered: the server needs a declared list. */
export const listValues = (options: ValueOption[]): ValueOption[] => options.filter((o) => o.source === 'step' && isListType(o.type));
/** What a workflow output may be taken from: a step's answer or declared field, not a whole output and not an input. */
export const outputValues = (options: ValueOption[]): ValueOption[] => options.filter((o) => o.source === 'step' && !o.whole);

/**
 * The for-each item's values, from the list it goes over: `item` (text for a list of text, else the whole object),
 * `item.<field>` for each field of a list of objects, and `item_index`. With no list chosen yet, `item` and the index.
 */
export function itemValues(options: ValueOption[], listPath: string): ValueOption[] {
	const list = options.find((o) => o.path === listPath && isListType(o.type));
	const out: ValueOption[] = [];
	const add = (path: string, label: string, type: ValueType) => out.push({ path, group: ITEM_GROUP, label, type, source: 'item' });
	const scalar = list ? ({ text_list: 'text', number_list: 'number', yes_no_list: 'yes_no' } as const)[list.type as 'text_list'] : undefined;
	add('item', scalar ? 'The item' : 'The whole item', scalar ?? 'object');
	for (const f of list?.itemFields ?? []) add(`item.${f.name}`, f.label, f.type);
	add('item_index', 'The item’s place in the list, from 0', 'number');
	return out;
}

/** The `{{` autocomplete's entries for a list of values: the same model as the menus. */
export function suggestionsOf(options: ValueOption[]): PromptSuggestion[] {
	return options.map((o) => ({
		name: o.path,
		label: o.source === 'step' ? `${o.group}: ${o.label}` : o.label,
		kind: o.source === 'input' ? 'input' : o.source === 'variable' ? 'variable' : typeWords(o.type)
	}));
}

/** Whether `path` is one of `options`: false for a wiring whose source was renamed, removed or cannot precede the step. */
export const hasValue = (options: ValueOption[], path: string): boolean => options.some((o) => o.path === path);

/** The groups of a list of values, in order, for a menu. */
export function groupValues(options: ValueOption[]): { group: string; items: ValueOption[] }[] {
	const out: { group: string; items: ValueOption[] }[] = [];
	for (const o of options) {
		const g = out.find((x) => x.group === o.group);
		if (g) g.items.push(o);
		else out.push({ group: o.group, items: [o] });
	}
	return out;
}
