import { nameFromLabel, previewNames } from "$lib/api/outputFields";
import { renameInText } from "./inputs";
import {
  bodyOf,
  fieldsOf,
  isGate,
  steps as flowSteps,
  UNTITLED,
  type Flow,
  type OutputFieldDraft,
  type Row,
  type Scope,
  type StepNode,
} from "./flow";

/**
 * IMM-3234: workflow variables in the new editor. A declared output field may be promoted to a variable (IMM-3233,
 * docs/workflows.md "Variables"): any following step reads it as `{{name}}`, the field's name. Pure code, so the rules
 * are testable without a DOM. The rules are the server's (server/workflow_variables.go), in its words: a name that is
 * not reserved, not an input's, and not another step's variable (workflow-wide, bodies included); a yielding step
 * promotes nothing.
 */

/** The server's reserved names (reservedVariableNames): never a variable. */
export const RESERVED_VARIABLES = ["item", "item_index", "steps"];

/** The name a field is saved under on the server, if it has been saved (ids.fields). */
export type SavedName = (fieldId: string) => string | undefined;

/** One variable of the flow, where it comes from and where it may be read. */
export interface VariableInfo {
  name: string;
  stepId: string;
  stepTitle: string;
  fieldId: string;
  /** The field's label, as its outcome shows it. */
  label: string;
  type: OutputFieldDraft["type"];
  /** The for-each row whose body holds the promoting step, or null at the top level. */
  scope: Scope;
  /** That for-each's name, for "in For each …"; null at the top level. */
  forEach: string | null;
}

/**
 * Each field's name as a save would write it, by field id: a pinned name (IMM-3234), else the saved one, else one
 * made from its label that no other field of the step has ('' for a field with no label yet). As outputOf builds
 * them, in fieldsOf order.
 */
export function fieldNames(
  step: StepNode,
  savedName: SavedName = () => undefined,
): Map<string, string> {
  const fields = fieldsOf(step);
  const rows = fields.map((f, key) => {
    const name = f.name ?? savedName(f.id);
    return {
      key,
      name: name ?? "",
      saved: name !== undefined,
      label: f.label,
      type: "text",
      description: "",
    };
  });
  const names = previewNames(rows);
  return new Map(fields.map((f, i) => [f.id, names[i]]));
}

/** IMM-3234: every variable of the flow, in flow order (bodies right after their for-each). */
export function variablesOf(
  flow: Flow,
  savedName: SavedName = () => undefined,
): VariableInfo[] {
  const out: VariableInfo[] = [];
  const walk = (rows: Row[], scope: Scope, forEach: string | null) => {
    for (const r of rows) {
      if (r.forEach) {
        walk(bodyOf(r.forEach), r.id, r.forEach.name.trim() || "For each");
        continue;
      }
      for (const s of r.steps) {
        const names = fieldNames(s, savedName);
        for (const f of fieldsOf(s)) {
          const name = names.get(f.id) ?? "";
          if (f.variable && name !== "")
            out.push({
              name,
              stepId: s.id,
              stepTitle: s.title.trim() || UNTITLED,
              fieldId: f.id,
              label: f.label.trim() || name,
              type: f.type,
              scope,
              forEach,
            });
        }
      }
    }
  };
  walk(flow.rows, null, null);
  return out;
}

const quote = (s: string) => `"${s}"`;

/** IMM-3234: the server's words when a yielding step would promote a field. */
export const yieldsWords = (name: string) =>
  `output field ${quote(name)} cannot be a variable: a step that yields cannot promote its output fields (turn yield off, or the variable)`;

/** IMM-3234: why a yielding step's fields can't be promoted, for the disabled toggle. */
export const PROMOTE_YIELD_HINT =
  "A step that yields cannot promote its output fields: turn yield off to make a variable.";

/** IMM-3234: why a promoting step can't yield, for the disabled Yield toggle. */
export const YIELD_PROMOTE_HINT =
  "A step that promotes a variable cannot yield: turn its variable off to yield.";

/**
 * IMM-3234: why a field may not be a variable under `name`, in the server's words (checkFieldVariables and
 * checkStepVariables, server/workflow_variables.go), or ''. `inputs` are the workflow's input names. The step's other
 * variables are its own business (one step's field names are unique already).
 */
export function variableProblem(
  flow: Flow,
  inputs: Iterable<string>,
  stepId: string,
  name: string,
  savedName: SavedName = () => undefined,
): string {
  if (name === "") return "Name this field first: a variable takes its name.";
  const step = flowSteps(flow).find((s) => s.id === stepId);
  if (step?.yield) return yieldsWords(name);
  if (RESERVED_VARIABLES.includes(name))
    return `output field ${quote(name)} cannot be a variable: item, item_index and steps are reserved names`;
  if (new Set(inputs).has(name))
    return `output field ${quote(name)} cannot be a variable: the workflow has an input named ${quote(name)}`;
  const other = variablesOf(flow, savedName).find(
    (v) => v.stepId !== stepId && v.name === name,
  );
  if (other)
    return `output field ${quote(name)} cannot be a variable: step ${quote(other.stepTitle)} already promotes a variable named ${quote(name)}`;
  return "";
}

/** IMM-3234: the server's words when an input would take a variable's name (checkInputVariables), or ''. */
export function inputClash(
  flow: Flow,
  name: string,
  savedName: SavedName = () => undefined,
): string {
  const v = variablesOf(flow, savedName).find((x) => x.name === name);
  return v ? inputClashWords(name, v.stepTitle) : "";
}

/** IMM-3234: the server's words for an input named as step `stepTitle`'s variable. */
export const inputClashWords = (name: string, stepTitle: string) =>
  `input ${quote(name)} has the name of a variable that step ${quote(stepTitle)} promotes: rename one of them`;

/** IMM-3234: the name a promoted field takes from a new label: from the label, unique among the step's other fields. */
export function renamedName(
  step: StepNode,
  fieldId: string,
  label: string,
  savedName: SavedName = () => undefined,
): string {
  const names = fieldNames(step, savedName);
  const taken = new Set(
    [...names]
      .filter(([id, n]) => id !== fieldId && n !== "")
      .map(([, n]) => n),
  );
  const base = nameFromLabel(label);
  if (!taken.has(base)) return base;
  for (let i = 2; ; i++) {
    const suffix = `_${i}`;
    const n = `${base.slice(0, 40 - suffix.length)}${suffix}`;
    if (!taken.has(n)) return n;
  }
}

/** The fields of a step, gate fields and outcomes alike, through `f`. */
function mapFields(
  step: StepNode,
  f: (field: OutputFieldDraft) => OutputFieldDraft,
): StepNode {
  const outcomes = step.outcomes.map((o) => ({
    ...o,
    fields: o.fields.map(f),
  }));
  return isGate(step) || step.gateFields
    ? { ...step, outcomes, gateFields: (step.gateFields ?? []).map(f) }
    : { ...step, outcomes };
}

/**
 * IMM-3234: a step as an edit leaves it, its variables settled against the step it was: a field just promoted has its
 * name pinned (the name it would save under), and a promoted field whose label changed takes the name of its new label
 * (pinned too). Returns the step and each variable renamed, so the page can rewrite `{{old}}` in the same edit.
 */
export function settleVariables(
  before: StepNode,
  after: StepNode,
  savedName: SavedName = () => undefined,
): { step: StepNode; renames: { from: string; to: string }[] } {
  const was = new Map(fieldsOf(before).map((f) => [f.id, f]));
  const oldNames = fieldNames(before, savedName);
  const renames: { from: string; to: string }[] = [];
  let changed = false;
  const step = mapFields(after, (f) => {
    if (!f.variable) return f;
    const old = was.get(f.id);
    const oldName = oldNames.get(f.id) ?? "";
    if (!old?.variable) {
      // Just promoted: pinned at the name it shows now.
      const name = f.name ?? fieldNames(after, savedName).get(f.id) ?? "";
      if (name === "" || name === f.name) return f;
      changed = true;
      return { ...f, name };
    }
    if (old.label.trim() === f.label.trim() || f.label.trim() === "") return f;
    const name = renamedName(after, f.id, f.label, savedName);
    if (name === oldName)
      return f.name === name ? f : ((changed = true), { ...f, name });
    changed = true;
    if (oldName !== "") renames.push({ from: oldName, to: name });
    return { ...f, name };
  });
  return { step: changed ? step : after, renames };
}

/**
 * IMM-3234: the flow with a variable renamed where steps read it by its bare name: `{{from}}` in prompts and gate
 * messages and in Workflow steps' input maps, and a gate's shown output that is the name. As an input rename rewrites
 * prompts (IMM-3199). The same flow when nothing reads it.
 */
export function renameVariableInFlow(
  flow: Flow,
  from: string,
  to: string,
): Flow {
  let changed = false;
  const step = (s: StepNode): StepNode => {
    const prompt = renameInText(s.prompt, from, to);
    const map =
      s.inputMap &&
      Object.fromEntries(
        Object.entries(s.inputMap).map(([k, v]) => [
          k,
          renameInText(v, from, to),
        ]),
      );
    const mapChanged =
      !!map && Object.entries(map).some(([k, v]) => v !== s.inputMap![k]);
    const shown = s.showOutputs?.map((p) => (p.trim() === from ? to : p));
    const shownChanged =
      !!shown && shown.some((p, i) => p !== s.showOutputs![i]);
    if (prompt === s.prompt && !mapChanged && !shownChanged) return s;
    changed = true;
    return {
      ...s,
      prompt,
      ...(mapChanged ? { inputMap: map } : {}),
      ...(shownChanged ? { showOutputs: shown } : {}),
    };
  };
  const rows = (rs: Row[]): Row[] =>
    rs.map((r) => {
      const fe = r.forEach;
      const feMap =
        fe &&
        Object.fromEntries(
          Object.entries(fe.inputMap).map(([k, v]) => [
            k,
            renameInText(v, from, to),
          ]),
        );
      const feMapChanged =
        !!fe && Object.entries(feMap!).some(([k, v]) => v !== fe.inputMap[k]);
      if (feMapChanged) changed = true;
      return {
        ...r,
        steps: r.steps.map(step),
        ...(fe
          ? {
              forEach: {
                ...fe,
                ...(feMapChanged ? { inputMap: feMap! } : {}),
                ...(fe.body ? { body: rows(fe.body) } : {}),
              },
            }
          : {}),
      };
    });
  const next = rows(flow.rows);
  return changed ? { rows: next } : flow;
}

/**
 * IMM-3234: the variables a step may read: those of the steps that run before it (the visibility of stepValues: the
 * earlier steps of its own scope, then those before the for-each holding each scope around it). So a body variable
 * only inside its body (and bodies nested in it), and an outer one inside bodies too. `before` are those step ids.
 */
export function variablesBefore(
  flow: Flow,
  before: Set<string>,
  savedName: SavedName = () => undefined,
): VariableInfo[] {
  return variablesOf(flow, savedName).filter((v) => before.has(v.stepId));
}
