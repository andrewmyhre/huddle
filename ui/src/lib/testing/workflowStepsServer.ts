import { ApiError } from '$lib/api';
import { MAX_BODY_DEPTH } from '$lib/components/workflowEditor/flow';
import { conditionProblem, DECLARATION_TOO_LARGE, goJSONBytes, MAX_DECLARATION_BYTES } from '$lib/components/workflowEditor/fieldRules';
import { splitType, type OutputField } from '$lib/api/outputFields';
import { overrideBounds, parseQuantity, type ResourceLimits } from '$lib/api/resourceLimits';
import type { AnswerInput, StepFields, WorkflowStep, WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import type { WorkflowLinksRegistry, WorkflowStepLink } from '$lib/api/workflowLinks';
import type { GroupColor, WorkflowGroup, WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
import type { Workflow, WorkflowDeclaredInput, WorkflowDeclaredInputIn, WorkflowDeclaredOutput, WorkflowDeclaredOutputIn, WorkflowSectionIn, WorkflowsRegistry } from '$lib/api/workflows';
import type { WorkflowRunDetail, WorkflowRunsRegistry } from '$lib/api/workflowRuns';

/** IMM-3259: the section palette (the server's sectionColors, IMM-3258). */
const SECTION_COLORS = ['gray', 'blue', 'green', 'amber', 'red', 'orange', 'purple', 'teal', 'pink'];

/** The server's default group colour token, not a CSS colour (IMM-3190, server/workflow_groups.go defaultGroupColor). */
const DEFAULT_GROUP_TOKEN = 'gray' as GroupColor;

type Body = Partial<StepFields> & { position?: number; group_id?: string | null; replace_body?: boolean; expect_body?: string[] };

/**
 * A fake steps and links API holding one workflow's graph (IMM-3197), with the server's rules for answers and their
 * fields (IMM-3195, docs/workflows.md): a create naming an answer is a 422; `answers` replaces the list (an entry with
 * an id keeps that answer and its condition unless one is sent, one without an id is new, one left out is removed with
 * its fields); a sent field naming an id that was never one of the step's answers is a 422; field names are unique in
 * the list as sent and answer labels unique ignoring case. As strict as the server on the rest too: at most 20 answers
 * and 20 fields, a label of 1 to 50 characters with no NUL, answer ids that are uuids and not listed twice; answer ids
 * it makes are uuids. IMM-3244: a condition at most 1000 characters once trimmed with no NUL, and a declaration of at
 * most 60000 bytes as JSON. Every write is in `calls`, and `failNext` makes the next one fail (IMM-3199: or the next of one kind, such as `patch`).
 *
 * IMM-3190: links, join steps and groups as the server holds them (server/workflow_links.go, workflow_groups.go,
 * workflow_steps.go): step names unique ignoring case (409); a kind fixed at create, a join with no prompt, answers or
 * fields (422); a position in 0 to n-1; a link's ends of this workflow and its answer of the from step (422); `add`
 * adds a target (409 if linked already, 422 past 10 links or for End beside step links), otherwise the link replaces
 * the output's; a group label of 1 to 100 characters trimmed with no NUL, at most 50 groups; `group_id` a group of
 * this workflow (422) or null; deleting a group keeps its steps, in no group. The links list carries the server's
 * `unreachable`, `no_exit` and `join_without_split` warnings (server/workflow_graph.go, IMM-3194), and no others: a join with no split upstream, except a
 * start split (the join at position 0 with two or more step links from its Any).
 *
 * Step kinds as the server has them (IMM-3191, server/workflow_steps.go): the kind is fixed at create; only a prompt
 * (or approval) step has a prompt, and only a prompt step output fields; a for_each has no answers; only sub_workflow and
 * for_each have `call_workflow_id` (a uuid, and with `workflows` given one of them) and `input_map` (at most 20 entries,
 * input-name keys, well-formed templates of at most 2000 characters); only for_each has `list_path` (a bare
 * steps.<slug>.<path>, at most 500 characters, empty a draft) and `concurrency` other than 1 (1 to 4). A patch may not
 * send null for input_map or concurrency; null call_workflow_id or list_path clears it. Step names are unique ignoring
 * case (409). A join's `join_rule` (IMM-3193) is all_succeed, all_finish or first, empty the default; null, another
 * value, or a rule other than all_succeed on another kind is a 422.
 *
 * IMM-3199: with `opts.workflow`, the workflow itself, read and patched (`workflow`): a PATCH's `inputs` is the whole new
 * list, checked as server/workflow_inputs.go does (at most 20; a name `[a-z][a-z0-9_]*` of at most 40, unique; a label
 * of 1 to 100 characters once trimmed, stored trimmed; a description of at most 500; no NUL), else a 422 and nothing
 * changes. Omitted keeps the list, null is a 422. Its writes are in `calls` as ['workflow', body].
 * Loops (IMM-3194): a link may go back to an earlier step or to its own step, as on the server; an answer link is that
 * answer's own output, End included, and removing the answer removes its links.
 *
 * IMM-3212: `runs`, a project's runs of this workflow (server/workflow_runs.go): `start` is a 422, in the server's
 * order and words, for no steps or a no_exit loop, then for each given key in sorted order a NUL, an input the
 * workflow does not declare or a value over 10000 characters, then every required input missing or blank in one
 * message; else a pending run; `cancel` of a live run
 * (pending, running, waiting) cancels it, of an ended one is a 409. Starts and cancels are in `calls` as
 * ['run-start', workflowID, inputs] and ['run-cancel', runID]; `setRunStatus` moves a run as the engine would.
 * IMM-3236: `start` takes `opts.permissionMode` as server/workflow_runs.go checkRunPermissionMode does (a 422 in its words
 * for a mode other than ask, accept_edits or auto, before the inputs); the run reads it as `permission_mode`, null when
 * absent (inherit), and a start naming one is in `calls` as ['run-start', workflowID, inputs, mode].
 * IMM-3242: an empty mode is the project default, as on the server (the run reads null). With
 * `opts.canCreatePermissionRules` false, a start in accept_edits or auto is the server's 403, in its words, before the
 * inputs; it defaults to true.
 * IMM-3230: approval steps as server/workflow_gates.go checks them: at least one answer (422 on a create or patch that
 * leaves none), no field called comment and no field naming an answer, and `show_outputs` (theirs alone) at most 10
 * paths, each steps.<step>.output or a field of it, none twice (null is none on a create, a 422 on a patch); a gate's
 * message is a well-formed template on every create and patch (server checkMessage, in its words).
 * IMM-3213: a started run carries the snapshot of the graph as it is then (its steps by position, and its links), and
 * `advanceRun` sets its status, executions and child runs as the engine would. `answerGate` answers a waiting gate (the
 * execution finishes with that answer and the run goes back to running), and is a 409 for a gate that is not waiting
 * or a run that has ended; answers are in `calls` as ['run-answer', runID, executionID, body].
 * IMM-3229: a snapshot holds the top-level steps and links, each for_each with body steps carrying them as `body` (ADR
 * 0006 4), and `startItemRun` starts an item's child run of such a for-each, whose snapshot is that body.
 * IMM-3225: for-each bodies as server/workflow_steps.go checkStepScope and workflow_links.go checkLinkEnds hold them
 * (IMM-3217), in the server's words, every refusal a 422: `parent_step_id` on create (omitted or empty is the top level)
 * and on patch (omitted keeps, null moves to the top level) must name a for_each of this workflow with no called
 * workflow, and not the step or a step of its own body; a for_each with body steps can't get a called workflow; a
 * group's members share a scope. A move to another scope drops the step's links that now cross scopes; a link joins
 * steps of one scope; removing a step removes its body, at any depth, with their links. Ids are not checked as uuids.
 * The first top-level step is the start for `unreachable`.
 * IMM-3222: `yield` as the server holds it (checkStepScope): only a step in a for-each body may yield, of any kind; on
 * create and patch a step that would be at the top level with yield true is a 422 in the server's words, so a move to
 * the top level must send yield false with it. Omitted keeps (false on create); null is a 422 on a patch.
 * IMM-3240: bodies nest at most 4 deep (MAX_BODY_DEPTH), as checkStepScope holds it: a create or move that would put the
 * step, or the deepest step of its own body, deeper is a 422 in the server's words, unless the step is that deep already.
 * IMM-3234: variables as server/workflow_variables.go holds them (IMM-3233), each a 422 in its words: a promoted field
 * (`variable: true`) is not item, item_index or steps, not the name of an input, and not promoted by another step
 * (bodies included); a yielding step promotes nothing, on create and patch alike. A workflow PATCH adding an input with
 * a variable's name is a 422. A gate's shown output and a for-each's list path may be a variable's bare name.
 * IMM-3239: `replace_body` on a for_each's patch with a non-null `call_workflow_id` deletes its body (at any depth, with
 * their links) and then makes the rest of the change, all or nothing; the server's 422s without a callee or on another
 * kind. A position is then a place in the list without the body. It needs `expect_body` (422 without), and is a 409
 * with nothing changed when the for_each's direct body steps are not exactly those ids (in any order).
 * IMM-3243: a step's skill and profile as server/workflow_steps.go takes them (trimmed; a name that is not 1 to 64
 * lowercase letters, digits and single hyphens is a 422 in its words) and its pod limits as checkResources does, each
 * a 422 in its words: a quantity above zero, memory at most 8Gi and cpu at most 4; then each field at most the install's
 * overrideBounds (the larger of the image's value, the driver's default when unset, and the ceiling's), and a request no
 * more than the step's memory limit or, with none, that bound. `opts.resourceBounds` is the install's `image` and
 * `ceiling`; both default to unset, a bare install: memory limit at most 2Gi, request at most 512Mi, cpu at most 2.
 * Only a prompt step has any. A step with both a skill and a profile saves, as on the server: it is its run that fails.
 * IMM-3246: a workflow PATCH's `outputs` as server/workflow_outputs.go cleanWorkflowOutputs checks them, in its words,
 * each a 422 with nothing changed: the whole new list (omitted keeps, null is a 422, [] clears), at most 20, a name of
 * an input's form, unique, a label of 1 to 100 characters once trimmed, a description of at most 500, no NUL, and a
 * source that exists among the top-level steps (IMM-3240: never a body step), as outputSource reads it: a step's answer
 * (text), a prompt or approval step's declared field, a for-each's counts (number), or an output the called workflow
 * declares (`opts.calleeOutputs`, by workflow id); a sent type must be the source's. The stored type is the source's.
 * The links list carries `missing_output_source` for a stored output whose source is gone or has changed type.
 * `exportYaml` answers as the export route does: the stored workflow under `<slug>.yaml` (stepSlugOf, `workflow` when
 * empty), a 404 for another workflow; the file is JSON, which is YAML, and exports are in `calls` as ['export', id].
 */
export function workflowStepsServer(
	initial: WorkflowStep[] = [],
	initialLinks: WorkflowStepLink[] = [],
	initialGroups: WorkflowGroup[] = [],
	opts: { workflows?: string[]; workflow?: Workflow; canCreatePermissionRules?: boolean; resourceBounds?: { image?: ResourceLimits; ceiling?: ResourceLimits }; calleeOutputs?: Record<string, WorkflowDeclaredOutput[]> } = {}
) {
	let workflow = opts.workflow ? clone(opts.workflow) : null;
	/** IMM-3242: whether the caller holds PermissionRules: Create, which a start in accept_edits or auto needs. */
	const canCreateRules = opts.canCreatePermissionRules !== false;
	const steps = new Map<string, WorkflowStep>(initial.map((s) => [s.id, clone(s)]));
	let links = initialLinks.map(clone);
	let groups = initialGroups.map(clone);
	let n = 0;
	const calls: [string, ...unknown[]][] = [];
	let failing: ApiError | null = null;
	/** IMM-3199: when set, only the next write of this kind (`calls`' first item) fails. */
	let failingKind: string | null = null;
	const refuse = (detail: string) => new ApiError(422, 'PATCH', { detail } as ConstructorParameters<typeof ApiError>[2]);
	const conflict = (detail: string) => new ApiError(409, 'POST', { detail } as ConstructorParameters<typeof ApiError>[2]);
	const clash = (detail: string) => new ApiError(409, 'PATCH', { detail } as ConstructorParameters<typeof ApiError>[2]);
	const write = (call: [string, ...unknown[]]) => {
		calls.push(clone(call));
		if (failing && (failingKind === null || failingKind === call[0])) {
			const e = failing;
			failing = null;
			failingKind = null;
			throw e;
		}
	};
	const uuid = () => `00000000-0000-4000-8000-${String(++n).padStart(12, '0')}`;
	const ordered = () => [...steps.values()].sort((a, b) => a.position - b.position);
	/** IMM-3225: the for_each whose body holds a step, null at the top level. */
	const parentOf = (s: WorkflowStep) => s.parent_step_id ?? null;
	/**
	 * IMM-3259: as the server's sectionMoves and reanchorSections (IMM-3258): before a step is deleted, or a top-level step
	 * moves into a body, the section it starts moves to the next top-level step by position; with none, or one that
	 * already starts a section, it is dropped (its steps join the section above).
	 */
	function reanchorSection(id: string) {
		if (!workflow?.sections) return;
		const sec = workflow.sections.find((x) => x.first_step_id === id);
		const cur = steps.get(id);
		if (!sec || !cur) return;
		const next = ordered().find((s) => parentOf(s) === null && s.id !== id && s.position > cur.position);
		if (!next || workflow.sections.some((x) => x.first_step_id === next.id)) workflow.sections = workflow.sections.filter((x) => x !== sec);
		else sec.first_step_id = next.id;
	}

	/** IMM-3225: the server's checkStepScope, for what step `id` will be: its kind, callee, parent, group and yield (IMM-3222). */
	function checkScope(id: string, kind: string, callee: string | null, parent: string | null, group: string | null, yields = false) {
		if (yields && parent === null) throw refuse('only a step inside a for-each body can yield: send parent_step_id, or yield false');
		const cycle = 'a step cannot be moved into itself or into a step of its own body';
		if (parent !== null) {
			const p = steps.get(parent);
			if (parent === id) throw refuse(cycle);
			if (!p) throw refuse('parent_step_id is not a step of this workflow');
			if ((p.kind ?? 'prompt') !== 'for_each') throw refuse('parent_step_id must be a for_each step: only a for_each has a body');
			if (p.call_workflow_id) throw refuse('parent_step_id is a for_each that calls a workflow: a for_each has either a called workflow or a body, not both');
			// Walking up from the parent: meeting the step means it would go under its own body.
			for (let at: string | null = parent, seen = new Set<string>(); at !== null && !seen.has(at); ) {
				if (at === id) throw refuse(cycle);
				seen.add(at);
				const r = steps.get(at);
				if (!r) break;
				at = parentOf(r);
			}
			// IMM-3240: the depth cap, counting the step's own body, which moves with it. depth is the level of a step in
			// for_each `from`'s body: the for-eaches from it up to the top.
			const depth = (from: string | null) => {
				let d = 0;
				for (let at = from, seen = new Set<string>(); at !== null && !seen.has(at); d++) {
					seen.add(at);
					const r = steps.get(at);
					at = r ? parentOf(r) : null;
				}
				return d;
			};
			const height = (at: string, seen = new Set<string>()): number => {
				if (seen.has(at)) return 0;
				seen.add(at);
				return Math.max(0, ...[...steps.values()].filter((r) => parentOf(r) === at).map((r) => 1 + height(r.id, seen)));
			};
			const cur = steps.get(id);
			const now = cur && parentOf(cur) !== null ? depth(parentOf(cur)) + height(id) : 0;
			const next = depth(parent) + height(id);
			if (next > MAX_BODY_DEPTH && next > now)
				throw refuse('for-each bodies nest at most 4 deep: each body item is a child run, and a run tree has 5 depth levels; put this step in a shallower body, or have the for-each call a workflow');
		}
		if (kind === 'for_each' && callee && [...steps.values()].some((r) => parentOf(r) === id))
			throw refuse('this for_each has body steps, so it cannot call a workflow: a for_each has either a called workflow or a body, not both');
		if (group !== null && [...steps.values()].some((r) => r.id !== id && r.group_id === group && parentOf(r) !== parent))
			throw refuse("a group's members must be in one scope (the top level or one for_each body): move the step out of its group, or the group's other steps with it");
	}
	const renumber = (order: WorkflowStep[]) => order.forEach((s, i) => (s.position = i));
	/**
	 * IMM-3225: a step's body goes, at any depth (ON DELETE CASCADE on parent_step_id), with their links, and the step
	 * itself when `withRoot` (a remove; IMM-3239: not for a replace_body).
	 */
	function dropUnder(id: string, withRoot: boolean) {
		const gone = new Set([id]);
		for (let grew = true; grew; ) {
			grew = false;
			for (const s of steps.values())
				if (!gone.has(s.id) && parentOf(s) !== null && gone.has(parentOf(s)!)) {
					gone.add(s.id);
					grew = true;
				}
		}
		if (!withRoot) gone.delete(id);
		for (const g of gone) steps.delete(g);
		links = links.filter((l) => !gone.has(l.from_step_id) && (l.to_step_id === null || !gone.has(l.to_step_id)));
		renumber(ordered());
	}

	/** IMM-3234: the server's checkStepVariables, for step `id` about to have `fields` and `yields`. */
	function checkVariables(id: string, fields: OutputField[], yields: boolean) {
		const names = fields.filter((f) => f.variable).map((f) => f.name);
		for (const n of names) {
			if (yields) throw refuse(`output field "${n}" cannot be a variable: a step that yields cannot promote its output fields (turn yield off, or the variable)`);
			if (RESERVED_VARIABLES.includes(n)) throw refuse(`output field "${n}" cannot be a variable: item, item_index and steps are reserved names`);
		}
		const inputs = new Set((workflow?.inputs ?? []).map((i) => i.name));
		const other = new Map<string, string>();
		for (const s of steps.values()) if (s.id !== id) for (const f of s.output_fields ?? []) if (f.variable) other.set(f.name, s.name);
		for (const n of names) {
			if (inputs.has(n)) throw refuse(`output field "${n}" cannot be a variable: the workflow has an input named "${n}"`);
			if (other.has(n)) throw refuse(`output field "${n}" cannot be a variable: step "${other.get(n)}" already promotes a variable named "${n}"`);
		}
	}

	function settle(cur: WorkflowStep, body: Body, creating = false): WorkflowStep {
		const before = (cur.answers ?? []).map((a) => a.id);
		let answers = cur.answers ?? [];
		// IMM-3244: as cleanStepAnswers, a condition sent is trimmed (null clears it), at most 1000 characters and no NUL.
		const sentCondition = (c: string | null) => {
			const why = conditionProblem(c ?? '');
			if (why) throw refuse(why);
			return (c ?? '').trim();
		};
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
					return { id: a.id, label, condition: a.condition === undefined ? had.condition : sentCondition(a.condition) };
				}
				return { id: uuid(), label, condition: a.condition === undefined ? '' : sentCondition(a.condition) };
			});
		}
		const after = answers.map((a) => a.id);
		let fields: OutputField[] = cur.output_fields ?? [];
		if (body.output_fields) {
			// As the server does: the list as sent is checked, before an answer removed takes its fields.
			// IMM-3245: the server's cleanOutputFields, in its words: types, sub-fields, names, labels and limits.
			const clean = cleanOutputFields(body.output_fields, refuse);
			// IMM-3244: and its cap on the declaration as JSON.
			if (goJSONBytes(clean) > MAX_DECLARATION_BYTES) throw refuse(DECLARATION_TOO_LARGE);
			const known = new Set([...before, ...after]);
			for (const f of body.output_fields) {
				if (f.answer_id && !UUID.test(f.answer_id)) throw refuse(`output field ${f.name}: answer_id is not a uuid`);
				if (f.answer_id && !known.has(f.answer_id)) throw refuse(`output field ${f.name}: answer_id is not one of the step's answers`);
			}
			fields = clean;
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
		// IMM-3243: skill, profile and pod limits as the server's cleanStepSkill, cleanStepProfile and checkResources
		// take them: trimmed, null or empty clears, a bad name or quantity a 422 in its words.
		if (body.skill !== undefined) next.skill = cleanStepName(body.skill ?? '', 'skill must be a skill name: 1 to 64 lowercase letters, digits and single hyphens, or empty for none', refuse);
		if (body.profile !== undefined) next.profile = cleanStepName(body.profile ?? '', 'profile must be a profile name: 1 to 64 lowercase letters, digits and single hyphens, or empty for the project default', refuse);
		if (body.memory_limit !== undefined) next.memory_limit = (body.memory_limit ?? '').trim();
		if (body.memory_request !== undefined) next.memory_request = (body.memory_request ?? '').trim();
		if (body.cpu_limit !== undefined) next.cpu_limit = (body.cpu_limit ?? '').trim();
		if (body.memory_limit !== undefined || body.memory_request !== undefined || body.cpu_limit !== undefined) checkResources(next, refuse, overrideBounds(opts.resourceBounds?.ceiling, opts.resourceBounds?.image));
		// IMM-3230: null is a 422 on a patch only; a create reads it as none, as the server's does.
		if (body.show_outputs !== undefined) next.show_outputs = cleanShowOutputs(body.show_outputs ?? (creating ? [] : null), refuse);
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
		// IMM-3193: a join's fan-in rule, as cleanJoinRule: not null, one of the three, empty the default.
		if (body.join_rule !== undefined) {
			const rule: unknown = body.join_rule;
			if (rule === null) throw refuse('join_rule may be left out but not null');
			if (rule !== '' && !JOIN_RULES.includes(rule as string)) throw refuse('join_rule must be one of all_succeed, all_finish, first');
			next.join_rule = (rule || 'all_succeed') as WorkflowStep['join_rule'];
		}
		// IMM-3230: the server's checkMessage: a gate's message must be a well-formed template, on every create and patch.
		if (next.kind === 'approval' && !templateOk(next.prompt ?? '')) throw refuse(`prompt (the gate's message): ${templateError(next.prompt ?? '')}`);
		checkKindFields(next, refuse);
		return next;
	}

	/** A step PATCH's change, once it is in `calls`. */
	function patchStep(id: string, body: Body): WorkflowStep {
		const cur = steps.get(id);
		if (!cur) throw new ApiError(404, 'PATCH');
		if (body.kind !== undefined && body.kind !== (cur.kind ?? 'prompt')) throw refuse(`a step's kind cannot change (it is ${cur.kind})`);
		if (body.replace_body) {
			// IMM-3239: the body goes first, in the same write, and comes back if the rest is refused.
			if ((cur.kind ?? 'prompt') !== 'for_each') throw refuse('replace_body is for a for_each step: only a for_each has a body');
			if (!body.call_workflow_id) throw refuse("replace_body needs call_workflow_id: it replaces the for_each's body with a call");
			if (!body.expect_body) throw refuse("replace_body needs expect_body: the ids of the for_each's body steps you mean to delete ([] for none)");
			const want = new Set(body.expect_body);
			const have = [...steps.values()].filter((s) => s.parent_step_id === id);
			if (have.length !== want.size || have.some((s) => !want.has(s.id)))
				throw clash("the for_each's body changed since you loaded it (another step was added to it or removed from it): nothing was changed; reload the workflow and try again");
			const had = new Map([...steps].map(([k, v]) => [k, clone(v)]));
			const hadLinks = links.map(clone);
			dropUnder(id, false);
			try {
				return patchStep(id, { ...body, replace_body: undefined, expect_body: undefined });
			} catch (e) {
				steps.clear();
				for (const [k, v] of had) steps.set(k, v);
				links = hadLinks;
				throw e;
			}
		}
		if (body.position !== undefined && (body.position < 0 || body.position >= steps.size)) throw refuse('position is out of range');
		if (body.group_id && !groups.some((g) => g.id === body.group_id)) throw refuse('group_id is not a group of this workflow');
		const step = settle(cur, body);
		if (body.group_id !== undefined) step.group_id = body.group_id;
		// IMM-3225: the scope rules for the step as it will be, then a move drops the links that now cross scopes.
		const parent = body.parent_step_id !== undefined ? body.parent_step_id || null : parentOf(cur);
		// IMM-3222: omitted keeps, null is refused; checked against the parent the step will have.
		if ((body.yield as boolean | null | undefined) === null) throw refuse('yield may be left out but not null');
		const yields = body.yield ?? cur.yield ?? false;
		checkScope(id, cur.kind ?? 'prompt', step.call_workflow_id ?? null, parent, step.group_id ?? null, yields);
		checkVariables(id, step.output_fields ?? [], yields);
		step.parent_step_id = parent;
		step.yield = yields;
		if (parentOf(cur) === null && parent !== null) reanchorSection(id);
		steps.set(id, step);
		if (parent !== parentOf(cur))
			links = links.filter((l) => (l.from_step_id !== id && l.to_step_id !== id) || l.to_step_id === null || parentOf(steps.get(l.from_step_id)!) === parentOf(steps.get(l.to_step_id)!));
		// IMM-3194: removing an answer removes the links that name it (ON DELETE CASCADE, 000082).
		links = links.filter((l) => l.from_step_id !== id || !l.answer_id || (step.answers ?? []).some((a) => a.id === l.answer_id));
		if (body.position !== undefined) {
			const rest = ordered().filter((s) => s.id !== id);
			renumber([...rest.slice(0, body.position), step, ...rest.slice(body.position)]);
		}
		return clone(step);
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
				concurrency: 1,
				join_rule: 'all_succeed',
				parent_step_id: null,
				yield: false
			} as unknown as WorkflowStep;
			const step = settle(blank, body, true);
			// IMM-3225: the body it joins, if any; it goes last in the order like any new step. IMM-3222: yield needs one.
			const parent = body.parent_step_id || null;
			const yields = body.yield ?? false;
			if (parent !== null || yields) checkScope(step.id, kind, step.call_workflow_id ?? null, parent, null, yields);
			step.parent_step_id = parent;
			step.yield = yields;
			checkVariables(step.id, step.output_fields ?? [], yields);
			steps.set(step.id, step);
			return clone(step);
		},
		async patch(id, body: Body) {
			write(['patch', id, body]);
			return patchStep(id, body);
		},
		async remove(id) {
			write(['remove', id]);
			if (!steps.has(id)) throw new ApiError(404, 'DELETE');
			reanchorSection(id);
			dropUnder(id, true);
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

	/**
	 * IMM-3194, as validateGraph: `unreachable` (no path from the first step) and `no_exit` (no path from the step to an
	 * output that ends the run: an End link, or an output with no link to follow and no Any link).
	 */
	function reachWarnings() {
		const list = ordered();
		const to = (from: string, answer: string | null) => links.filter((l) => l.from_step_id === from && l.answer_id === answer).map((l) => l.to_step_id);
		const edges = new Map<string, string[]>();
		const exits = new Set<string>();
		for (const s of list) {
			const hasAny = links.some((l) => l.from_step_id === s.id && l.answer_id === null);
			const resolve = (tos: (string | null)[]) => {
				for (const t of tos)
					if (t === null) exits.add(s.id);
					else if (steps.has(t)) edges.set(s.id, [...(edges.get(s.id) ?? []), t]);
			};
			for (const a of s.answers ?? []) {
				if (links.some((l) => l.from_step_id === s.id && l.answer_id === a.id)) resolve(to(s.id, a.id));
				else if (hasAny) resolve(to(s.id, null));
			}
			if (hasAny) resolve(to(s.id, null));
			else exits.add(s.id);
		}
		const reached = new Set<string>();
		// IMM-3225: a run starts at the first top-level step.
		const start = list.find((s) => parentOf(s) === null);
		if (start) for (const stack = [start.id]; stack.length > 0; ) {
			const id = stack.pop()!;
			if (reached.has(id)) continue;
			reached.add(id);
			stack.push(...(edges.get(id) ?? []));
		}
		const canEnd = new Set(exits);
		for (let changed = true; changed; ) {
			changed = false;
			for (const s of list)
				if (!canEnd.has(s.id) && (edges.get(s.id) ?? []).some((t) => canEnd.has(t))) {
					canEnd.add(s.id);
					changed = true;
				}
		}
		return list.flatMap((s) => [
			...(reached.has(s.id) ? [] : [{ kind: 'unreachable', step_id: s.id, message: `step "${s.name}" cannot be reached from the first step` }]),
			...(canEnd.has(s.id) ? [] : [{ kind: 'no_exit', step_id: s.id, message: `step "${s.name}" is in a loop with no way out: link one of its outputs, or a step it leads to, to End or leave it unlinked` }])
		]);
	}

	const linksApi = {
		async list() {
			const warnings = [...reachWarnings(), ...joinWithoutSplit(), ...outputWarnings()];
			return { links: clone(links), validation: { ok: warnings.length === 0, warnings } };
		},
		async set(from: string, answer: string | null, to: string | null, add = false) {
			write(add ? ['link', from, answer, to, true] : ['link', from, answer, to]);
			const source = steps.get(from);
			if (!source) throw refuse('from_step_id is not a step of this workflow');
			if (to !== null && !steps.has(to)) throw refuse('to_step_id is not a step of this workflow');
			// IMM-3225: as checkLinkEnds, after the ends and before the answer.
			if (to !== null && parentOf(source) !== parentOf(steps.get(to)!))
				throw refuse('from_step_id and to_step_id are in different scopes: a link stays within the top level or within one for_each body');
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
			const group = { id: uuid(), label: label(body.label), color: body.color ?? DEFAULT_GROUP_TOKEN } as WorkflowGroup;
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

	/** IMM-3199: the server's cleanWorkflowInputs. */
	function cleanInputs(list: WorkflowDeclaredInputIn[]): WorkflowDeclaredInput[] {
		if (list.length > 20) throw refuse('a workflow takes at most 20 inputs');
		const seen = new Set<string>();
		return list.map((x, i) => {
			const where = `inputs[${i}]: `;
			const label = x.label.trim();
			const len = Array.from(label).length;
			if ([x.name, x.label, x.description ?? ''].some((v) => v.includes('\u0000'))) throw refuse(where + 'must not contain a NUL character');
			if (x.name.length > 40 || !INPUT_NAME.test(x.name)) throw refuse(where + 'name must be a lowercase letter then lowercase letters, digits or underscores, at most 40 characters');
			if (seen.has(x.name)) throw refuse(where + `name "${x.name}" is declared twice`);
			if (len < 1 || len > 100) throw refuse(where + 'label must be 1 to 100 characters');
			if (Array.from(x.description ?? '').length > 500) throw refuse(where + 'description must be at most 500 characters');
			seen.add(x.name);
			return { name: x.name, label, required: x.required ?? false, description: x.description ?? '' };
		});
	}

	/** IMM-3246: the server's outputSource, over the top-level steps only (IMM-3240). */
	function outputSource(from: string): { type: string; list: boolean; problem: string } {
		const fail = (problem: string) => ({ type: '', list: false, problem });
		const m = /^steps\.([a-z0-9_]+)\.(.+)$/.exec(from);
		if (from.length > 500) return fail('from is too long');
		if (!m) return fail('from must look like steps.<step>.output.<field> or steps.<step>.answer');
		const found = ordered().filter((s) => parentOf(s) === null && slugOfName(s.name) === m[1]);
		// IMM-3240: in the server's words, a body step is named as such.
		const inBody = ordered().filter((s) => parentOf(s) !== null && slugOfName(s.name) === m[1]).at(-1);
		if (found.length === 0 && inBody) return fail(`step "${inBody.name}" is inside a for-each body, so it cannot be a workflow output: choose a top-level step, such as the for-each`);
		if (found.length === 0) return fail(`the workflow has no step "${m[1]}"`);
		if (found.length > 1) return fail(`more than one step is called "${found[0].name}", so it cannot be chosen: rename one`);
		const s = found[0];
		const path = m[2].split('.');
		if (path.length === 1 && path[0] === 'answer') return { type: 'text', list: false, problem: '' };
		if (path.length !== 2 || path[0] !== 'output') return fail('from must look like steps.<step>.output.<field> or steps.<step>.answer');
		const field = path[1];
		switch (s.kind) {
			case 'sub_workflow': {
				if (!s.call_workflow_id) return fail(`step "${s.name}" has no workflow to call`);
				const o = (opts.calleeOutputs?.[s.call_workflow_id] ?? []).find((x) => x.name === field);
				return o ? { ...splitType(o.type, o.list), problem: '' } : fail(`the workflow step "${s.name}" calls does not declare an output "${field}"`);
			}
			case 'for_each':
				return ['count', 'finished', 'failed', 'skipped'].includes(field) ? { type: 'number', list: false, problem: '' } : fail('a for-each step offers the counts count, finished, failed and skipped');
			case 'join':
				return fail('a join has no fields to choose');
			default: {
				// IMM-3249: an approval gate always has the comment (the server's graphFields).
				const fields = [...(s.kind === 'approval' ? [{ name: 'comment', label: 'Comment', type: 'text' }] : []), ...(s.output_fields ?? [])];
				if (fields.length === 0) return fail(`step "${s.name}" does not declare output fields: declare "${field}" on it first`);
				const f = fields.find((x) => x.name === field);
				return f ? { ...splitType(f.type, (f as { list?: boolean }).list), problem: '' } : fail(`step "${s.name}" does not declare a field "${field}"`);
			}
		}
	}

	/** IMM-3246: the server's cleanWorkflowOutputs. */
	function cleanOutputs(list: WorkflowDeclaredOutputIn[]): WorkflowDeclaredOutput[] {
		if (list.length > 20) throw refuse('a workflow declares at most 20 outputs');
		const seen = new Set<string>();
		return list.map((x, i) => {
			const where = `outputs[${i}]: `;
			const label = x.label.trim();
			const description = (x.description ?? '').trim();
			if ([x.name, x.label, x.description ?? '', x.from].some((v) => v.includes('\u0000'))) throw refuse(where + 'must not contain a NUL character');
			if (x.name.length > 40 || !INPUT_NAME.test(x.name)) throw refuse(where + 'name must be a lowercase letter then lowercase letters, digits or underscores, at most 40 characters');
			if (seen.has(x.name)) throw refuse(where + `name "${x.name}" is declared twice`);
			if (Array.from(label).length < 1 || Array.from(label).length > 100) throw refuse(where + 'label must be 1 to 100 characters');
			if (Array.from(description).length > 500) throw refuse(where + 'description must be at most 500 characters');
			seen.add(x.name);
			const { type, list, problem } = outputSource(x.from);
			if (problem) throw refuse(where + problem);
			// IMM-3274: a legacy list type implies the list flag; a type sent with no list is not checked for it.
			const sent = splitType(x.type ?? '', false);
			const sentList = x.list ?? sent.list;
			if ((x.type && sent.type !== type) || ((x.list !== undefined || sent.list) && sentList !== list)) throw refuse(where + `type mismatch: "${x.from}" is ${typeName(type, list)}, not ${typeName(x.type ? sent.type : type, sentList)}`);
			return { name: x.name, label, description, from: x.from, type, ...(list ? { list: true } : {}) } as WorkflowDeclaredOutput;
		});
	}

	/** IMM-3246: the server's outputWarnings, for the stored outputs. */
	function outputWarnings() {
		return (workflow?.outputs ?? []).flatMap((o) => {
			const { type, list, problem } = outputSource(o.from);
			if (problem) return [{ kind: 'missing_output_source', message: `the workflow output "${o.name}" is taken from "${o.from}", which is gone (${problem}): choose its source again` }];
			const was = splitType(o.type, o.list);
			if (type !== was.type || list !== was.list)
				return [{ kind: 'missing_output_source', message: `the workflow output "${o.name}" was ${typeName(was.type, was.list)} and its source "${o.from}" is now ${typeName(type, list)}: save the outputs again` }];
			return [];
		});
	}

	/** IMM-3259: as server/workflow_sections.go checks a PATCH's whole sections list, in its words, returned in step order. */
	function cleanSections(list: WorkflowSectionIn[]) {
		if (list.length > 50) throw refuse('a workflow takes at most 50 sections');
		const had = new Set((workflow?.sections ?? []).map((x) => x.id));
		const seenIds = new Set<string>();
		const seenSteps = new Set<string>();
		const out = list.map((x, i) => {
			const where = `sections[${i}]: `;
			const name = x.name.trim();
			if (name === '' || Array.from(name).length > 60 || name.includes('\u0000')) throw refuse(`${where}name must be 1 to 60 characters`);
			if (!SECTION_COLORS.includes(x.color)) throw refuse(`${where}color must be one of ${SECTION_COLORS.join(', ')}`);
			const first = steps.get(x.first_step_id);
			if (!first || parentOf(first) !== null) throw refuse(`${where}first_step_id must be a top-level step of this workflow`);
			if (seenSteps.has(first.id)) throw refuse(`${where}another section already starts at this step`);
			seenSteps.add(first.id);
			if (x.id !== undefined) {
				if (!had.has(x.id)) throw refuse(`${where}id is not a section of this workflow`);
				if (seenIds.has(x.id)) throw refuse(`${where}id is listed twice`);
				seenIds.add(x.id);
			}
			return { id: x.id ?? uuid(), name, color: x.color, first_step_id: first.id };
		});
		return out.sort((a, b) => steps.get(a.first_step_id)!.position - steps.get(b.first_step_id)!.position);
	}

	const workflowApi = {
		async get(id: string) {
			if (!workflow || workflow.id !== id) throw new ApiError(404, 'GET');
			// IMM-3259: the sections in step order, as the server lists them.
			const at = (x: { first_step_id: string }) => steps.get(x.first_step_id)?.position ?? 0;
			return clone({ ...workflow, ...(workflow.sections ? { sections: [...workflow.sections].sort((a, b) => at(a) - at(b)) } : {}) });
		},
		async patch(id: string, body: { inputs?: WorkflowDeclaredInputIn[] | null; outputs?: WorkflowDeclaredOutputIn[] | null; sections?: WorkflowSectionIn[] | null }) {
			write(['workflow', body]);
			if (!workflow || workflow.id !== id) throw new ApiError(404, 'PATCH');
			if (body.inputs === null) throw refuse('inputs may be left out but not null');
			if (body.outputs === null) throw refuse('outputs may be left out but not null');
			if (body.sections === null) throw refuse('sections may be left out but not null');
			const next = {
				...workflow,
				...(body.sections !== undefined ? { sections: cleanSections(body.sections) } : {}),
				...(body.inputs !== undefined ? { inputs: cleanInputs(body.inputs) } : {}),
				...(body.outputs !== undefined ? { outputs: cleanOutputs(body.outputs) } : {})
			};
			// IMM-3234: the server's checkInputVariables, under the workflow's lock.
			for (const i of next.inputs ?? []) {
				const owner = [...steps.values()].find((s) => (s.output_fields ?? []).some((f) => f.variable && f.name === i.name));
				if (owner) throw refuse(`input "${i.name}" has the name of a variable that step "${owner.name}" promotes: rename one of them`);
			}
			workflow = next;
			return clone(next);
		},
		/** IMM-3246: as GET .../export: the stored workflow, its steps and links, under the server's filename. */
		async exportYaml(id: string) {
			calls.push(['export', id]);
			if (!workflow || workflow.id !== id) throw new ApiError(404, 'GET');
			let slug = slugOfName(workflow.name);
			if (slug.length > 100) slug = slug.slice(0, 100).replace(/^_+|_+$/g, '');
			const doc = { version: 1, name: workflow.name, description: workflow.description ?? '', inputs: workflow.inputs ?? [], outputs: workflow.outputs ?? [], steps: ordered(), links };
			return { filename: `${slug || 'workflow'}.yaml`, file: new Blob([JSON.stringify(doc, null, 2)], { type: 'application/yaml' }) };
		}
	} as unknown as WorkflowsRegistry;

	const runs = new Map<string, WorkflowRunDetail>();
	/**
	 * IMM-3229: one scope's steps and links as a run's snapshot holds them (ADR 0006 4): the scope's rows only, and each
	 * for_each with body steps carries them as `body`, at any depth.
	 */
	function scopeSnapshot(parent: string | null): { steps: unknown[]; links: WorkflowStepLink[] } {
		const mine = ordered().filter((s) => parentOf(s) === parent);
		const ids = new Set(mine.map((s) => s.id));
		return {
			steps: mine.map((s) => {
				const hasBody = ordered().some((b) => parentOf(b) === s.id);
				return clone(hasBody ? { ...s, body: scopeSnapshot(s.id) } : s);
			}),
			links: clone(links.filter((l) => ids.has(l.from_step_id)))
		};
	}
	const runsApi = {
		async start(workflowID: string, given: Record<string, string> = {}, opts: { permissionMode?: string } = {}) {
			const mode = opts.permissionMode;
			write(mode === undefined ? ['run-start', workflowID, given] : ['run-start', workflowID, given, mode]);
			if (mode !== undefined && mode !== '' && !['ask', 'accept_edits', 'auto'].includes(mode)) throw refuse('permission_mode must be ask, accept_edits or auto');
			if ((mode === 'accept_edits' || mode === 'auto') && !canCreateRules)
				throw new ApiError(403, 'POST', {
					detail: 'starting a workflow run in Auto or Auto-accept edits needs PermissionRules: Create in the project, as turning that mode on for a session does'
				} as ConstructorParameters<typeof ApiError>[2]);
			// As server/workflow_runs.go Start: the blocking warnings (no_steps, no_exit), then cleanRunInputs. IMM-3229: bodies
			// run since IMM-3220, so a workflow with one starts.
			const blocking = new Set([...(steps.size === 0 ? ['no_steps'] : []), ...reachWarnings().filter((w) => w.kind === 'no_exit').map((w) => w.kind)]);
			if (blocking.size > 0) throw refuse(`the workflow cannot run: ${[...blocking].sort().join(', ')} (fix the workflow, see its links' validation)`);
			const declared = workflow?.inputs ?? [];
			for (const k of Object.keys(given).sort()) {
				const v = given[k];
				if (k.includes('\u0000') || v.includes('\u0000')) throw refuse('inputs must not contain a NUL character');
				if (!declared.some((i) => i.name === k)) throw refuse(`this workflow declares no input "${k}"`);
				if ([...v].length > 10000) throw refuse(`input "${k}" must be at most 10000 characters`);
			}
			const missing = declared.filter((i) => i.required && (given[i.name] ?? '').trim() === '').map((i) => i.name);
			if (missing.length > 0) throw refuse(`required inputs are missing: ${missing.join(', ')}`);
			const snapshot = { workflow_id: workflowID, name: workflow?.name ?? '', description: '', inputs: declared, ...scopeSnapshot(null) };
			const run = { id: uuid(), workflow_id: workflowID, status: 'pending', inputs: given, steps: [], children: [], snapshot, created_at: new Date().toISOString(), waiting_gates: 0, permission_mode: mode || null } as unknown as WorkflowRunDetail;
			runs.set(run.id, run);
			return clone(run);
		},
		async get(runID: string) {
			const run = runs.get(runID);
			if (!run) throw new ApiError(404, 'GET');
			return clone(run);
		},
		async cancel(runID: string) {
			write(['run-cancel', runID]);
			const run = runs.get(runID);
			if (!run) throw new ApiError(404, 'POST');
			if (!['pending', 'running', 'waiting'].includes(run.status)) throw conflict('the run has already ended');
			run.status = 'cancelled';
			return clone(run);
		},
		async answerGate(runID: string, executionID: string, body: { answer_id: string; comment?: string; output?: Record<string, unknown> }) {
			write(['run-answer', runID, executionID, body]);
			const run = runs.get(runID);
			if (!run) throw new ApiError(404, 'POST');
			const gate = (run.steps ?? []).find((e) => e.id === executionID);
			if (!gate) throw new ApiError(404, 'POST');
			if (gate.status !== 'waiting' || !['pending', 'running', 'waiting'].includes(run.status)) throw conflict('the gate is not waiting');
			const answer = (run.snapshot?.steps ?? []).find((s) => s.id === gate.step_id)?.answers?.find((a) => a.id === body.answer_id);
			if (!answer) throw refuse('answer_id is not one of the gate\'s answers');
			Object.assign(gate, { status: 'finished', answer_id: answer.id, answer: answer.label, output: { answer: answer.label, output: body.output ?? {} }, finished_at: new Date().toISOString() });
			run.status = 'running';
			return clone(run);
		}
	} as unknown as WorkflowRunsRegistry;

	return {
		steps: stepsApi,
		workflow: workflowApi,
		runs: runsApi,
		setRunStatus(runID: string, status: WorkflowRunDetail['status']) {
			const run = runs.get(runID);
			if (run) run.status = status;
		},
		/**
		 * IMM-3213: moves a run as the engine would: its status, executions (`steps`) and child runs, each when given.
		 * IMM-3229: a child run's status shows in its parent's `children` too.
		 */
		advanceRun(runID: string, next: Partial<Pick<WorkflowRunDetail, 'status' | 'steps' | 'children' | 'snapshot' | 'finished_at'>>) {
			const run = runs.get(runID);
			if (!run) return;
			Object.assign(run, clone(next));
			const parent = run.parent_run_id ? runs.get(run.parent_run_id) : undefined;
			const entry = parent?.children?.find((c) => c.id === runID);
			if (entry && next.status) entry.status = next.status;
		},
		/**
		 * IMM-3229: starts an item's child run of a for-each with a body, as the engine does (IMM-3220): its snapshot is the
		 * body the parent's snapshot holds for that for_each, and the parent's `children` lists it with the item. The id.
		 */
		startItemRun(parentRunID: string, item: { execution: string; forEachStepID: string; index: number; item: string; status?: WorkflowRunDetail['status'] }): string {
			const parent = runs.get(parentRunID);
			if (!parent) throw new Error(`no run ${parentRunID}`);
			const fe = (parent.snapshot?.steps ?? []).find((s) => s.id === item.forEachStepID);
			const body = fe?.body ?? { steps: [], links: [] };
			const status = item.status ?? 'running';
			const now = new Date().toISOString();
			const child = {
				id: uuid(),
				workflow_id: parent.workflow_id,
				workflow_name: `${parent.snapshot?.name ?? ''} › ${fe?.name ?? ''}`,
				status,
				inputs: parent.inputs,
				steps: [],
				children: [],
				// As the engine's bodySnapshot: the workflow's id, name, description and inputs, the body's steps and links; no
				// called map and no outputs.
				snapshot: {
					workflow_id: parent.snapshot?.workflow_id,
					name: parent.snapshot?.name,
					description: parent.snapshot?.description,
					inputs: clone(parent.snapshot?.inputs ?? null),
					steps: clone(body.steps),
					links: clone(body.links)
				},
				parent_run_id: parentRunID,
				parent_step_execution_id: item.execution,
				item_index: item.index,
				depth: (parent.depth ?? 0) + 1,
				error: '',
				created_at: now,
				waiting_gates: 0
			} as unknown as WorkflowRunDetail;
			runs.set(child.id, child);
			parent.children = [
				...(parent.children ?? []),
				{ id: child.id, workflow_id: parent.workflow_id, workflow_name: child.workflow_name, status, item: item.item, item_index: item.index, parent_step_execution_id: item.execution, depth: child.depth, error: '', created_at: now }
			];
			return child.id;
		},
		/** IMM-3213: the runs started, oldest first. */
		runIds: () => [...runs.keys()],
		links: linksApi,
		groups: groupsApi,
		calls,
		/** The graph as the server holds it now. */
		state: () => ({ steps: clone(ordered()), links: clone(links), groups: clone(groups), workflow: clone(workflow) }),
		failNext(e: ApiError = new ApiError(500, 'PATCH'), kind?: string) {
			failing = e;
			failingKind = kind ?? null;
		}
	};
}

const INPUT_NAME = /^[a-z][a-z0-9_]*$/;
/** IMM-3246: the server's stepSlugOf: lowercase, each run of other characters is "_", trimmed. */
const slugOfName = (name: string) => name.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '');
/** IMM-3246: the server's typeName, for a type mismatch (IMM-3274: a base type and a list flag). */
function typeName(type: string, list: boolean): string {
	if (list) return ({ text: 'a list of text', number: 'a list of numbers', yes_no: 'a list of yes or no values', object: 'a list of objects' } as Record<string, string>)[type] ?? `a list of ${type}`;
	return ({ text: 'text', number: 'a number', yes_no: 'yes or no (true or false)', object: 'an object' } as Record<string, string>)[type] ?? type;
}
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

/** Why a template is not well formed, in the server's words (parseTemplate, parseExpression), or '' when it is. */
function templateError(v: string): string {
	let s = v;
	for (;;) {
		const open = s.indexOf('{{');
		if (open < 0) return '';
		const rest = s.slice(open + 2);
		const end = rest.indexOf('}}');
		if (end < 0) return 'a {{ is never closed';
		if (!expressionOk(rest.slice(0, end))) return expressionError(rest.slice(0, end).trim());
		s = rest.slice(end + 2);
	}
}

/** The server's parseExpression error for an expression expressionOk refuses. */
function expressionError(e: string): string {
	if (e === '') return 'an empty {{ }}';
	const segment = (p: string) => `"${p.split('.').find((seg) => !PATH_KEY.test(seg) && !PATH_INDEX.test(seg))}" is not a valid path segment (a key of letters, digits, _ and -, or an array index)`;
	if (e.startsWith('item.')) return `{{${e}}}: ${segment(e.slice('item.'.length))}`;
	if (e.startsWith('steps.')) {
		const rest = e.slice('steps.'.length);
		const dot = rest.indexOf('.');
		const slug = dot < 0 ? rest : rest.slice(0, dot);
		if (!STEP_SLUG.test(slug)) return `{{${e}}}: "${slug}" is not a step name as a path (lowercase letters, digits and _)`;
		if (dot < 0 || rest.slice(dot + 1) === '') return `{{${e}}}: name what to read of the step, for example steps.${slug}.answer`;
		return `{{${e}}}: ${segment(rest.slice(dot + 1))}`;
	}
	return `{{${e}}} is not an input name, steps.<step>.<path>, item, item.<path> or item_index`;
}

/** A well-formed template: every {{ closed, every expression one of the forms (server parseTemplate). */
const templateOk = (v: string): boolean => templateError(v) === '';

/**
 * The server's cleanInputMap (server/workflow_steps.go). IMM-3227: in its words and order: the 20-entry cap, then each
 * key in sorted order (byte order, as Go's sort.Strings) for its name, a NUL, 2000 characters and a well-formed template.
 */
function cleanInputMap(m: Record<string, string>, refuse: (d: string) => ApiError): Record<string, string> {
	if (Object.keys(m).length > 20) throw refuse('input_map takes at most 20 entries');
	for (const k of Object.keys(m).sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))) {
		const v = m[k];
		if (k.length > 40 || !INPUT_NAME.test(k)) throw refuse(`input_map: "${k}" is not an input name (a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters)`);
		if (v.includes('\u0000')) throw refuse(`input_map: the value of "${k}" must not contain a NUL character`);
		if (Array.from(v).length > 2000) throw refuse(`input_map: the value of "${k}" must be at most 2000 characters`);
		const why = templateError(v);
		if (why) throw refuse(`input_map: the value of "${k}": ${why}`);
	}
	return { ...m };
}

/** The server's cleanListPath: trimmed, empty a draft, else steps.<slug>.<path>. */
function cleanListPath(raw: string, refuse: (d: string) => ApiError): string {
	const p = raw.trim();
	if (Array.from(p).length > 500 || p.includes('\u0000')) throw refuse('list_path');
	if (p === '') return '';
	// IMM-3234: a variable's bare name.
	if (isVariableName(p)) return p;
	if (!p.startsWith('steps.') || !expressionOk(p)) throw refuse('list_path: the list path must look like steps.<step>.output.<field>, without braces');
	return p;
}

/**
 * IMM-3245: the server's cleanOutputFields (server/workflow_output_fields.go), each refusal in its words: at most 20
 * fields; each a name `[a-z][a-z0-9_]*` of at most 40, a label of 1 to 100 characters and a description of at most 500
 * once trimmed, no NUL, a name not declared twice; a type of text, number, yes_no or object (IMM-3274: each optionally a
 * list; the legacy text_list and object_list read as text and object with list); only an object has fields, at least 1
 * and at most 20, each with the same head rules, unique in the object, of type text, number or yes_no, each optionally a
 * list (no object inside one). Returns the fields trimmed, as the server stores them.
 */
function cleanOutputFields(fields: OutputField[], refuse: (detail: string) => ApiError): OutputField[] {
	const NAME = /^[a-z][a-z0-9_]*$/;
	const len = (s: string) => Array.from(s).length;
	const head = (where: string, f: { name: string; label: string; description?: string }) => {
		const name = f.name.trim();
		const label = f.label.trim();
		const description = (f.description ?? '').trim();
		if (name.length > 40 || !NAME.test(name)) throw refuse(`${where}: name "${name}" must be a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters`);
		if (label === '' || len(label) > 100) throw refuse(`${where}: the label must be 1 to 100 characters`);
		if (len(description) > 500) throw refuse(`${where}: the description must be at most 500 characters`);
		if (label.includes('\u0000') || description.includes('\u0000')) throw refuse(`${where}: must not contain a NUL character`);
		return { name, label, description };
	};
	if (fields.length > 20) throw refuse('a step declares at most 20 output fields');
	const seen = new Set<string>();
	return fields.map((f, i) => {
		const h = head(`output_fields[${i}]`, f);
		const where = `output field "${h.name}"`;
		if (seen.has(h.name)) throw refuse(`${where} is declared twice`);
		seen.add(h.name);
		const base = splitType(f.type, f.list);
		if (!['text', 'number', 'yes_no', 'object'].includes(base.type)) throw refuse(`${where}: type must be one of text, number, yes_no, object`);
		const { fields: subs, list: _list, ...rest } = f;
		const out: OutputField = { ...rest, ...h, type: base.type as OutputField['type'], ...(base.list ? { list: true } : {}) };
		if (base.type !== 'object') {
			if ((subs ?? []).length > 0) throw refuse(`${where}: only an object field has fields`);
			return out;
		}
		if ((subs ?? []).length === 0) throw refuse(`${where}: an object needs at least one field`);
		if (subs!.length > 20) throw refuse(`${where}: an object has at most 20 fields`);
		const subSeen = new Set<string>();
		out.fields = subs!.map((x, j) => {
			const sh = head(`${where} field ${j}`, x);
			const sw = `${where} field "${sh.name}"`;
			if (subSeen.has(sh.name)) throw refuse(`${sw} is declared twice`);
			subSeen.add(sh.name);
			const sb = splitType(x.type, x.list);
			if (sb.type === 'object') throw refuse(`${sw}: an object cannot hold another object; declare it with fields of text, number or yes_no, each of which may be a list`);
			if (!['text', 'number', 'yes_no'].includes(sb.type)) throw refuse(`${sw}: type must be one of text, number, yes_no`);
			return { name: sh.name, label: sh.label, type: sb.type as 'text' | 'number' | 'yes_no', ...(sb.list ? { list: true } : {}), description: sh.description };
		});
		return out;
	});
}

/** The server's checkKindFields: a field the step's kind does not have is a 422. */
function checkKindFields(s: WorkflowStep, refuse: (d: string) => ApiError): void {
	const kind = s.kind ?? 'prompt';
	const bad = (what: string) => refuse(`a ${kind} step has no ${what}`);
	if (kind !== 'prompt' && kind !== 'approval' && (s.prompt ?? '') !== '') throw bad('prompt');
	// IMM-3243: only a prompt step has a skill, a profile or pod limits.
	if (kind !== 'prompt') {
		if (s.skill) throw bad('skill');
		if (s.profile) throw bad('profile');
		if (s.memory_limit || s.memory_request || s.cpu_limit) throw bad('pod limits');
	}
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
	// IMM-3193: only a join has a rule other than all_succeed.
	if (kind !== 'join' && (s.join_rule ?? 'all_succeed') !== 'all_succeed') throw bad('join_rule');
	// IMM-3230: as the server's checkGateFields and checkFieldAnswers: shown outputs are a gate's alone; a gate has at
	// least one answer, no field called comment and no field of one answer.
	if (kind !== 'approval') {
		if ((s.show_outputs ?? []).length > 0) throw bad('show_outputs');
		return;
	}
	if ((s.answers ?? []).length < 1) throw refuse('an approval step needs at least one answer for the person to choose, such as Approve');
	for (const f of s.output_fields ?? []) {
		if (f.name === 'comment') throw refuse("an approval step's output already has a comment: name the field something else");
		if (f.answer_id) throw refuse(`output field "${f.name}": only a prompt step's fields may belong to an answer`);
	}
}

/** IMM-3243: the server's cleanStepSkill and cleanStepProfile: trimmed, empty or skills.ValidateName, else `rule` as a 422. */
function cleanStepName(raw: string, rule: string, refuse: (d: string) => ApiError): string {
	const v = raw.trim();
	if (v !== '' && (v.length > 64 || !/^[a-z0-9]+(-[a-z0-9]+)*$/.test(v))) throw refuse(rule);
	return v;
}

/**
 * IMM-3243: the server's checkResources. First cleanResources (runtime.Resources.Check against the hard maximums): each
 * quantity above zero, memory at most 8Gi, cpu at most 4, and the request no more than the limit (8Gi when unset). Then,
 * when any field is set, each field at most `max` (overrideBounds) and the request no more than the step's limit or,
 * with none, `max`'s memory limit.
 */
function checkResources(s: WorkflowStep, refuse: (d: string) => ApiError, max: ResourceLimits): void {
	const bad = (why: string) => refuse(`the step's resources are invalid: ${why}`);
	const quantity = (name: string, v: string, hard: string) => {
		const q = parseQuantity(v);
		if (q === null) throw bad(`${name} "${v}" is not a Kubernetes quantity (for example 4Gi or 1500m)`);
		if (q <= 0) throw bad(`${name} "${v}" must be more than zero`);
		if (q > parseQuantity(hard)!) throw bad(`${name} "${v}" is over the most a harness may have, ${hard}`);
		return q;
	};
	const limit = s.memory_limit ? quantity('memory limit', s.memory_limit, '8Gi') : parseQuantity('8Gi')!;
	if (s.memory_request && quantity('memory request', s.memory_request, '8Gi') > limit) throw bad(`memory request "${s.memory_request}" is over the memory limit ${s.memory_limit || '8Gi'}`);
	if (s.cpu_limit) quantity('cpu limit', s.cpu_limit, '4');
	if (!s.memory_limit && !s.memory_request && !s.cpu_limit) return;
	for (const [name, v, bound] of [['memory limit', s.memory_limit, max.memory_limit], ['memory request', s.memory_request, max.memory_request], ['cpu limit', s.cpu_limit, max.cpu_limit]] as const) {
		if (v && parseQuantity(v)! > parseQuantity(bound)!) {
			throw refuse(`the step's ${name} "${v}" is over the most a profile or step may ask for on this install, ${bound}. A global Admin can raise it in Settings > Images (Profile and step resource ceiling)`);
		}
	}
	const own = s.memory_limit || max.memory_limit;
	if (s.memory_request && parseQuantity(s.memory_request)! > parseQuantity(own)!) throw refuse(`the step's memory request "${s.memory_request}" is over the memory limit ${own}`);
}

/** IMM-3230: the server's cleanShowOutputs: not null, at most 10 trimmed paths, each steps.<step>.output or a field of it, none twice. */
function cleanShowOutputs(raw: string[] | null, refuse: (d: string) => ApiError): string[] {
	if (raw === null) throw refuse('show_outputs may be left out but not null');
	if (raw.length > 10) throw refuse('show_outputs takes at most 10 paths');
	const out: string[] = [];
	for (const r of raw) {
		const p = r.trim();
		if (p.includes('\u0000') || Array.from(p).length > 500) throw refuse('show_outputs: a path');
		if (out.includes(p)) throw refuse(`show_outputs: "${p}" is listed twice`);
		// IMM-3234: a variable's bare name.
		if (isVariableName(p)) {
			out.push(p);
			continue;
		}
		const m = /^steps\.[a-z0-9_]+\.(.+)$/.exec(p);
		if (!m || !pathOk(m[1]) || m[1].split('.')[0] !== 'output') throw refuse(`show_outputs: "${p}" must be steps.<step>.output or a field of it`);
		out.push(p);
	}
	return out;
}

/** IMM-3234: the server's reservedVariableNames. */
const RESERVED_VARIABLES = ['item', 'item_index', 'steps'];

/** IMM-3234: the server's variableNameRef: an input-style name that is not reserved. */
const isVariableName = (p: string) => p.length <= 40 && /^[a-z][a-z0-9_]*$/.test(p) && !RESERVED_VARIABLES.includes(p);

/** A join's fan-in rules (IMM-3193, server joinRules). */
const JOIN_RULES = ['all_succeed', 'all_finish', 'first'];

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const clone = <T>(v: T): T => JSON.parse(JSON.stringify(v)) as T;
