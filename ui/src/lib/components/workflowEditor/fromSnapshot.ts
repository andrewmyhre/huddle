import type { components } from '$lib/api/openapi';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { Flow } from './flow';
import { fromServer, TOP_REASON, type Ids } from './serverFlow';

/**
 * IMM-3263: the editor's flow for a run's snapshot, so the run page draws the same graph the editor does (IMM-3248).
 *
 * The snapshot's steps and links are flattened into the live `WorkflowStep[]` / `WorkflowStepLink[]` shapes
 * `fromServer` loads: a for-each's body steps get `parent_step_id` (recursively) and its links join the list. Fields a
 * snapshot does not hold take safe defaults (see DEFAULTS). A step with no kind is a prompt (a run stored before
 * kinds). Each step's `group_id` is read (IMM-3262) and `fromServer` takes group membership from the steps, so the
 * flow loads without the snapshot's `groups` list: its labels and colors are not read here, since `fromServer` takes
 * no group labels (they come from the saved groups at save time, which a run page never does). Both are absent in a
 * run stored before IMM-3262.
 *
 * It never throws: anything it cannot build comes back in `reasons`, as an empty flow. `ids` maps editor ids to the
 * snapshot's own step, answer and group ids. No journal is given.
 */
type Snapshot = components['schemas']['WorkflowRunSnapshot'];
type SnapStep = components['schemas']['RunSnapshotStep'];
type SnapLink = components['schemas']['RunSnapshotLink'];

/** The snapshot shape to read; IMM-3262's `group_id` and `groups` may be absent (a run stored before them). */
type StepIn = SnapStep;
type SnapshotIn = Pick<Snapshot, 'steps' | 'links'> & Partial<Pick<Snapshot, 'groups'>>;

export interface FromSnapshot {
	flow: Flow;
	ids: Ids;
	reasons: string[];
}

const NOW = '1970-01-01T00:00:00Z';
const emptyIds = (): Ids => ({ steps: new Map(), fields: new Map(), answers: new Map(), groups: new Map(), solo: new Set() });

/** IMM-3263: a snapshot step as a live step; what the snapshot lacks (workflow, audit fields) is blank. */
function stepOf(s: StepIn, parent: string | null, workflowId: string, n: number): WorkflowStep {
	return {
		id: s.id,
		workflow_id: workflowId,
		name: s.name ?? '',
		prompt: s.prompt ?? '',
		skill: s.skill ?? '',
		profile: s.profile ?? '',
		memory_limit: s.memory_limit ?? '',
		memory_request: s.memory_request ?? '',
		cpu_limit: s.cpu_limit ?? '',
		position: typeof s.position === 'number' ? s.position : n,
		answers: s.answers ?? [],
		kind: s.kind ?? 'prompt',
		call_workflow_id: s.call_workflow_id || null,
		input_map: s.input_map ?? {},
		list_path: s.list_path ?? '',
		concurrency: s.concurrency ?? 0,
		join_rule: s.join_rule ?? 'all_succeed',
		output_fields: s.output_fields ?? null,
		show_outputs: s.show_outputs ?? null,
		canvas_x: s.canvas_x ?? null,
		canvas_y: s.canvas_y ?? null,
		parent_step_id: parent,
		group_id: s.group_id ?? null,
		yield: s.yield ?? false,
		created_at: NOW,
		created_by: '',
		updated_at: NOW,
		updated_by: ''
	} as WorkflowStep;
}

const linkOf = (l: SnapLink, i: number, workflowId: string): WorkflowStepLink =>
	({ id: `snapshot-link-${i}`, workflow_id: workflowId, from_step_id: l.from_step_id, to_step_id: l.to_step_id || null, answer_id: l.answer_id || null, created_at: NOW, created_by: '' }) as WorkflowStepLink;

export function fromSnapshot(snapshot: SnapshotIn & Partial<Pick<Snapshot, 'workflow_id'>>): FromSnapshot {
	try {
		const workflowId = snapshot?.workflow_id ?? '';
		const steps: WorkflowStep[] = [];
		const links: WorkflowStepLink[] = [];
		const seen = new Set<string>();
		const walk = (list: StepIn[] | null | undefined, linkList: SnapLink[] | null | undefined, parent: string | null) => {
			for (const s of list ?? []) {
				// A step id seen twice would load as one: say so rather than guess.
				if (seen.has(s.id)) throw new Error(`The snapshot holds the step id ${s.id} twice.`);
				seen.add(s.id);
				steps.push(stepOf(s, parent, workflowId, steps.length));
				walk(s.body?.steps, s.body?.links, s.id);
			}
			for (const l of linkList ?? []) links.push(linkOf(l, links.length, workflowId));
		};
		walk(snapshot?.steps, snapshot?.links, null);
		const { flow, ids, reasons } = fromServer(steps, links);
		return { flow, ids, reasons };
	} catch (e) {
		const why = e instanceof Error && e.message ? e.message : TOP_REASON;
		return { flow: { rows: [] }, ids: emptyIds(), reasons: [`The run's snapshot can't be shown: ${why}`] };
	}
}
