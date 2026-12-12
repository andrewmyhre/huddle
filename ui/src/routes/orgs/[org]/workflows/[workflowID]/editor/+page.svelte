<script lang="ts">
	import { flushSync, onMount, setContext, tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { beforeNavigate, goto } from '$app/navigation';
	import { getMe, getResourceCeiling, isGlobalAdmin, listOrganizations, listProjects, projectAccess } from '$lib/api';
	import type { ResourceLimits } from '$lib/api/resourceLimits';
	import { stepNameLoaders, type StepNameList } from '$lib/workflowStepNames';
	import { NO_NAMES, STEP_OPTIONS, type NameState, type StepOptions } from '$lib/components/workflowEditor/settings';
	import { isUUID } from '$lib/activity';
	import { saveFile, workflowErrorText, workflowsRegistry, type Workflow, type WorkflowDeclaredInputIn, type WorkflowDeclaredOutput, type WorkflowDeclaredOutputIn, type WorkflowSection, type WorkflowSectionIn, type WorkflowsRegistry } from '$lib/api/workflows';
	import { narrow } from '$lib/narrow.svelte';
	import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
	import { workflowLinksRegistry, type GraphWarning, type WorkflowLinksRegistry } from '$lib/api/workflowLinks';
	import { workflowGroupsRegistry, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
	import FlowGraph from '$lib/components/workflowEditor/FlowGraph.svelte';
	import { addSection, fromServerSections, INITIAL_KEY, moveSection, placedRow, removeSection, sameSections, settleMove, settleSections, shownBands, toServerSections, updateSection, type SectionDraft, type SectionOps } from '$lib/components/workflowEditor/sections';
	import InputsPanel from '$lib/components/workflowEditor/InputsPanel.svelte';
	import Navigator from '$lib/components/workflowEditor/Navigator.svelte';
	import EditorToolbar, { type RunButton, type SaveStatus } from '$lib/components/workflowEditor/EditorToolbar.svelte';
	import EditorSearch from '$lib/components/workflowEditor/EditorSearch.svelte';
	import { searchFlow } from '$lib/components/workflowEditor/search';
	import RunDialog from '$lib/components/workflowEditor/RunDialog.svelte';
	import RunBar from '$lib/components/workflowEditor/RunBar.svelte';
	import RunStepMenu, { type GateAnswer } from '$lib/components/workflowEditor/RunStepMenu.svelte';
	import StreamPanel from '$lib/components/workflowEditor/StreamPanel.svelte';
	import type { GraphRun } from '$lib/components/workflowEditor/FlowGraph.svelte';
	import { RUN_STATUS_LABEL, runGraph, type CardRun } from '$lib/components/workflowEditor/runGraph';
	import { projectWorkflowsHref } from '$lib/routing';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import type { RunnableProject } from '$lib/components/RunWorkflowDialog.svelte';
	import type { ProjectWorkflow, WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
	import { EditorRunState, runnableProjects } from '$lib/components/workflowEditor/run.svelte';
	import { emptyHistory, historyKey, NAMING, namingRegistry, pushHistory, redoHistory, sameValue, undoHistory, type History, type Unnamed } from '$lib/components/workflowEditor/history';
	import { addRename, firstInputs, fromServerInputs, pendingRenames, resumeInputs, placeholders, renameInFlow, toServerInputs, usedInputs, type InputDraft } from '$lib/components/workflowEditor/inputs';
	import { bodyValues, PROMPT_HELP, stepValues, withPromptInputs, type PromptHelp } from '$lib/components/workflowEditor/prompts';
	import type { ForEachCalls } from '$lib/components/workflowEditor/ForEachBody.svelte';
	import { addForEach, addRepeat, addStep, allRows, deleteStep, emptyFlow, forEachSource, giveRepeatOutcomes, isWorkflowStep, ITEM, moveRow, moveStep, removeForEach, scopeOfStep, setRowYield, setThen, setYield, switchKind, fixTargets, unyieldCall, steps as flowSteps, UNTITLED, updateRow, updateStep, type DropTarget, type Flow, type StepChange, type StepNode } from '$lib/components/workflowEditor/flow';
	import { keepMap } from '$lib/components/workflowEditor/inputMap';
	import { fromServerOutputs, outputProblems, outputsKey, outputSources, renameOutputSources, toServerOutputs, type OutputDraft } from '$lib/components/workflowEditor/outputs';
	import { renameVariableInFlow, settleVariables, variableProblem, variablesOf } from '$lib/components/workflowEditor/variables';
	import { applyPlan, forgetGone, fromServer, goneRecords, markSaved, openSwitches, planSave, settleSwitches, SaveFailed, storedInputs, storedJournal, storedRenames, storedSwitches, type Ids, type InputsJournal, type Rename, type RenameJournal, type Saved, type SaveJournal, type SwitchJournal } from '$lib/components/workflowEditor/serverFlow';

	/**
	 * The new workflow editor (IMM-3184), built from scratch a step at a time:
	 * the workflow's title at the top and the graph below it, filling the rest
	 * of the page at full width. It sits outside the organization's tab layout
	 * so nothing else takes the space.
	 *
	 * IMM-3189: it loads the workflow's steps and links and saves edits as they
	 * happen (600ms after the last one, or at once when the window loses focus
	 * or the page is left), with what is happening in the title bar. A workflow
	 * that is not a plain sequence of steps is shown read-only, pointing to the
	 * classic editor. Groups save as server step groups, a parallel one with a
	 * hidden join step (IMM-3190).
	 * A for-each calls a picked workflow (IMM-3191): opening that workflow, or
	 * making a new one for it, saves this one first and goes to its editor with
	 * ?parent=<this id>, where the title bar links back here. Any other move away in the app (that link, Back) saves
	 * first too, and stays put with the reason when it can't: the route is the same, so the page is not left.
	 * Named outcomes save as the step's answers, each with its fields (IMM-3197).
	 * A step half way through the two writes that takes is finished from the
	 * save journal when the page is reloaded.
	 * IMM-3199: the workflow's inputs are listed in a panel and saved with the same queue as the steps, through the
	 * workflow PATCH; renaming one rewrites {{old}} in the step prompts too. IMM-3209: the panel floats over the graph's
	 * top-right corner, with the toolbar at its top, and collapses to the inputs' names (a phone starts collapsed to a
	 * pill of Undo, Redo and "Inputs N", with the graph's first row below it).
	 * IMM-3200: a committed prompt that writes {{name}} for a new valid name creates that input, saved the same way.
	 * IMM-3201: every committed change saves at once (no wait), and undo and redo step through them, from the toolbar
	 * or Ctrl or Cmd+Z, Ctrl or Cmd+Shift+Z and Ctrl+Y outside a text field.
	 * IMM-3212: Run in the toolbar starts the workflow in a project of its organization where the person may run
	 * workflows and read runs, the save queue flushed first; while the run is live it is Stop (confirmed), and a line
	 * under the toolbar gives the run's status and links to its page. The run is in `run` (EditorRunState).
	 * IMM-3213: a started run is shown on the graph (run mode): the graph and the inputs are locked (no edits, no undo or
	 * redo), the run bar replaces that line, each card shows its step's state with a hover menu (a waiting gate is
	 * answered there), and Back to editing leaves run mode while a live run carries on (Stop still stops it).
	 * IMM-3214: "Open agent stream" in that menu opens the step's session in a popout over the graph (StreamPanel; a
	 * full-screen sheet on a phone), read-only with a link to Sessions. It stays open across Back to editing and Show
	 * run, switches when another step's stream is opened, and closes on Close, Esc or loading another workflow.
	 * IMM-3234: a step's output field may be promoted to a workflow variable, read as {{name}} by the steps after it. The
	 * panel lists the variables under the inputs (a click finds the step); a promoted field renamed renames the variable
	 * and rewrites {{old}} in the same edit; a {{name}} of a variable never creates an input; and a save writes the
	 * inputs that take a name a saved step still promotes after the steps, the other inputs before them (one renamed onto
	 * such a name kept under its old name meanwhile), with the second list journalled so a reload finishes it.
	 * IMM-3246: the workflow's declared outputs are listed under the variables, edited there, kept for undo and redo with
	 * the flow and the inputs, and saved by the same queue through the workflow PATCH, after the steps they are taken
	 * from (they wait, with the reason, while one has a problem). Export YAML in the toolbar flushes the queue, then
	 * downloads the file; "Back to workflows" in the title bar goes to the organization's list.
	 */
	type View =
		| { kind: 'loading' }
		| { kind: 'error'; message: string }
		| { kind: 'missing' }
		| { kind: 'ready'; workflow: Workflow; orgRef: string; editable: boolean; groupsFailed?: boolean; unfinishedSwitch?: boolean; reasons?: string[] };

	/**
	 * IMM-3201: an editor state undo and redo go back and forth between: the flow and the inputs, the server records of
	 * the steps a change from it deleted (by editor id, so undo re-creates them with the settings the editor does not
	 * show), and the input rename that made it, if one did (undo journals the reverse rename). `placeholder`: the
	 * state at load of a workflow with no steps, whose first step is a placeholder the server does not have; back at
	 * it, the save deletes the steps rather than writing the placeholder.
	 */
	type Entry = { flow: Flow; inputs: InputDraft[]; outputs: OutputDraft[]; sections: SectionDraft[]; kept: Map<string, WorkflowStep>; rename?: Rename; placeholder?: true };

	let view = $state<View>({ kind: 'loading' });
	/** The graph being edited. */
	let flow = $state<Flow>(emptyFlow());
	let status = $state<SaveStatus>({ kind: 'idle' });
	/** IMM-3199: the workflow's inputs being edited, and the list the server holds (as a PATCH would send it). */
	let inputs = $state<InputDraft[]>([]);
	let savedInputs: WorkflowDeclaredInputIn[] = [];
	/** IMM-3246: the declared outputs being edited, what the server holds (outputsKey), and its missing_output_source warnings at load. */
	let outputs = $state<OutputDraft[]>([]);
	let savedOutputs = '';
	let outputWarnings = $state<GraphWarning[]>([]);
	/**
	 * IMM-3259: the workflow's sections being edited, what the server holds, whether the person edited them since the last
	 * write (else a step delete or move that made the server move or drop one is taken from the server), and the section
	 * just added, whose name opens for editing.
	 */
	let sections = $state<SectionDraft[]>([]);
	let savedSections: WorkflowSection[] = [];
	let sectionsTouched = false;
	let sectionFocus = $state<string | null>(null);
	/** IMM-3246: the outputs of the workflows top-level Workflow steps call, by id, once read. */
	let calleeOutputs = $state<Map<string, WorkflowDeclaredOutput[]> | undefined>(undefined);
	/** IMM-3246: Export YAML running, and why the last one failed. */
	let exporting = $state(false);
	let exportError = $state('');
	/** IMM-3199: input renames whose prompt rewrite is not yet on the server, in order (journalled while it is not). */
	let renames: Rename[] = [];
	/** IMM-3199: opened from a parent, a rename may break the parent's for-each map: said under the inputs. */
	let renameHint = $state('');
	/** IMM-3201: the states before each change, and those undo left; the present one's kept records and rename. */
	let undoStack = $state.raw<History<Entry>>(emptyHistory());
	let current: Pick<Entry, 'kept' | 'rename' | 'placeholder'> = { kept: new Map() };
	/** IMM-3201: the state before an outcome, field or input added and not yet named: its add and its name are one entry. */
	let unnamed = $state.raw<Entry | null>(null);
	/**
	 * IMM-3201: the name being given to an added item, finished before any other edit is computed (see Naming): pressing a
	 * step's grip or Delete does not blur the name field, so without this the edit would land between the add and its
	 * name, splitting them into two undo entries or keeping the blank item.
	 */
	const naming = namingRegistry();
	setContext(NAMING, naming);
	/** IMM-3201: deleted steps undo brought back, by editor id, with their server records: planSave re-creates them from these. */
	let restore = new Map<string, WorkflowStep>();

	// What the server holds and how editor ids map onto it: plain values, not drawn.
	let saved: Saved = { steps: [], links: [], groups: [] };
	let ids: Ids = { steps: new Map(), fields: new Map(), answers: new Map(), groups: new Map() };
	let api: {
		steps: WorkflowStepsRegistry;
		links: WorkflowLinksRegistry;
		groups: WorkflowGroupsRegistry;
		journal: SaveJournal;
		/** IMM-3261: the type switches a save has begun and not finished. */
		switches: SwitchJournal;
		/** IMM-3199: the whole inputs list, saved with the workflow PATCH. */
		inputs: (list: WorkflowDeclaredInputIn[]) => Promise<unknown>;
		renames: RenameJournal;
		/** IMM-3234: the inputs list a save's second inputs write is still to send. */
		deferred: InputsJournal;
		/** IMM-3246: the whole outputs list, saved with the workflow PATCH. */
		outputs: (list: WorkflowDeclaredOutputIn[]) => Promise<unknown>;
		/** IMM-3259: the whole sections list, saved with the workflow PATCH; the answer is the workflow as stored. */
		sections: (list: WorkflowSectionIn[]) => Promise<Workflow>;
		/** IMM-3259: the workflow as stored, read after the steps are written (the server moves or drops a section whose step went). */
		workflow: () => Promise<Workflow>;
	} | null = null;
	let dirty = false;
	let running = false;
	let again = false;
	/** The save being written, to wait on (IMM-3191). */
	let inflight: Promise<void> = Promise.resolve();
	/** IMM-3191: the organization's workflows, read once when a for-each needs them. */
	let workflowsApi: WorkflowsRegistry | null = null;
	let orgId = '';
	let workflowList: Promise<Workflow[]> | null = null;
	/** IMM-3191: the workflow this one was opened from (?parent=), its name once read. */
	let parent = $state<{ href: string; name: string | null } | null>(null);
	/** IMM-3191: why the last move to another workflow did not happen (its edits could not be saved first). */
	let leaveError = $state('');
	/** IMM-3191: a move away waiting on the save, so a second one does not start another. */
	let leaving = false;
	/** The latest load: an earlier one that finishes after it changes nothing (IMM-3191). */
	let loads = 0;
	/** IMM-3212: the run started from here (IMM-3213 and IMM-3214 build on it). */
	const run = new EditorRunState();
	/**
	 * IMM-3212: the organization's projects where the person may run workflows and read runs; null while read, and
	 * 'failed' when the read failed.
	 */
	let runProjects = $state<RunnableProject[] | null | 'failed'>(null);
	/** IMM-3212: the Run dialog open, with the workflow as it will run. */
	let runTarget = $state<ProjectWorkflow | null>(null);
	/** IMM-3212: the load the Run dialog was opened in: a start that answers after another load is dropped. */
	let runLoad = 0;
	let askStop = $state(false);
	let stopError = $state('');
	/** IMM-3213: the run is shown on the graph (run mode) until Back to editing. */
	let showRun = $state(false);
	/** IMM-3213: run mode: a run is shown, and every edit is off. */
	const runMode = $derived(showRun && run.current !== null);
	/** IMM-3213: the time now, ticking each second while the run is live, for the times so far. */
	let now = $state(Date.now());
	/** IMM-3213: the gates whose answers are being sent, by execution id, and each gate's last failure. */
	let gateBusy = $state<Record<string, boolean>>({});
	let gateErrors = $state<Record<string, string>>({});
	/** IMM-3229: each for-each's item picked in its strip, by selection key (itemKey); unpicked shows runGraph's default. */
	let itemPicks = $state<Record<string, number>>({});
	/**
	 * IMM-3214: the agent stream open in the popout: the session, the editor id of its step (for the card's highlight,
	 * when the editor has it), the name shown, the run's project, and what had focus when it opened (focus goes back there).
	 * IMM-3229: `runID`, the run its execution is of (a body step's item run), so the highlight stays on that item.
	 */
	let stream = $state<{ sessionID: string; stepID?: string; runID?: string; name: string; project: RunnableProject; opener: HTMLElement | null } | null>(null);
	/** IMM-3214: the organization's slug, which the session's reads send. */
	let orgSlug = $state('');
	/** IMM-3214: the floating toolbar and inputs, which the stream panel stays below. */
	let floatEl = $state<HTMLElement>();
	/** IMM-3257: the graph's scrolling box, which the navigator follows and scrolls. */
	let graphAreaEl = $state<HTMLElement>();
	/**
	 * IMM-3256: the search: open, the text typed, the text searched (`searchTerm`, a short debounce behind), the current
	 * match, and each called workflow's name (read once the search needs them).
	 */
	let searchOpen = $state(false);
	let searchQuery = $state('');
	let searchTerm = $state('');
	let searchAt = $state(0);
	let searchButton = $state<HTMLButtonElement>();
	let editorEl = $state<HTMLElement>();
	let calleeNames = $state<Map<string, string> | undefined>(undefined);

	async function load(orgRef: string, workflowID: string, parentID: string | null) {
		const mine = ++loads;
		// IMM-3191: the route is reused between workflows, so the page is not left: the edits to the workflow shown
		// reach the server before another takes its place, or it stays with the reason.
		if (api && (dirty || running)) {
			const why = await saveFirst();
			if (mine !== loads) return;
			if (why) {
				leaveError = `Not opened: this workflow's edits are not saved. ${why}`;
				return;
			}
		}
		view = { kind: 'loading' };
		api = null;
		dirty = false;
		renames = [];
		renameHint = '';
		undoStack = emptyHistory();
		current = { kept: new Map() };
		unnamed = null;
		sections = [];
		savedSections = [];
		sectionsTouched = false;
		sectionFocus = null;
		restore = new Map();
		workflowList = null;
		leaveError = '';
		exportError = '';
		calleeOutputs = undefined;
		calleeNames = undefined;
		run.reset();
		showRun = false;
		gateBusy = {};
		gateErrors = {};
		itemPicks = {};
		runProjects = null;
		runTarget = null;
		askStop = false;
		stopError = '';
		// IMM-3214: another workflow's editor does not keep this one's agent stream.
		stream = null;
		// IMM-3191: only a workflow id; anything else gets no link back.
		parent = parentID && isUUID(parentID) ? { href: `/orgs/${orgRef}/workflows/${parentID}/editor`, name: null } : null;
		try {
			const org = (await listOrganizations()).find((o) => o.slug === orgRef || o.id === orgRef);
			if (mine !== loads) return;
			if (!org) {
				view = { kind: 'missing' };
				return;
			}
			void loadRunProjects(org.id, mine);
			const stepsApi = workflowStepsRegistry(org.id, workflowID);
			const linksApi = workflowLinksRegistry(org.id, workflowID);
			const groupsApi = workflowGroupsRegistry(org.id, workflowID);
			orgId = org.id;
			orgSlug = org.slug;
			workflowsApi = workflowsRegistry(org.id);
			// IMM-3190: a failed groups read loads read-only, not an error: without the groups a save cannot tell them apart.
			let [workflow, steps, graph, groups] = await Promise.all([workflowsApi.get(workflowID), stepsApi.list(), linksApi.list(), groupsApi.list().catch(() => null)]);
			if (mine !== loads) return;
			// The parent's name, best effort: without it the link reads Back (IMM-3191).
			if (parent && parentID) {
				const link = parent;
				workflowsApi.get(parentID).then(
					(p) => parent === link && link && (parent = { ...link, name: p.name }),
					() => {}
				);
			}
			// IMM-3261: a type switch the page died in the middle of. When this page can edit, it is finished before the
			// flow is drawn (the old step retired, the links moved, the old step removed); else only said, and nothing is
			// written. An entry that no longer fits the server is dropped.
			const switchJournal = storedSwitches(workflowID);
			const gone = new Set(openSwitches(switchJournal.read(), steps).map((e) => e.from));
			const probe = fromServer(steps.filter((st) => !gone.has(st.id)), graph.links.filter((l) => !gone.has(l.from_step_id) && !gone.has(l.to_step_id ?? '')));
			const settled = await settleSwitches(workflowID, switchJournal, { steps: stepsApi, links: linksApi, groups: groupsApi }, { steps, groups, editable: probe.editable }, () => mine === loads);
			if (mine !== loads) return;
			const unfinishedSwitch = settled.unfinished;
			if (settled.attempted) {
				[steps, graph] = await Promise.all([stepsApi.list(), linksApi.list()]);
				if (mine !== loads) return;
			}
			const journal = storedJournal(workflowID);
			const loaded = fromServer(steps, graph.links, journal.read());
			// IMM-3197: only entries for steps loaded half way stay; their second write is still to do.
			journal.keep(loaded.resumed);
			const editable = loaded.editable && groups !== null;
			saved = { steps, links: graph.links, groups: groups ?? [] };
			ids = loaded.ids;
			// No steps yet: the placeholder first step, saved once it is edited (IMM-3201: and not while undone back to it).
			flow = steps.length === 0 ? emptyFlow() : loaded.flow;
			if (steps.length === 0) current = { kept: new Map(), placeholder: true };
			inputs = fromServerInputs(workflow.inputs);
			savedInputs = toServerInputs(inputs);
			outputs = fromServerOutputs(workflow.outputs);
			savedOutputs = outputsKey(outputs);
			sections = fromServerSections(workflow.sections, ids.steps);
			savedSections = workflow.sections ?? [];
			outputWarnings = (graph.validation?.warnings ?? []).filter((w) => w.kind === 'missing_output_source');
			const renameJournal = storedRenames(workflowID);
			// IMM-3234: a save that died between its two inputs writes left the second list journalled: it is put back
			// (and saved, the entry kept until that lands), so a renamed input is not lost. Read-only keeps the entry.
			const inputsJournal = storedInputs(workflowID);
			const promoted = new Set(steps.flatMap((st) => (st.output_fields ?? []).filter((f) => f.variable).map((f) => f.name)));
			const deferred = editable ? resumeInputs(inputsJournal.read(), savedInputs, promoted, renameJournal.read()) : null;
			if (deferred) inputs = fromServerInputs(deferred.map((i) => ({ ...i, required: i.required ?? false, description: i.description ?? '' })));
			else if (editable) inputsJournal.write(null);
			// IMM-3199: renames whose inputs reached the server but whose prompts did not: rewrite what still says {{from}}
			// and save it; the entries stay until that save lands. Stale ones are dropped. IMM-3234: against the inputs
			// put back, so a rename finished by them rewrites its prompts too.
			const resumable = pendingRenames(renameJournal.read(), (deferred ?? savedInputs).map((i) => i.name));
			if (editable && resumable.length > 0) {
				const next = resumable.reduce((f, r) => renameInFlow(f, r.from, r.to), flow);
				if (next !== flow) {
					flow = next;
					renames = resumable;
				}
			}
			renameJournal.write(editable ? renames : resumable);
			dirty = false;
			status = { kind: 'idle' };
			const workflows = workflowsApi;
			if (editable) api = { steps: stepsApi, links: linksApi, groups: groupsApi, journal, switches: switchJournal, inputs: (list) => workflows.patch(workflowID, { inputs: list }), renames: renameJournal, deferred: inputsJournal, outputs: (list) => workflows.patch(workflowID, { outputs: list }), sections: (list) => workflows.patch(workflowID, { sections: list }), workflow: () => workflows.get(workflowID) };
			// IMM-3225: why it is read-only, per scope (a for-each's body is named).
			view = { kind: 'ready', workflow, orgRef, editable, reasons: loaded.reasons, ...(groups === null ? { groupsFailed: true } : {}), ...(unfinishedSwitch ? { unfinishedSwitch: true } : {}) };
			if (api && (loaded.resumed.length > 0 || renames.length > 0 || deferred)) {
				dirty = true;
				void save();
			}
		} catch (e) {
			if (mine === loads) view = { kind: 'error', message: workflowErrorText(e, 'read') };
		}
	}

	/** IMM-3212: the projects Run offers (runnableProjects). */
	async function loadRunProjects(organizationID: string, mine: number) {
		try {
			const [me, projects] = await Promise.all([getMe(), listProjects()]);
			if (mine !== loads) return;
			runProjects = runnableProjects(projects, organizationID, projectAccess(me));
		} catch {
			if (mine === loads) runProjects = 'failed';
		}
	}

	$effect(() => {
		const org = page.params.org ?? '';
		const id = page.params.workflowID ?? '';
		const parentID = page.url?.searchParams.get('parent') ?? null;
		// IMM-3191: load() can save first, which reads the flow and the status; only the route may re-run it.
		untrack(() => void load(org, id, parentID));
	});

	/**
	 * A committed change: kept for undo (IMM-3201), shown at once and saved at once. A read-only flow takes none, and
	 * one that changes nothing (IMM-3201: a drop back in place) is neither kept nor saved.
	 * IMM-3201: an add not yet named (`unnamed` add) is shown and saved (paused while unnamed) but not kept; the change
	 * that names it is kept as one entry from the state before the add, and dropping it again (`unnamed` drop) keeps nothing.
	 * IMM-3201: a caller other than the naming itself calls finishNaming() before computing `next` from the flow.
	 */
	function edit(next: Flow, nextInputs: InputDraft[] = inputs, rename?: Rename, draft?: Unnamed, nextOutputs: OutputDraft[] = outputs, nextSections: SectionDraft[] = sections) {
		// IMM-3213: run mode takes no edit.
		if (!api || runMode) return;
		// IMM-3237: a target whose step has gone or moved out of reach falls back to next in the same edit (one undo entry).
		next = fixTargets(next);
		// IMM-3249: a top-level step or for-each renamed takes the outputs' sources with it, in the same edit (one undo entry).
		nextOutputs = renameOutputSources(nextOutputs, flow, next);
		// IMM-3259: a section whose step was deleted or moved into a body goes where the server would put it, in the same edit.
		nextSections = settleSections(nextSections, flow, next);
		if (!rename && sameValue(next, flow) && sameValue(nextInputs, inputs) && sameValue(nextOutputs, outputs) && sameValue(nextSections, sections)) return;
		if (draft === 'drop' && unnamed) {
			unnamed = null;
			show(next, nextInputs, undefined, nextOutputs, nextSections);
			return;
		}
		const before: Entry = unnamed ?? { flow: $state.snapshot(flow), inputs: $state.snapshot(inputs), outputs: $state.snapshot(outputs), sections: $state.snapshot(sections), ...current };
		if (draft === 'add') {
			unnamed = before;
			show(next, nextInputs, undefined, nextOutputs, nextSections);
			return;
		}
		unnamed = null;
		for (const [k, r] of goneRecords(next, saved, ids)) before.kept.set(k, r);
		undoStack = pushHistory(undoStack, before);
		current = { kept: new Map(), ...(rename ? { rename } : {}) };
		show(next, nextInputs, undefined, nextOutputs, nextSections);
	}

	/**
	 * IMM-3201: finishes a name in progress (committed as one entry with its add, or the add dropped when the name is
	 * empty or taken) before another edit; that edit then builds on the flow and inputs it left. The naming component
	 * ignores this for the changes it sends itself, so the naming commit passing through here is not finished twice.
	 */
	function finishNaming() {
		if (api) naming.finish();
	}

	/** IMM-3201: a graph edit built from the flow after any name in progress is finished. */
	function graphEdit(make: () => Flow) {
		finishNaming();
		edit(make());
	}

	/**
	 * IMM-3277: a step or row dropped at a top-level place: the rows and the sections in one edit (one undo entry), the sections
	 * following the drop by position (settleMove), not the key of the step that moved.
	 */
	function moveEdit(move: { stepId: string } | { rowId: string }, target: DropTarget) {
		finishNaming();
		const next = 'rowId' in move ? moveRow(flow, move.rowId, target) : moveStep(flow, move.stepId, target);
		const placed = 'rowId' in move ? move.rowId : target.kind === 'row' ? placedRow(next, move.stepId) : null;
		const nextSections = settleMove(sections, flow, next, placed, target.kind === 'row' ? target.section : undefined);
		if (nextSections !== sections) sectionsTouched = true;
		edit(next, inputs, undefined, undefined, outputs, nextSections);
	}

	/** IMM-3200: a step's edit; a committed prompt creates the inputs its new {{names}} call for (not per keystroke: the card sends a prompt on commit only). */
	function stepEdit(id: string, change: StepChange, draft?: Unnamed) {
		// A read-only view takes no edit, whether or not the graph shows its controls (IMM-3213: nor does run mode).
		if (!api || view.kind !== 'ready' || !view.editable || runMode) return;
		finishNaming();
		let next = updateStep(flow, id, change);
		// IMM-3234: a field just promoted has its name pinned; a promoted field renamed renames its variable, and {{old}}
		// is rewritten where steps read it, in the same edit (one undo takes back both).
		const before = flowSteps(flow).find((s) => s.id === id);
		const after = flowSteps(next).find((s) => s.id === id);
		if (before && after) {
			const settled = settleVariables(before, after, savedName);
			if (settled.step !== after) next = updateStep(next, id, settled.step);
			for (const r of settled.renames) next = renameVariableInFlow(next, r.from, r.to);
		}
		// IMM-3201: the inputs a prompt creates go into the same edit, so one undo takes back the prompt and them together.
		// IMM-3234: a variable's {{name}} creates none.
		const names = variablesOf(next, savedName).map((v) => v.name);
		edit(next, change.prompt !== undefined ? withPromptInputs(inputs, change.prompt, (scopeOfStep(flow, id) ?? null) !== null, names) : inputs, undefined, draft);
	}

	/** IMM-3234: the name a field is saved under on the server, if it has been saved. */
	const savedName = (fieldId: string) => ids.fields.get(fieldId);

	setContext<PromptHelp>(PROMPT_HELP, {
		values: (stepId) => stepValues(flow, stepId, inputs, (fieldId) => ids.fields.get(fieldId)),
		inputCount: () => inputs.length,
		savedName: (fieldId) => ids.fields.get(fieldId),
		// IMM-3227: a call-form for-each's mapping reads what its body reads.
		bodyValues: (rowId) => bodyValues(flow, rowId, inputs, (fieldId) => ids.fields.get(fieldId)),
		// IMM-3234: the variables, and the server's rules for promoting a field, checked before saving.
		variableNames: () => new Set(variablesOf(flow, savedName).map((v) => v.name)),
		variableProblem: (stepId, name) => variableProblem(flow, inputs.map((i) => i.name).filter((n) => n !== ''), stepId, name, savedName)
	});

	// IMM-3243: the names a step's Settings panel offers and the install's resource ceiling, read once per organization
	// when a panel first opens, with the classic editor's loaders.
	let skillNames = $state<NameState>({ ...NO_NAMES, status: 'loading' });
	let profileNames = $state<NameState>({ ...NO_NAMES, status: 'loading' });
	let limitsCeiling = $state<ResourceLimits | null>(null);
	let optionsFor = '';
	const named = (list: StepNameList | null): NameState => (list ? { names: [...new Set(list.names)].sort(), complete: list.complete, status: 'ready' } : NO_NAMES);
	async function loadStepOptions() {
		const org = orgId;
		if (!org || optionsFor === org) return;
		optionsFor = org;
		skillNames = profileNames = { ...NO_NAMES, status: 'loading' };
		const me = await getMe().catch(() => null);
		if (optionsFor !== org) return;
		const { loadSkills, loadProfiles } = stepNameLoaders(me, org);
		void loadSkills().then(
			(l) => optionsFor === org && (skillNames = named(l)),
			() => optionsFor === org && (skillNames = { ...NO_NAMES, status: 'error' })
		);
		void loadProfiles().then(
			(l) => optionsFor === org && (profileNames = named(l)),
			() => optionsFor === org && (profileNames = { ...NO_NAMES, status: 'error' })
		);
		// Only the global Admin may read the ceiling; anyone else gets the server's 422 for a value over it.
		if (isGlobalAdmin(me)) getResourceCeiling().then((c) => optionsFor === org && (limitsCeiling = c), () => {});
	}
	setContext<StepOptions>(STEP_OPTIONS, {
		skills: () => skillNames,
		profiles: () => profileNames,
		ceiling: () => limitsCeiling,
		load: () => void loadStepOptions()
	});

	/** IMM-3199: an edit to the inputs; a rename rewrites {{old}} in the step prompts, saved together. */
	function editInputs(next: InputDraft[], rename?: { from: string; to: string }, draft?: Unnamed) {
		if (!api || runMode) return;
		finishNaming();
		if (rename) journalRename(rename);
		edit(rename ? renameInFlow(flow, rename.from, rename.to) : flow, next, rename, draft);
	}

	/** IMM-3246: an edit to the outputs: one undo entry, saved by the queue. */
	function editOutputs(next: OutputDraft[]) {
		if (!api || runMode) return;
		finishNaming();
		edit(flow, inputs, undefined, undefined, next);
	}

	/** IMM-3259: an edit to the sections (and the flow, when it adds a step): one undo entry, saved by the queue. */
	function editSections(next: SectionDraft[], nextFlow: Flow = flow) {
		if (!api || runMode) return;
		finishNaming();
		sectionsTouched = true;
		edit(nextFlow, inputs, undefined, undefined, outputs, next);
	}

	/** IMM-3259: what the graph does to the sections. */
	const sectionOps: SectionOps = {
		add(rowId) {
			const next = addSection(flow, sections, rowId);
			if (next === sections) return;
			sectionFocus = next.at(-1)?.key ?? null;
			editSections(next);
		},
		addAtEnd() {
			finishNaming();
			const grown = addStep(flow);
			const row = grown.rows.at(-1);
			const next = row ? addSection(grown, sections, row.id) : sections;
			sectionFocus = next === sections ? null : (next.at(-1)?.key ?? null);
			editSections(next, grown);
		},
		// The initial section shown above the first is not a draft: naming or recolouring it creates the real one over those rows.
		rename: (key, name) => editSections(key === INITIAL_KEY ? addSection(flow, sections, flow.rows[0]?.id ?? '', name, shownBands(flow, sections)[0].section.color) : updateSection(sections, key, { name })),
		recolor: (key, color) => editSections(key === INITIAL_KEY ? addSection(flow, sections, flow.rows[0]?.id ?? '', shownBands(flow, sections)[0].section.name, color) : updateSection(sections, key, { color })),
		move: (key, rowId) => editSections(moveSection(flow, sections, key, rowId)),
		remove: (key) => editSections(removeSection(sections, key))
	};

	/** IMM-3199: a rename whose prompt rewrite is still to reach the server. */
	function journalRename(rename: Rename) {
		renames = addRename(renames, rename);
		if (parent) renameHint = `The parent's for-each maps ${rename.from}; update it there.`;
	}

	/**
	 * IMM-3201: shows a state and saves it at once (the queue runs one save at a time). `revive` are server records of
	 * deleted steps undo or redo brings back; a step the flow does not have loses its record, so a new step that
	 * reuses its editor id is created afresh.
	 */
	function show(next: Flow, nextInputs: InputDraft[], revive?: Map<string, WorkflowStep>, nextOutputs: OutputDraft[] = outputs, nextSections: SectionDraft[] = sections) {
		leaveError = '';
		flow = next;
		inputs = nextInputs;
		outputs = nextOutputs;
		sections = nextSections;
		forgetGone(next, ids);
		// IMM-3224: every step and for-each at any depth, as forgetGone, so a body step's record survives undo.
		const present = new Set([...flowSteps(next).map((s) => s.id), ...allRows(next.rows).flatMap((r) => (r.forEach ? [r.id] : []))]);
		for (const [k, r] of revive ?? []) if (!ids.steps.has(k)) restore.set(k, r);
		for (const k of [...restore.keys()]) if (!present.has(k)) restore.delete(k);
		dirty = true;
		void save();
	}

	/** IMM-3201: undo or redo one change; the state comes back and saves like any change. Read-only takes none. */
	function travel(way: 'undo' | 'redo') {
		if (!api || runMode) return;
		// IMM-3201: while an added item is named, undo takes the add back (it is not in the history yet) and redo waits.
		if (unnamed) {
			if (way === 'redo') return;
			const to = unnamed;
			unnamed = null;
			sectionsTouched = true;
			show(markSaved($state.snapshot(to.flow), ids), $state.snapshot(to.inputs), undefined, $state.snapshot(to.outputs), $state.snapshot(to.sections));
			return;
		}
		const now: Entry = { flow: $state.snapshot(flow), inputs: $state.snapshot(inputs), outputs: $state.snapshot(outputs), sections: $state.snapshot(sections), ...current };
		const moved = way === 'undo' ? undoHistory(undoStack, now) : redoHistory(undoStack, now);
		if (!moved) return;
		const to = moved.state;
		// The steps this move deletes, kept with the state that has them, so the opposite move brings them back.
		for (const [k, r] of goneRecords(to.flow, saved, ids)) now.kept.set(k, r);
		undoStack = moved.history;
		current = { kept: to.kept, ...(to.rename ? { rename: to.rename } : {}), ...(to.placeholder ? { placeholder: true as const } : {}) };
		// IMM-3201: an undone rename is the reverse rename; a redone one the rename again. Both journal as a rename does.
		const rename = way === 'undo' ? (now.rename ? { from: now.rename.to, to: now.rename.from } : undefined) : to.rename;
		if (rename) journalRename(rename);
		// IMM-3259: undo or redo brings the sections of that state back, to be written whole.
		sectionsTouched = true;
		show(markSaved($state.snapshot(to.flow), ids), $state.snapshot(to.inputs), to.kept, $state.snapshot(to.outputs), $state.snapshot(to.sections));
	}

	/** IMM-3201: Ctrl or Cmd+Z and the redo keys, outside a text field (where the browser's own text undo runs) or a select. */
	function historyKeys(e: KeyboardEvent) {
		// IMM-3212: not while the Run dialog or the Stop confirm is open.
		// IMM-3213: nor in run mode.
		if (!api || e.defaultPrevented || runTarget || askStop || runMode) return;
		const way = historyKey(e);
		if (!way) return;
		e.preventDefault();
		travel(way);
	}

	/** Writes what changed since the last save. One save at a time: an edit during it saves again after. */
	async function save() {
		if (!api || !dirty) return;
		// IMM-3249: an Export YAML refusal is about the edits as they were; the next save clears it.
		exportError = '';
		if (running) {
			again = true;
			return;
		}
		// IMM-3201: back at a stepless workflow's placeholder, the server is to have no steps again.
		const target = current.placeholder ? { rows: [] } : $state.snapshot(flow);
		const plan = planSave(target, saved, ids, restore);
		// IMM-3199: the inputs as the server would take them; sent whole when they differ from what it holds.
		const list = toServerInputs($state.snapshot(inputs));
		const inputsChanged = JSON.stringify(list) !== JSON.stringify(savedInputs);
		// IMM-3199: steps paused on a problem still let the inputs save; the steps wait.
		const paused = 'problem' in plan ? plan.problem : null;
		const ops = 'problem' in plan ? [] : plan.ops;
		// A rename waits with them: the server would declare the new name while the prompts still say {{old}} (IMM-3199).
		if (paused !== null && (!inputsChanged || renames.length > 0)) {
			// IMM-3201: said only when the inputs held back declare a renamed input's new name, not for any other edit.
			const renaming = inputsChanged && renames.some((r) => list.some((i) => i.name === r.to) && !savedInputs.some((i) => i.name === r.to));
			status = { kind: 'paused', message: renaming ? `${paused} The renamed input waits with it.` : paused };
			return;
		}
		// IMM-3246: the outputs as the server would take them; sent whole, after the steps, when they differ from what it
		// holds. One with a problem holds them back (the steps and inputs still save), said in the status.
		const outs = $state.snapshot(outputs);
		const outsKey = outputsKey(outs);
		const outputsChanged = outsKey !== savedOutputs;
		const outputsHeld = outputsChanged ? heldOutputs(target, outs) : null;
		if (outputsHeld !== null && paused === null && ops.length === 0 && !inputsChanged) {
			status = { kind: 'paused', message: outputsHeld };
			return;
		}
		// IMM-3259: the sections as the server would take them; written whole, after the steps, only when the person edited
		// them and they differ from what it holds (a save with no edit to them writes nothing).
		const secs = $state.snapshot(sections);
		const sectionsChanged = sectionsTouched && !sameSections(toServerSections(target, secs, ids.steps, savedIds()).list, savedSections);
		const sent = renames;
		dirty = false;
		if (ops.length === 0 && !inputsChanged && !outputsChanged && !sectionsChanged) {
			sectionsTouched = false;
			finished(sent);
			if (status.kind !== 'idle') status = { kind: 'saved' };
			return;
		}
		running = true;
		status = { kind: 'saving' };
		let done = () => {};
		inflight = new Promise((r) => (done = r));
		try {
			const writeInputs = async (a: NonNullable<typeof api>, these: typeof list) => {
				// IMM-3199: journalled first, so a page that dies between the two writes finishes the prompts on reload.
				if (sent.length > 0) a.renames.write(sent);
				try {
					await a.inputs(these);
				} catch (e) {
					throw new SaveFailed(`The inputs were not saved. ${workflowErrorText(e, 'change')}`);
				}
				savedInputs = these;
				// IMM-3234: the server holds the whole list: no second write is left to finish.
				if (these === list) a.deferred.write(null);
			};
			// IMM-3234: an input taking the name a saved step still promotes waits for the steps, which free it; the
			// other inputs go first, so an input given up (removed or renamed) frees its name for a step promoting it. One
			// renamed onto such a name is kept under its old name meanwhile (firstInputs), unless the steps promote that.
			// The whole list is journalled first, so a page that dies before the second write has a reload finish it.
			const promoted = new Set(saved.steps.flatMap((st) => (st.output_fields ?? []).filter((f) => f.variable).map((f) => f.name)));
			const planned = new Set(variablesOf(target, savedName).map((v) => v.name));
			const early = ops.length > 0 ? firstInputs(list, savedInputs, promoted, planned, sent) : list;
			const inputsLast = inputsChanged && JSON.stringify(early) !== JSON.stringify(list);
			if (inputsLast) api.deferred.write(list);
			if (inputsChanged && (!inputsLast || JSON.stringify(early) !== JSON.stringify(savedInputs))) await writeInputs(api, early);
			if (ops.length > 0) await applyPlan(ops, saved, ids, api.steps, api.links, api.journal, api.groups, api.switches);
			if (inputsLast) await writeInputs(api, list);
			// IMM-3246: after the steps, so a source just added is on the server; not while the steps wait.
			if (outputsChanged && outputsHeld === null && paused === null) {
				const body = toServerOutputs(outs, outputSources(target, savedName, calleeOutputs));
				try {
					await api.outputs(body);
				} catch (e) {
					throw new SaveFailed(`The outputs were not saved. ${workflowErrorText(e, 'change')}`);
				}
				savedOutputs = outsKey;
				// The server checked every source as it saved them: the warnings read at load no longer apply.
				outputWarnings = [];
			}
			// IMM-3259: after the steps, and not while they wait.
			if (paused === null && (ops.length > 0 || sectionsChanged)) await saveSections(api, target, ops.length > 0);
			if (paused !== null) {
				dirty = true;
				status = { kind: 'paused', message: paused };
			} else if (outputsChanged && outputsHeld !== null) {
				dirty = true;
				finished(sent);
				status = { kind: 'paused', message: outputsHeld };
			} else {
				finished(sent);
				status = { kind: 'saved' };
			}
		} catch (e) {
			dirty = true;
			status = { kind: 'error', message: e instanceof SaveFailed ? e.message : 'Something went wrong. Please try again.' };
		} finally {
			running = false;
			// Outcomes now saved as answers stay named whatever they are called (IMM-3197).
			flow = markSaved(flow, ids);
			done();
		}
		if (again) {
			again = false;
			save();
		}
	}

	/** IMM-3259: the ids of the sections the server holds. */
	const savedIds = () => new Set(savedSections.map((x) => x.id));

	/**
	 * IMM-3259: the sections, once the steps are written. The server moves or drops a section whose first step was deleted
	 * or moved into a body, so the workflow is read back after step writes (`reload`): the sections shown are its answer,
	 * unless the person edited them, whose whole list is then written, and its answer gives the new sections their ids.
	 */
	async function saveSections(a: NonNullable<typeof api>, target: Flow, reload: boolean) {
		if (reload) {
			try {
				savedSections = (await a.workflow()).sections ?? [];
			} catch (e) {
				throw new SaveFailed(`The sections were not read back. ${workflowErrorText(e, 'read')}`);
			}
		}
		const secs = $state.snapshot(sections);
		const touched = sectionsTouched;
		const want = toServerSections(target, secs, ids.steps, savedIds());
		// A whole-list PATCH would drop a section whose step has no server id yet: wait for the steps.
		if (!want.complete) throw new SaveFailed('The sections wait for their steps to be saved.');
		if (touched && !sameSections(want.list, savedSections)) {
			// Edits that land during the write set it again and save once more.
			sectionsTouched = false;
			try {
				savedSections = (await a.sections(want.list)).sections ?? [];
			} catch (e) {
				sectionsTouched = true;
				throw new SaveFailed(`The sections were not saved. ${workflowErrorText(e, 'change')}`);
			}
			// The new sections now have ids.
			sections = sections.map((d) => {
				const at = want.keys.indexOf(d.key);
				const stored = at < 0 ? undefined : savedSections.find((x) => x.first_step_id === want.list[at].first_step_id);
				return stored && d.id === undefined ? { ...d, id: stored.id } : d;
			});
		} else if (touched) {
			sectionsTouched = false;
		} else if (reload && !dirty) {
			sections = fromServerSections(savedSections, ids.steps);
		}
	}

	/** IMM-3246: why the outputs can't be saved yet (the first output with a problem), or null. */
	function heldOutputs(target: Flow, list: OutputDraft[]): string | null {
		const problems = outputProblems(target, list, outputSources(target, savedName, calleeOutputs), calleeOutputs);
		const at = problems.findIndex((p) => p !== null);
		return at < 0 ? null : `The outputs wait for ${list[at].name}: ${problems[at]}`;
	}

	/** IMM-3199: these renames' prompts are on the server: out of the list and the journal. */
	function finished(sent: Rename[]) {
		if (sent.length === 0) return;
		renames = renames.filter((r) => !sent.includes(r));
		api?.renames.write(renames);
	}

	/**
	 * Saves what is waiting now, before leaving for another workflow's editor (IMM-3191). Null once the server holds
	 * every edit, else why not: the pause or the failure the title bar shows.
	 */
	async function saveFirst(): Promise<string | null> {
		if (!api) return "This workflow can't be saved here.";
		// IMM-3191: an edit that lands while saving leaves it dirty with no failure to show: save once more.
		for (let attempt = 0; attempt < 2; attempt++) {
			while (running) await inflight;
			await save();
			while (running) await inflight;
			if (!dirty) return null;
			if (status.kind === 'paused' || status.kind === 'error') break;
		}
		if (status.kind === 'paused' || status.kind === 'error') return status.message;
		return 'You edited while saving; try again.';
	}

	/** The organization's workflows, read once (IMM-3191); a failed read is tried again next time. */
	function allWorkflows(): Promise<Workflow[]> {
		if (!workflowsApi) return Promise.reject(new Error('not loaded'));
		workflowList ??= workflowsApi.list().catch((e) => {
			workflowList = null;
			throw e;
		});
		return workflowList;
	}

	/** A workflow name no workflow of the organization has, ignoring case, within the server's 100 characters (IMM-3191). */
	function freeName(base: string, taken: Workflow[]): string {
		const names = new Set(taken.map((w) => w.name.toLowerCase()));
		const cut = (suffix: string) => Array.from(base).slice(0, 100 - Array.from(suffix).length).join('').trimEnd() + suffix;
		let name = cut('');
		for (let i = 2; names.has(name.toLowerCase()); i++) name = cut(` ${i}`);
		return name;
	}

	const childHref = (orgRef: string, parentID: string, id: string) => `/orgs/${orgRef}/workflows/${id}/editor?parent=${parentID}`;

	/** What the for-each bodies need (IMM-3191): workflows to pick, previews, and leaving to edit one, saved first. */
	const calls = $derived.by((): ForEachCalls | undefined => {
		if (view.kind !== 'ready') return undefined;
		const { workflow, orgRef } = view;
		const href = (id: string) => childHref(orgRef, workflow.id, id);
		return {
			workflows: async () => (await allWorkflows()).filter((w) => w.id !== workflow.id),
			steps: async (id) => [...(await workflowStepsRegistry(orgId, id).list())].sort((a, b) => a.position - b.position).map((s) => s.name),
			href,
			async open(id) {
				finishNaming();
				if (api) {
					const why = await saveFirst();
					if (why) return why;
				}
				await goto(href(id));
				return null;
			},
			async create(id) {
				finishNaming();
				const why = await saveFirst();
				if (why) return why;
				// IMM-3224: a for-each at any depth. IMM-3227: or a Workflow step, by its step id.
				const row = allRows(flow.rows).find((r) => r.id === id);
				const step = row ? undefined : flowSteps(flow).find((s) => s.id === id && isWorkflowStep(s));
				if (!workflowsApi || (!row?.forEach && !step)) return step ? 'That step is gone.' : 'That for-each is gone.';
				// IMM-3227: a Workflow step in a body takes the item, as a for-each's callee does; outside one it takes nothing.
				const takesItem = row?.forEach !== undefined || (scopeOfStep(flow, id) ?? null) !== null;
				const base = row?.forEach ? `${workflow.name} · for each ${forEachSource(flow, row)?.field.label.trim() || 'item'}` : `${workflow.name} · ${step!.title.trim() || UNTITLED}`;
				let created: Workflow;
				try {
					const name = freeName(base, await allWorkflows());
					// One input, the item: a for-each over a list of text hands each item over as text.
					created = await workflowsApi.create({ name, ...(takesItem ? { inputs: [{ name: 'item', label: 'Item', required: true }] } : {}) });
				} catch (e) {
					return workflowErrorText(e, 'create');
				}
				workflowList = null;
				// IMM-3227: merged into the mapping Change kept, as a pick is.
				const start: Record<string, string> = takesItem ? { item: ITEM } : {};
				if (row?.forEach) {
					const fe = row.forEach;
					graphEdit(() => updateRow(flow, id, { forEach: { ...fe, workflowId: created.id, inputMap: keepMap(start, fe.inputMap) } }));
				} else graphEdit(() => updateStep(flow, id, { callWorkflowId: created.id, inputMap: keepMap(start, step!.inputMap ?? {}) }));
				const after = await saveFirst();
				if (after) return `${after} ${created.name} was created; its link will save when the editor can save.`;
				await goto(href(created.id));
				return null;
			}
		};
	});

	// IMM-3209: a phone starts the floating panel collapsed.
	onMount(() => narrow.watch());
	// IMM-3212: no reads of the run once the page is gone, even for a start that answers later.
	onMount(() => () => run.dispose());
	// IMM-3212: the Stop confirm is only for a live run; it closes when the run ends.
	$effect(() => {
		if (!run.live) untrack(() => (askStop = false));
	});

	/** IMM-3212: opens the Run dialog with the workflow's inputs as the flush will save them. */
	function openRun() {
		if (view.kind !== 'ready') return;
		finishNaming();
		const w = view.workflow;
		const declared = toServerInputs($state.snapshot(inputs)).map((i) => ({ name: i.name, label: i.label, required: i.required ?? false, description: i.description ?? '' }));
		runTarget = { id: w.id, name: w.name, description: w.description ?? '', inputs: declared };
		runLoad = loads;
	}

	/** IMM-3212: a run the dialog started, unless another workflow loaded meanwhile (the page gone: run.dispose). */
	function runStarted(project: RunnableProject, detail: WorkflowRunDetail) {
		if (runLoad !== loads) return;
		runTarget = null;
		run.started(project, detail);
		// IMM-3213: the new run is shown on the graph. IMM-3229: with each for-each on its default item.
		gateErrors = {};
		itemPicks = {};
		showRun = true;
	}

	/** IMM-3213: back to run mode for the run last shown (the status line's Show run). */
	function showRunAgain() {
		if (!run.current) return;
		gateErrors = {};
		showRun = true;
	}

	/** IMM-3213: leaves run mode; a live run carries on, read in the background so Stop stays right. */
	function backToEditing() {
		showRun = false;
		gateErrors = {};
	}

	// IMM-3213: the clock for the times so far, only while the run is live; stopped with the page.
	$effect(() => {
		if (!run.live) return;
		now = Date.now();
		const t = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(t);
	});

	/** IMM-3213: the run's state on the graph: each card's and container's, mapped through the editor's server ids. */
	const shownRun = $derived(runMode && run.current ? runGraph(flow, (id) => ids.steps.get(id), run.current.detail, { children: run.children, selected: itemPicks }) : null);
	// IMM-3229: the child runs the shown bodies need (each selected item's), read and polled with the run; none outside run mode.
	$effect(() => {
		const follow = shownRun?.follow ?? [];
		untrack(() => run.watch(follow));
	});
	/** IMM-3213: a run's page (the run itself, or a for-each item's child run) in the project it runs in. */
	const runHref = (project: RunnableProject) => (runID: string) => projectWorkflowsHref(project, { run: runID });
	const graphRun = $derived<GraphRun | undefined>(shownRun && run.current ? { graph: shownRun, now, menu: stepMenu, runHref: runHref(run.current.project), streaming: stream?.stepID, streamingRun: stream?.runID, childErrors: run.childErrors, answerOf: (id) => ids.answers.get(id), onitem: (key, index) => (itemPicks = { ...itemPicks, [key]: index }) } : undefined);

	/** IMM-3213: a step's gate, waiting or just answered (a failure stays shown). */
	function gateOf(card: CardRun): GateAnswer | undefined {
		const last = card.last;
		if (!last || !run.current || (last.status !== 'waiting' && !gateErrors[last.id])) return undefined;
		const id = last.id;
		// IMM-3229: a body step's gate is in its item's child run, as that run's snapshot holds it.
		const runID = card.runID;
		return {
			step: card.step ?? (run.current.detail.snapshot?.steps ?? []).find((s) => s.id === card.serverId),
			busy: gateBusy[id] === true,
			error: gateErrors[id] || null,
			onanswer: (answerID, comment, output) => void answerGate(id, answerID, comment, output, runID)
		};
	}

	/**
	 * IMM-3213: sends a gate's answer; a 409 says "Already answered." and the run is read again (EditorRunState.answer).
	 * IMM-3229: `runID`, the run the gate is in (a body's item run), else the run shown.
	 */
	async function answerGate(executionID: string, answerID: string, comment: string, output: Record<string, unknown>, runID?: string) {
		// One answer per gate at a time; another gate's answer goes on its own.
		if (gateBusy[executionID]) return;
		gateBusy = { ...gateBusy, [executionID]: true };
		gateErrors = { ...gateErrors, [executionID]: '' };
		const why = await run.answer(executionID, { answer_id: answerID, ...(comment ? { comment } : {}), output }, runID);
		const next = { ...gateBusy };
		delete next[executionID];
		gateBusy = next;
		gateErrors = { ...gateErrors, [executionID]: why ?? '' };
	}

	/**
	 * IMM-3213: "Open agent stream" in a step's hover menu: the execution, its session and the run's project. IMM-3214:
	 * opens it in the popout, or switches the open popout to it. IMM-3229: `runID`, the run the execution is of (the card's
	 * `runID`), so only that item's card is highlighted.
	 */
	function openStream(execution: WorkflowRunStep, sessionID: string, project: RunnableProject, runID?: string) {
		const stepID = [...ids.steps].find(([, serverID]) => serverID === execution.step_id)?.[0];
		const title = stepID ? flowSteps(flow).find((s) => s.id === stepID)?.title : undefined;
		const active = document.activeElement;
		// A switch keeps the first opener: focus goes back to where the person was before the popout.
		const opener = stream?.opener ?? (active instanceof HTMLElement && active !== document.body ? active : null);
		stream = { sessionID, stepID, runID, name: title || execution.step_name || UNTITLED, project, opener };
	}

	/** IMM-3214: closes the popout; focus goes back to its opener, or to the card's run badge when the opener is gone (a hover menu). */
	function closeStream() {
		const open = stream;
		if (!open) return;
		const badge = document.querySelector<HTMLElement>('[data-streaming] .run-badge');
		stream = null;
		// The panel goes now: a phone's sheet makes the page inert, and nothing inert takes focus.
		flushSync();
		const back = open.opener?.isConnected ? open.opener : badge;
		back?.focus({ preventScroll: true });
	}

	/** IMM-3212: the edits reach the server before the run starts; null once they have, else why not. */
	async function flushForRun(): Promise<string | null> {
		finishNaming();
		return saveFirst();
	}

	/**
	 * IMM-3246: Export YAML (IMM-3083): the edits reach the server first, as before a run, then the file the export
	 * route gives is saved under its filename. Not exported, with the reason, when the edits can't be saved.
	 */
	async function exportYaml() {
		if (view.kind !== 'ready' || !workflowsApi || exporting) return;
		const api = workflowsApi;
		const id = view.workflow.id;
		const mine = loads;
		exporting = true;
		exportError = '';
		try {
			// IMM-3247: a read-only view has no edits to save first, and no way to save them.
			const why = view.editable ? await flushForRun() : null;
			if (mine !== loads) return;
			if (why) {
				exportError = `Not exported: this workflow's edits are not saved. ${why}`;
				return;
			}
			const { filename, file } = await api.exportYaml(id);
			if (mine === loads) saveFile(file, filename);
		} catch (e) {
			if (mine === loads) exportError = workflowErrorText(e, 'read');
		} finally {
			exporting = false;
		}
	}

	async function stopRun() {
		stopError = '';
		const why = await run.stop();
		if (why) stopError = why;
		else askStop = false;
	}

	/** IMM-3212: Run, held with the reason when no project qualifies; Stop while the run is live. */
	const runButton = $derived.by((): RunButton | undefined => {
		if (run.live) return { mode: 'stop', busy: run.stopping, onclick: () => ((stopError = ''), (askStop = true)) };
		if (runProjects === null) return undefined;
		if (runProjects === 'failed') return { mode: 'run', blocked: "Your projects couldn't be read, so this workflow can't be run here. Reload to try again.", onclick: () => {} };
		if (runProjects.length === 0) return { mode: 'run', blocked: 'None of your projects in this organization lets you both run workflows and read their runs.', onclick: () => {} };
		return { mode: 'run', onclick: openRun };
	});
	const used = $derived(usedInputs(flow, inputs));
	/**
	 * IMM-3234: the variables the panel lists under the inputs: each name, the step and field it comes from, the field's
	 * description as the server holds it, and the for-each whose body it belongs to.
	 */
	const variableRows = $derived(
		variablesOf(flow, savedName).map((v) => {
			const record = saved.steps.find((st) => st.id === ids.steps.get(v.stepId));
			const stored = ids.fields.get(v.fieldId);
			const description = (record?.output_fields ?? []).find((f) => f.name === stored)?.description ?? '';
			return { name: v.name, stepId: v.stepId, fieldId: v.fieldId, step: v.stepTitle, field: v.label, description, forEach: v.forEach };
		})
	);

	/** IMM-3234: a variable's row pressed: its step scrolled into view and outlined for a moment. */
	function locate(stepId: string) {
		const cell = document.querySelector<HTMLElement>(`[data-step-id="${CSS.escape(stepId)}"]`);
		if (!cell) return;
		cell.scrollIntoView?.({ block: 'center', inline: 'center', behavior: 'smooth' });
		cell.setAttribute('data-located', '');
		setTimeout(() => cell.removeAttribute('data-located'), 1600);
	}
	const prompted = $derived(placeholders(flow));
	/** IMM-3246: what the panel's outputs section shows: the outputs, their sources and problems, and the load's warnings. */
	const outputSourceList = $derived(outputSources(flow, savedName, calleeOutputs));
	const outputsHelp = $derived({
		list: outputs,
		sources: outputSourceList,
		problems: outputProblems(flow, outputs, outputSourceList, calleeOutputs),
		warnings: outputWarnings,
		onchange: editOutputs
	});
	/**
	 * IMM-3246: a top-level Workflow step offers its called workflow's outputs as sources: the organization's workflows
	 * are read once one needs them (a failed read leaves those sources unchecked, as the server checks them on save).
	 */
	$effect(() => {
		if (view.kind !== 'ready' || calleeOutputs) return;
		const callees = flow.rows.flatMap((r) => r.steps).filter((st) => isWorkflowStep(st) && st.callWorkflowId);
		if (callees.length === 0) return;
		const mine = loads;
		untrack(() => {
			Promise.resolve()
				.then(allWorkflows)
				.then(
					(list) => mine === loads && (calleeOutputs = new Map(list.map((w) => [w.id, w.outputs ?? []]))),
					() => {}
				);
		});
	});

	/**
	 * IMM-3191: a move in the app to another workflow's editor reuses this page, so neither onDestroy nor beforeunload
	 * runs. With edits not yet saved it is held, the edits saved, then made again; when they can't be saved it stays,
	 * saying why. Leaving the app altogether is beforeunload's.
	 */
	beforeNavigate((nav) => {
		if (nav.willUnload || !nav.to || !unsaved()) return;
		const from = nav.from?.url;
		const to = nav.to.url;
		if (from && from.pathname === to.pathname && from.search === to.search) return;
		nav.cancel();
		if (leaving) return;
		leaving = true;
		const delta = nav.type === 'popstate' ? nav.delta : undefined;
		saveFirst()
			.then(async (why) => {
				if (why) {
					// IMM-3191: a failing or paused save must not trap the person: they may leave and lose the edits.
					if (!confirm(`${why} Leave anyway and lose these edits?`)) {
						leaveError = `Not left: this workflow's edits are not saved. ${why}`;
						return;
					}
					// Nothing unsaved for this workflow now, so neither this guard nor beforeunload fires again.
					dirty = false;
					again = false;
				}
				leaveError = '';
				leaving = false;
				if (delta) history.go(delta);
				// IMM-3191: SvelteKit's navigation object does not expose replaceState or noScroll, so a re-issued move
				// goes with the defaults.
				else await goto(to);
			})
			.finally(() => (leaving = false));
	});

	/** IMM-3256: the search's debounce: long enough to skip the keystrokes of a word, short enough to feel live. */
	const SEARCH_MS = 120;
	let searchTimer: ReturnType<typeof setTimeout> | undefined;
	onMount(() => () => clearTimeout(searchTimer));

	/** IMM-3256: what the search matches, in drawn order (search.ts keys). */
	const searchHits = $derived(searchOpen ? searchFlow(flow, searchTerm, (id) => calleeNames?.get(id), sections) : []);
	/** IMM-3256: what the graph marks: nothing with no query. */
	const graphSearch = $derived(searchOpen && searchTerm.trim() !== '' ? { hits: new Set(searchHits), current: searchHits[Math.min(searchAt, searchHits.length - 1)] ?? null } : undefined);

	function searchTyped() {
		clearTimeout(searchTimer);
		searchTimer = setTimeout(searchNow, SEARCH_MS);
	}

	/** IMM-3256: the typed text searched now, from the first match. */
	function searchNow() {
		clearTimeout(searchTimer);
		if (searchTerm !== searchQuery) {
			searchTerm = searchQuery;
			searchAt = 0;
		}
	}

	/** IMM-3256: the next (or previous) match, round from the last to the first; Enter searches a pending query first. */
	function searchStep(by: 1 | -1) {
		if (searchTerm !== searchQuery) return searchNow();
		const n = searchHits.length;
		if (n > 0) searchAt = (Math.min(searchAt, n - 1) + by + n) % n;
	}

	function openSearch() {
		searchOpen = true;
		// IMM-3256: a Workflow step's or a call form's called workflow matches by name, so the names are read once.
		if (calleeNames || !workflowsApi) return;
		const any = allRows(flow.rows).some((r) => r.forEach?.workflowId || r.steps.some((st) => isWorkflowStep(st) && st.callWorkflowId));
		if (!any) return;
		const mine = loads;
		allWorkflows().then(
			(list) => mine === loads && (calleeNames = new Map(list.map((w) => [w.id, w.name]))),
			() => {}
		);
	}

	/** IMM-3256: the search cleared and closed (X, Esc or the button), focus back on the Search button. */
	async function closeSearch() {
		clearTimeout(searchTimer);
		searchOpen = false;
		searchQuery = '';
		searchTerm = '';
		searchAt = 0;
		await tick();
		searchButton?.focus();
	}

	/**
	 * IMM-3256: Ctrl+F (Cmd+F on a Mac) opens the search, or goes back into its field, while focus is in the editor;
	 * elsewhere (nothing focused, or a dialog open) the browser's own find runs.
	 */
	function searchKey(e: KeyboardEvent) {
		if (e.defaultPrevented || e.key.toLowerCase() !== 'f' || !(e.ctrlKey || e.metaKey) || e.altKey || e.shiftKey) return;
		if (view.kind !== 'ready' || runTarget || askStop) return;
		const at = document.activeElement;
		if (!editorEl || !at || at === document.body || !editorEl.contains(at)) return;
		// A dialog or menu open in the editor (the Run dialog, a run step's menu) keeps the key.
		if (editorEl.querySelector('[role=dialog], [aria-modal="true"]')) return;
		e.preventDefault();
		if (!searchOpen) openSearch();
		else document.getElementById(SEARCH_FIELD)?.focus();
	}

	const SEARCH_FIELD = 'editor-search-field';

	/** Edits not yet on the server: waiting, paused, failed or being written (IMM-3189). */
	function unsaved(): boolean {
		return api !== null && (dirty || running);
	}

	/** Leaving with unsaved edits asks first (IMM-3189). */
	function beforeunload(e: BeforeUnloadEvent) {
		if (!unsaved()) return;
		e.preventDefault();
		e.returnValue = '';
	}

	const title = $derived(view.kind === 'ready' ? view.workflow.name : 'Workflow');
</script>

<svelte:window
	onbeforeunload={beforeunload}
	onkeydown={(e) => {
		searchKey(e);
		historyKeys(e);
	}} />

<svelte:head><title>{title} - Workflow editor</title></svelte:head>

<!-- IMM-3201: Undo, Redo and the save status. -->
{#snippet toolbar()}
	<EditorToolbar
		canUndo={!runMode && (undoStack.past.length > 0 || unnamed !== null)}
		canRedo={!runMode && undoStack.future.length > 0 && unnamed === null}
		keepFocus={unnamed !== null}
		{status} run={runButton} onundo={() => travel('undo')} onredo={() => travel('redo')} onretry={() => save()} onexport={exportYaml} {exporting}
		search={{ open: searchOpen, controls: SEARCH_FIELD, ontoggle: () => (searchOpen ? closeSearch() : openSearch()) }}
		bind:searchButton
		edits={view.kind === 'ready' && view.editable} />
{/snippet}

<!-- IMM-3213: a step's hover menu in run mode. -->
{#snippet stepMenu(step: StepNode, card: CardRun, close: () => void)}
	{@const project = run.current?.project}
	<!-- IMM-3214: opening the stream closes the card's menu, so it is not left over the panel. -->
	<RunStepMenu
		title={step.title || UNTITLED}
		{card}
		{now}
		gate={gateOf(card)}
		onstream={project
			? (e, sid) => {
					openStream(e, sid, project, card.runID);
					close();
				}
			: undefined} />
{/snippet}

<div class="editor" data-testid="workflow-editor-page" bind:this={editorEl}>
	<header class="title-bar">
		<!-- IMM-3246: back to the organization's workflows list. -->
		<a class="back" href="/orgs/{page.params.org ?? ''}/workflows" data-testid="editor-back">Back to workflows</a>
		{#if parent}
			<a class="parent" href={parent.href}>{parent.name ?? 'Back'}</a>
			<span class="crumb" aria-hidden="true">›</span>
		{/if}
		<h1>{title}</h1>
		{#if leaveError}<p class="leave-error" role="alert">{leaveError}</p>{/if}
		{#if exportError}<p class="leave-error" role="alert" data-testid="export-error">{exportError}</p>{/if}
	</header>
	{#if view.kind === 'ready' && !view.editable}
		<!-- IMM-3247: why it is read-only in plain words, and Export YAML. -->
		<p class="notice" role="note" data-testid="readonly-notice">
			{#if view.groupsFailed}The workflow's step groups couldn't be read, so it's shown read-only: without them a save can't tell its groups apart. Reload to try again.
			{:else}{view.reasons?.length ? view.reasons.join(' ') : "This workflow has parts the new editor can't show yet."} It's shown read-only.{/if}
			<button type="button" class="notice-export" aria-disabled={exporting ? 'true' : undefined} onclick={() => !exporting && exportYaml()} data-testid="readonly-export">{exporting ? 'Exporting…' : 'Export YAML'}</button>
		</p>
	{/if}
	{#if view.kind === 'ready' && view.unfinishedSwitch}
		<!-- IMM-3261: a type switch the last session left half done: a step named Replaced: may be showing; nothing is written from a page that can't finish it. -->
		<p class="notice" role="note" data-testid="switch-notice">A step type switch was left unfinished{view.editable ? ', and finishing it failed. Reload to try again' : ', and this page can only read the workflow, so it was not finished'}. A step named “Replaced: …” may be showing, with its links not yet moved to its replacement.</p>
	{/if}
	{#if view.kind === 'ready' && view.editable}
		<!-- IMM-3213: the run bar in run mode; mounted and empty otherwise, so its status is announced. -->
		<RunBar run={runMode ? run.current : null} live={run.live} {now} error={run.error} changed={shownRun?.changed ?? false} onback={backToEditing} />
	{/if}
	<div class="body">
		<div class="graph-area" data-testid="workflow-graph" role="region" aria-label="Workflow graph" bind:this={graphAreaEl}>
			{#if view.kind === 'loading'}
				<p class="status" role="status">Loading workflow…</p>
			{:else if view.kind === 'error'}
				<p class="status error" role="alert">{view.message}</p>
			{:else if view.kind === 'missing'}
				<p class="status">There is no such organization, or you are not in it.</p>
			{:else}
				<FlowGraph
					{flow}
					{sections}
					sectionOps={view.editable && !runMode ? sectionOps : undefined}
					{sectionFocus}
					readonly={!view.editable || runMode}
					run={graphRun}
					phone={narrow.current}
					search={graphSearch}
					onchange={stepEdit}
					ondelete={(id) => graphEdit(() => deleteStep(flow, id))}
					onmove={(id, target) => moveEdit({ stepId: id }, target)}
					onmoverow={(id, target) => moveEdit({ rowId: id }, target)}
					onadd={(scope) => graphEdit(() => addStep(flow, scope))}
					onkind={(id, kind) => graphEdit(() => switchKind(flow, id, kind))}
					onrowchange={(id, change) => graphEdit(() => updateRow(flow, id, change))}
					onforeach={(stepId, fieldId) => graphEdit(() => addForEach(flow, stepId, fieldId))}
					onremoveforeach={(id) => graphEdit(() => removeForEach(flow, id))}
					onrepeat={(id) => graphEdit(() => addRepeat(flow, id))}
					ongiveoutcomes={(id) => graphEdit(() => giveRepeatOutcomes(flow, id))}
					onthen={view.editable ? (stepId, outcomeId, then) => graphEdit(() => setThen(flow, stepId, outcomeId, then)) : undefined}
					onyield={(id, on) => graphEdit(() => setYield(flow, id, on))}
					onrowyield={(id, on) => graphEdit(() => setRowYield(flow, id, on))}
					onunyieldcall={(id) => graphEdit(() => unyieldCall(flow, id))}
					{calls}
				/>
			{/if}
		</div>
		{#if view.kind === 'ready'}
			<!-- IMM-3209: the toolbar and the inputs float over the graph's top-right corner. -->
			<div class="float" data-testid="editor-panel" bind:this={floatEl}>
				<!-- IMM-3256: a read-only workflow's toolbar is Search alone. -->
				<div class="float-tools">
					{@render toolbar()}
					{#if view.editable && run.current && !showRun}
						<!-- IMM-3213: after Back to editing, the run's status stays in view, with the way back to it. -->
						<div class="run-line" data-testid="editor-run-line" data-run-status={run.current.status}>
							<span class="run-line-status" role="status">Run {RUN_STATUS_LABEL[run.current.status].toLowerCase()}</span>
							<a href={projectWorkflowsHref(run.current.project, { run: run.current.id })}>Open run</a>
							<button type="button" class="run-line-show" onclick={showRunAgain}>Show run</button>
							{#if run.error}<p class="run-line-error" role="alert">{run.error}</p>{/if}
						</div>
					{/if}
				</div>
				<!-- IMM-3256: the search field slides out under the toolbar, pushing the inputs down. -->
				<EditorSearch open={searchOpen} bind:query={searchQuery} term={searchTerm} count={searchHits.length} index={Math.max(0, Math.min(searchAt, searchHits.length - 1))} oninput={searchTyped} onnext={() => searchStep(1)} onprev={() => searchStep(-1)} onclose={closeSearch} />
				<InputsPanel {inputs} {used} placeholders={prompted} note={renameHint} readonly={!view.editable || runMode} phone={narrow.current} onchange={editInputs} variables={variableRows} onlocate={locate} outputs={outputsHelp} />
				<!-- IMM-3257: the navigator, below the inputs; desktop only. -->
				{#if !narrow.current}
					<Navigator {flow} {sections} scroller={graphAreaEl} run={shownRun} />
				{/if}
			</div>
			{#if stream}
				<!-- IMM-3214: the step's agent stream, over the graph's bottom-right corner (a full-screen sheet on a phone). -->
				<StreamPanel sessionID={stream.sessionID} stepName={stream.name} project={stream.project} organization={stream.project.organization_slug || orgSlug || view.orgRef} phone={narrow.current} above={floatEl} onclose={closeStream} />
			{/if}
		{/if}
	</div>
</div>

{#if runTarget && Array.isArray(runProjects)}
	<RunDialog
		projects={runProjects}
		workflow={runTarget}
		flush={flushForRun}
		oncancel={() => (runTarget = null)}
		onstarted={runStarted} />
{/if}

{#if askStop && run.live}
	<ConfirmDialog title="Stop this run?" confirmLabel="Stop run" busyLabel="Stopping…" busy={run.stopping} oncancel={() => (askStop = false)} onconfirm={stopRun}>
		<p>Steps that have not finished are cancelled. The run can't be resumed.</p>
		{#if stopError}<p class="error" role="alert">{stopError}</p>{/if}
	</ConfirmDialog>
{/if}

<style>
	/* Fill the shell's main pane: take back the page padding and use the full viewport height. */
	.editor {
		display: flex;
		flex-direction: column;
		/* Below the phone menu bar the page has the viewport less the bar; elsewhere --menu-bar is unset. */
		height: calc(100dvh - var(--menu-bar, 0px));
		margin: calc(-1 * var(--content-pad-y, 0px)) calc(-1 * var(--content-pad-x, 0px));
		min-width: 0;
		/* IMM-3255: a denser type scale for the whole editor; --text-s is what the editor components read. */
		--text-s: 0.75rem;
		font-size: 0.8125rem;
	}

	.title-bar {
		display: flex;
		align-items: baseline;
		gap: 0.75rem;
		flex: none;
		padding: 0.5625rem 0.75rem;
		border-bottom: 1px solid var(--divider);
		background: var(--page);
	}

	/* IMM-3246: back to the organization's workflows; a 44px target under a coarse pointer. */
	.back {
		flex: none;
		font-size: 0.875rem;
	}

	@media (pointer: coarse) {
		.back {
			display: inline-flex;
			align-items: center;
			min-height: var(--touch, 44px);
		}
	}

	/* The workflow this one was opened from (IMM-3191). */
	.parent {
		overflow-wrap: anywhere;
	}

	.crumb {
		margin: 0 calc(-1 * var(--space-s));
		color: var(--ink-dim);
	}

	h1 {
		margin: 0;
		font-size: 1.25rem;
		overflow-wrap: anywhere;
	}

	.leave-error {
		margin: 0;
		font-size: 0.875rem;
		color: var(--tone-red);
	}

	.notice {
		flex: none;
		margin: 0;
		padding: 0.375rem 0.75rem;
		border-bottom: 1px solid var(--divider);
		background: var(--page);
	}

	/* IMM-3247: Export YAML for a read-only workflow, after the reason. */
	.notice-export {
		min-height: 1.75rem;
		margin-left: 0.375rem;
		padding: 0.125rem 0.375rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		cursor: pointer;
	}

	.notice-export:hover,
	.notice-export:focus-visible {
		background: var(--hover);
	}

	.notice-export[aria-disabled='true'] {
		cursor: progress;
	}

	/* The graph at full width, the floating panel over its top-right corner (IMM-3209). */
	.body {
		position: relative;
		display: flex;
		flex: 1 1 auto;
		min-height: 0;
	}

	/* IMM-3209: the floating panel: never over the title bar (it sits in the body below it), clear of the graph's
	   scrollbar, scrolling inside when long. Collapsed it is small, so the graph's controls stay reachable. */
	.float {
		position: absolute;
		top: 0.5rem;
		right: 1.25rem;
		z-index: 10;
		display: flex;
		flex-direction: column;
		max-width: calc(100% - 1.75rem);
		max-height: calc(100% - 1rem);
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 2px 12px var(--shadow);
		overflow: hidden;
	}

	.float-tools {
		flex: none;
		max-width: 18rem;
		padding: 0.125rem 0.1875rem;
		border-bottom: 1px solid var(--divider);
	}

	/* IMM-3213: the run's status under the toolbar after Back to editing. */
	.run-line {
		--run-tone: var(--tone-blue);
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.1875rem var(--space-s);
		padding: 0.1875rem var(--space-xxs);
		border-top: 1px solid var(--divider);
		font-size: var(--text-s);
	}

	.run-line[data-run-status='finished'] {
		--run-tone: var(--tone-green);
	}

	.run-line[data-run-status='failed'] {
		--run-tone: var(--red);
	}

	.run-line[data-run-status='waiting'] {
		--run-tone: var(--tone-amber);
	}

	.run-line[data-run-status='cancelled'] {
		--run-tone: var(--ink-dim);
	}

	.run-line-status {
		color: var(--run-tone);
		font-weight: var(--font-semibold);
	}

	.run-line a {
		color: var(--accent-text);
		text-decoration: underline;
	}

	.run-line-show {
		min-height: 1.75rem;
		padding: 0.125rem 0.375rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		cursor: pointer;
	}

	.run-line-show:hover,
	.run-line-show:focus-visible {
		background: var(--hover);
	}

	.run-line-error {
		flex-basis: 100%;
		margin: 0;
		color: var(--red);
		overflow-wrap: anywhere;
	}

	.float :global(.inputs-panel) {
		flex: 1 1 auto;
	}

	/* IMM-3209 (owner 2026-12-11): on a phone, collapsed is one small pill: Undo, Redo and "Inputs N", side by side. A
	   save message stays, but "Saving" and "Saved" are only read out. */
	/* IMM-3256: not while the search is open: its field goes under the toolbar, at the panel's width. */
	.float:has(:global(.inputs-panel.pill)):not(:has(:global(.editor-search))) {
		flex-direction: row;
		align-items: center;
	}

	.float:has(:global(.inputs-panel.pill)):not(:has(:global(.editor-search))) .float-tools {
		border-right: 1px solid var(--divider);
		border-bottom: 0;
	}

	.float:has(:global(.inputs-panel.pill)) .float-tools :global(.save-status:not(.error):not(.paused)) {
		position: absolute;
		width: 1px;
		height: 1px;
		margin: -1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.graph-area {
		position: relative;
		flex: 1 1 auto;
		width: 100%;
		min-height: 0;
		overflow: auto;
		background: var(--page);
	}

	/* IMM-3209: on a phone the graph's first row starts below the collapsed pill (top 0.5rem, about 2.25rem tall). */
	@media (max-width: 760px) {
		.graph-area {
			--flow-pad-top: 3.5rem;
		}
	}

	.status {
		margin: 0;
		padding: 0.75rem;
	}

	/* IMM-3234: the step a variable's row in the panel points at, outlined for a moment. */
	.graph-area :global([data-step-id][data-located]) {
		outline: 2px solid var(--wf-variable);
		outline-offset: 2px;
		border-radius: var(--radius-xs);
	}

	.error {
		color: var(--tone-red);
	}
</style>
