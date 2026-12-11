<script lang="ts">
	import { onDestroy, onMount, setContext, tick, untrack } from 'svelte';
	import { page } from '$app/state';
	import { beforeNavigate, goto } from '$app/navigation';
	import { listOrganizations } from '$lib/api';
	import { isUUID } from '$lib/activity';
	import { workflowErrorText, workflowsRegistry, type Workflow, type WorkflowDeclaredInputIn, type WorkflowsRegistry } from '$lib/api/workflows';
	import { narrow } from '$lib/narrow.svelte';
	import { inertOutside } from '$lib/inertOutside';
	import { workflowStepsRegistry, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
	import { workflowLinksRegistry, type WorkflowLinksRegistry } from '$lib/api/workflowLinks';
	import { workflowGroupsRegistry, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
	import FlowGraph from '$lib/components/workflowEditor/FlowGraph.svelte';
	import InputsPanel from '$lib/components/workflowEditor/InputsPanel.svelte';
	import { addRename, fromServerInputs, pendingRenames, placeholders, renameInFlow, toServerInputs, usedInputs, type InputDraft } from '$lib/components/workflowEditor/inputs';
	import { FOR_EACH_RESERVED, PROMPT_HELP, stepValues, withPromptInputs, type PromptHelp } from '$lib/components/workflowEditor/prompts';
	import type { ForEachCalls } from '$lib/components/workflowEditor/ForEachBody.svelte';
	import { addForEach, addRepeat, addStep, deleteStep, emptyFlow, forEachSource, giveRepeatOutcomes, ITEM, moveStep, removeForEach, updateRow, updateStep, type Flow, type StepChange } from '$lib/components/workflowEditor/flow';
	import { applyPlan, forgetGone, fromServer, markSaved, planSave, SaveFailed, storedJournal, storedRenames, type Ids, type Rename, type RenameJournal, type Saved, type SaveJournal } from '$lib/components/workflowEditor/serverFlow';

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
	 * IMM-3199: the workflow's inputs are listed in a panel beside the graph (a sheet on a phone) and saved with the
	 * same queue as the steps, through the workflow PATCH; renaming one rewrites {{old}} in the step prompts too.
	 * IMM-3200: a committed prompt that writes {{name}} for a new valid name creates that input, saved the same way.
	 */
	type View =
		| { kind: 'loading' }
		| { kind: 'error'; message: string }
		| { kind: 'missing' }
		| { kind: 'ready'; workflow: Workflow; orgRef: string; editable: boolean; groupsFailed?: boolean };

	type SaveStatus = { kind: 'idle' } | { kind: 'saving' } | { kind: 'saved' } | { kind: 'paused'; message: string } | { kind: 'error'; message: string };

	const SAVE_AFTER_MS = 600;

	let view = $state<View>({ kind: 'loading' });
	/** The graph being edited. */
	let flow = $state<Flow>(emptyFlow());
	let status = $state<SaveStatus>({ kind: 'idle' });
	/** IMM-3199: the workflow's inputs being edited, and the list the server holds (as a PATCH would send it). */
	let inputs = $state<InputDraft[]>([]);
	let savedInputs: WorkflowDeclaredInputIn[] = [];
	/** IMM-3199: input renames whose prompt rewrite is not yet on the server, in order (journalled while it is not). */
	let renames: Rename[] = [];
	/** IMM-3199: on a phone the inputs open as a sheet from the title bar. */
	let inputsSheet = $state(false);
	/** IMM-3199: opened from a parent, a rename may break the parent's for-each map: said under the inputs. */
	let renameHint = $state('');
	let inputsButton: HTMLButtonElement | undefined = $state();
	let sheet: HTMLElement | undefined = $state();

	// What the server holds and how editor ids map onto it: plain values, not drawn.
	let saved: Saved = { steps: [], links: [], groups: [] };
	let ids: Ids = { steps: new Map(), fields: new Map(), answers: new Map(), groups: new Map() };
	let api: {
		steps: WorkflowStepsRegistry;
		links: WorkflowLinksRegistry;
		groups: WorkflowGroupsRegistry;
		journal: SaveJournal;
		/** IMM-3199: the whole inputs list, saved with the workflow PATCH. */
		inputs: (list: WorkflowDeclaredInputIn[]) => Promise<unknown>;
		renames: RenameJournal;
	} | null = null;
	let timer: ReturnType<typeof setTimeout> | undefined;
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

	async function load(orgRef: string, workflowID: string, parentID: string | null) {
		const mine = ++loads;
		// IMM-3191: the route is reused between workflows, so the page is not left: the edits to the workflow shown
		// reach the server before another takes its place, or it stays with the reason.
		clearTimeout(timer);
		timer = undefined;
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
		workflowList = null;
		leaveError = '';
		// IMM-3191: only a workflow id; anything else gets no link back.
		parent = parentID && isUUID(parentID) ? { href: `/orgs/${orgRef}/workflows/${parentID}/editor`, name: null } : null;
		try {
			const org = (await listOrganizations()).find((o) => o.slug === orgRef || o.id === orgRef);
			if (mine !== loads) return;
			if (!org) {
				view = { kind: 'missing' };
				return;
			}
			const stepsApi = workflowStepsRegistry(org.id, workflowID);
			const linksApi = workflowLinksRegistry(org.id, workflowID);
			const groupsApi = workflowGroupsRegistry(org.id, workflowID);
			orgId = org.id;
			workflowsApi = workflowsRegistry(org.id);
			// IMM-3190: a failed groups read loads read-only, not an error: without the groups a save cannot tell them apart.
			const [workflow, steps, graph, groups] = await Promise.all([workflowsApi.get(workflowID), stepsApi.list(), linksApi.list(), groupsApi.list().catch(() => null)]);
			if (mine !== loads) return;
			// The parent's name, best effort: without it the link reads Back (IMM-3191).
			if (parent && parentID) {
				const link = parent;
				workflowsApi.get(parentID).then(
					(p) => parent === link && link && (parent = { ...link, name: p.name }),
					() => {}
				);
			}
			const journal = storedJournal(workflowID);
			const loaded = fromServer(steps, graph.links, journal.read());
			// IMM-3197: only entries for steps loaded half way stay; their second write is still to do.
			journal.keep(loaded.resumed);
			const editable = loaded.editable && groups !== null;
			saved = { steps, links: graph.links, groups: groups ?? [] };
			ids = loaded.ids;
			// No steps yet: the placeholder first step, saved once it is edited.
			flow = steps.length === 0 ? emptyFlow() : loaded.flow;
			inputs = fromServerInputs(workflow.inputs);
			savedInputs = toServerInputs(inputs);
			// IMM-3199: renames whose inputs reached the server but whose prompts did not: rewrite what still says {{from}}
			// and save it; the entries stay until that save lands. Stale ones are dropped.
			const renameJournal = storedRenames(workflowID);
			const resumable = pendingRenames(renameJournal.read(), savedInputs.map((i) => i.name));
			if (editable && resumable.length > 0) {
				const next = resumable.reduce((f, r) => renameInFlow(f, r.from, r.to), flow);
				if (next !== flow) {
					flow = next;
					renames = resumable;
				}
			}
			renameJournal.write(editable ? renames : resumable);
			const sheetWasOpen = inputsSheet;
			inputsSheet = false;
			dirty = false;
			status = { kind: 'idle' };
			const workflows = workflowsApi;
			if (editable) api = { steps: stepsApi, links: linksApi, groups: groupsApi, journal, inputs: (list) => workflows.patch(workflowID, { inputs: list }), renames: renameJournal };
			view = { kind: 'ready', workflow, orgRef, editable, ...(groups === null ? { groupsFailed: true } : {}) };
			// IMM-3199: a reload closed the sheet: focus goes back to the Inputs button, as closing it does.
			if (sheetWasOpen) void tick().then(() => inputsButton?.focus());
			if (api && (loaded.resumed.length > 0 || renames.length > 0)) {
				dirty = true;
				timer = setTimeout(save, SAVE_AFTER_MS);
			}
		} catch (e) {
			if (mine === loads) view = { kind: 'error', message: workflowErrorText(e, 'read') };
		}
	}

	$effect(() => {
		const org = page.params.org ?? '';
		const id = page.params.workflowID ?? '';
		const parentID = page.url?.searchParams.get('parent') ?? null;
		// IMM-3191: load() can save first, which reads the flow and the status; only the route may re-run it.
		untrack(() => void load(org, id, parentID));
	});

	/** An edit: shown at once, saved a moment later. A read-only flow takes none. */
	function edit(next: Flow) {
		if (!api) return;
		leaveError = '';
		flow = next;
		forgetGone(next, ids);
		dirty = true;
		clearTimeout(timer);
		timer = setTimeout(save, SAVE_AFTER_MS);
	}

	/**
	 * IMM-3200: what a for-each's workflow is given that is not an input. Known here only from how it was opened
	 * (?parent=): the parent's map is not read.
	 */
	const reserved = $derived(parent ? FOR_EACH_RESERVED : []);

	/** IMM-3200: a step's edit; a committed prompt creates the inputs its new {{names}} call for (not per keystroke: the card sends a prompt on commit only). */
	function stepEdit(id: string, change: StepChange) {
		if (!api) return;
		if (change.prompt !== undefined) inputs = withPromptInputs(inputs, change.prompt, reserved);
		edit(updateStep(flow, id, change));
	}

	setContext<PromptHelp>(PROMPT_HELP, {
		values: (stepId) => stepValues(flow, stepId, inputs, (fieldId) => ids.fields.get(fieldId)),
		reserved: () => reserved
	});

	/** IMM-3199: an edit to the inputs; a rename rewrites {{old}} in the step prompts, saved together. */
	function editInputs(next: InputDraft[], rename?: { from: string; to: string }) {
		if (!api) return;
		inputs = next;
		if (rename) renames = addRename(renames, rename);
		if (rename && parent) renameHint = `The parent's for-each maps ${rename.from}; update it there.`;
		edit(rename ? renameInFlow(flow, rename.from, rename.to) : flow);
	}

	/** Writes what changed since the last save. One save at a time: an edit during it saves again after. */
	async function save() {
		clearTimeout(timer);
		timer = undefined;
		if (!api || !dirty) return;
		if (running) {
			again = true;
			return;
		}
		const plan = planSave($state.snapshot(flow), saved, ids);
		// IMM-3199: the inputs as the server would take them; sent whole when they differ from what it holds.
		const list = toServerInputs($state.snapshot(inputs));
		const inputsChanged = JSON.stringify(list) !== JSON.stringify(savedInputs);
		// IMM-3199: steps paused on a problem still let the inputs save; the steps wait.
		const paused = 'problem' in plan ? plan.problem : null;
		const ops = 'problem' in plan ? [] : plan.ops;
		// A rename waits with them: the server would declare the new name while the prompts still say {{old}} (IMM-3199).
		if (paused !== null && (!inputsChanged || renames.length > 0)) {
			status = { kind: 'paused', message: inputsChanged ? `${paused} The renamed input waits with it.` : paused };
			return;
		}
		const sent = renames;
		dirty = false;
		if (ops.length === 0 && !inputsChanged) {
			finished(sent);
			if (status.kind !== 'idle') status = { kind: 'saved' };
			return;
		}
		running = true;
		status = { kind: 'saving' };
		let done = () => {};
		inflight = new Promise((r) => (done = r));
		try {
			if (inputsChanged) {
				// IMM-3199: journalled first, so a page that dies between the two writes finishes the prompts on reload.
				if (sent.length > 0) api.renames.write(sent);
				try {
					await api.inputs(list);
				} catch (e) {
					throw new SaveFailed(`The inputs were not saved. ${workflowErrorText(e, 'change')}`);
				}
				savedInputs = list;
			}
			if (ops.length > 0) await applyPlan(ops, saved, ids, api.steps, api.links, api.journal, api.groups);
			if (paused !== null) {
				dirty = true;
				status = { kind: 'paused', message: paused };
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
			classic: `/orgs/${orgRef}/workflows/${workflow.id}`,
			async open(id) {
				if (api) {
					const why = await saveFirst();
					if (why) return why;
				}
				await goto(href(id));
				return null;
			},
			async create(rowId) {
				const why = await saveFirst();
				if (why) return why;
				const row = flow.rows.find((r) => r.id === rowId);
				if (!row?.forEach || !workflowsApi) return 'That for-each is gone.';
				const list = forEachSource(flow, row)?.field.label.trim() || 'item';
				let created: Workflow;
				try {
					const name = freeName(`${workflow.name} · for each ${list}`, await allWorkflows());
					// One input, the item: a for-each over a list of text hands each item over as text.
					created = await workflowsApi.create({ name, inputs: [{ name: 'item', label: 'Item', required: true }] });
				} catch (e) {
					return workflowErrorText(e, 'create');
				}
				workflowList = null;
				edit(updateRow(flow, rowId, { forEach: { ...row.forEach, workflowId: created.id, inputMap: { item: ITEM } } }));
				const after = await saveFirst();
				if (after) return `${after} ${created.name} was created; its link will save when the editor can save.`;
				await goto(href(created.id));
				return null;
			}
		};
	});

	/** Leaving the window or the page saves what is waiting at once. */
	function flush() {
		if (timer !== undefined) save();
	}

	function hidden() {
		if (document.visibilityState === 'hidden') flush();
	}

	onDestroy(flush);

	// IMM-3199: the inputs panel sits beside the graph, or opens as a sheet on a phone.
	onMount(() => narrow.watch());
	const used = $derived(usedInputs(flow, inputs));
	const prompted = $derived(placeholders(flow));

	/**
	 * IMM-3199: the phone's inputs sheet is modal, as ModalDialog: open, focus moves into it, Tab and Shift+Tab wrap
	 * inside it and the page behind is inert; Done or Escape closes it and focus goes back to the Inputs button.
	 */
	async function openSheet() {
		inputsSheet = true;
		await tick();
		(sheet?.querySelector<HTMLElement>('button:not([disabled]), input:not([disabled]), textarea:not([disabled])') ?? sheet)?.focus();
	}

	async function closeSheet() {
		inputsSheet = false;
		await tick();
		inputsButton?.focus();
	}

	$effect(() => {
		if (!inputsSheet || !sheet) return;
		return inertOutside(sheet);
	});

	/** IMM-3199: Escape anywhere closes the sheet, unless something in it used it first (cancelling an edit). */
	function sheetEscape(e: KeyboardEvent) {
		if (!inputsSheet || e.key !== 'Escape' || e.defaultPrevented) return;
		e.preventDefault();
		void closeSheet();
	}

	/** Tab and Shift+Tab wrap between the sheet's first and last control (IMM-3199). */
	function sheetTab(e: KeyboardEvent) {
		if (e.key !== 'Tab' || !sheet) return;
		const items = [...sheet.querySelectorAll<HTMLElement>('input:not([disabled]), textarea:not([disabled]), button:not([disabled])')];
		if (items.length === 0) return;
		const first = items[0];
		const last = items[items.length - 1];
		const at = document.activeElement;
		if (e.shiftKey && (at === first || at === sheet)) {
			e.preventDefault();
			last.focus();
		} else if (!e.shiftKey && at === last) {
			e.preventDefault();
			first.focus();
		}
	}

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
					clearTimeout(timer);
					timer = undefined;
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

	/** Edits not yet on the server: waiting, paused, failed or being written (IMM-3189). */
	function unsaved(): boolean {
		return api !== null && (dirty || running || timer !== undefined);
	}

	/** Leaving with unsaved edits asks first (IMM-3189). */
	function beforeunload(e: BeforeUnloadEvent) {
		if (!unsaved()) return;
		flush();
		e.preventDefault();
		e.returnValue = '';
	}

	const title = $derived(view.kind === 'ready' ? view.workflow.name : 'Workflow');
</script>

<svelte:window onblur={flush} onpagehide={flush} onbeforeunload={beforeunload} onkeydown={sheetEscape} />
<svelte:document onvisibilitychange={hidden} />

<svelte:head><title>{title} - Workflow editor</title></svelte:head>

<div class="editor" data-testid="workflow-editor-page">
	<header class="title-bar">
		{#if parent}
			<a class="parent" href={parent.href}>{parent.name ?? 'Back'}</a>
			<span class="crumb" aria-hidden="true">›</span>
		{/if}
		<h1>{title}</h1>
		{#if leaveError}<p class="leave-error" role="alert">{leaveError}</p>{/if}
		{#if view.kind === 'ready' && view.editable}
			<p class="save-status" class:error={status.kind === 'error'} role="status" data-testid="save-status">
				{#if status.kind === 'saving'}Saving…{:else if status.kind === 'saved'}Saved{:else if status.kind === 'paused' || status.kind === 'error'}{status.message}{/if}
				{#if status.kind === 'error'}<button type="button" class="retry" onclick={() => save()}>Retry</button>{/if}
			</p>
		{/if}
		{#if view.kind === 'ready' && narrow.current}
			<button type="button" class="inputs-button" aria-expanded={inputsSheet} aria-controls="workflow-inputs-sheet" bind:this={inputsButton} onclick={() => (inputsSheet ? closeSheet() : openSheet())}>Inputs ({inputs.length})</button>
		{/if}
	</header>
	{#if view.kind === 'ready' && !view.editable}
		<p class="notice" role="note">
			{#if view.groupsFailed}The workflow's step groups couldn't be read, so it's shown read-only: without them a save can't tell its groups apart. Reload to try again, or
				<a href="/orgs/{view.orgRef}/workflows/{view.workflow.id}">open it in the classic editor.</a>
			{:else}This workflow has parts the new editor can't show yet. <a href="/orgs/{view.orgRef}/workflows/{view.workflow.id}">Open it in the classic editor.</a>{/if}
		</p>
	{/if}
	<div class="body">
		<div class="graph-area" data-testid="workflow-graph" role="region" aria-label="Workflow graph">
			{#if view.kind === 'loading'}
				<p class="status" role="status">Loading workflow…</p>
			{:else if view.kind === 'error'}
				<p class="status error" role="alert">{view.message}</p>
			{:else if view.kind === 'missing'}
				<p class="status">There is no such organization, or you are not in it.</p>
			{:else}
				<FlowGraph
					{flow}
					readonly={!view.editable}
					onchange={stepEdit}
					ondelete={(id) => edit(deleteStep(flow, id))}
					onmove={(id, target) => edit(moveStep(flow, id, target))}
					onadd={() => edit(addStep(flow))}
					onrowchange={(id, change) => edit(updateRow(flow, id, change))}
					onforeach={(stepId, fieldId) => edit(addForEach(flow, stepId, fieldId))}
					onremoveforeach={(id) => edit(removeForEach(flow, id))}
					onrepeat={(id) => edit(addRepeat(flow, id))}
					ongiveoutcomes={(id) => edit(giveRepeatOutcomes(flow, id))}
					{calls}
				/>
			{/if}
		</div>
		{#if view.kind === 'ready' && !narrow.current}
			<InputsPanel {inputs} {used} placeholders={prompted} note={renameHint} readonly={!view.editable} onchange={editInputs} />
		{/if}
	</div>
	{#if view.kind === 'ready' && narrow.current && inputsSheet}
		<!-- IMM-3199: on a phone the inputs open as a sheet over the graph's lower part. -->
		<div class="sheet" id="workflow-inputs-sheet" role="dialog" aria-modal="true" aria-label="Workflow inputs" tabindex="-1" bind:this={sheet} onkeydown={sheetTab}>
			<button type="button" class="sheet-close" aria-label="Close inputs" onclick={closeSheet}>Done</button>
			<InputsPanel {inputs} {used} placeholders={prompted} note={renameHint} readonly={!view.editable} collapsible={false} onchange={editInputs} />
		</div>
	{/if}
</div>

<style>
	/* Fill the shell's main pane: take back the page padding and use the full viewport height. */
	.editor {
		display: flex;
		flex-direction: column;
		/* Below the phone menu bar the page has the viewport less the bar; elsewhere --menu-bar is unset. */
		height: calc(100dvh - var(--menu-bar, 0px));
		margin: calc(-1 * var(--content-pad-y, 0px)) calc(-1 * var(--content-pad-x, 0px));
		min-width: 0;
	}

	.title-bar {
		display: flex;
		align-items: baseline;
		gap: 1rem;
		flex: none;
		padding: 0.75rem 1rem;
		border-bottom: 1px solid var(--divider);
		background: var(--page);
	}

	/* The workflow this one was opened from (IMM-3191). */
	.parent {
		overflow-wrap: anywhere;
	}

	.crumb {
		margin: 0 -0.5rem;
		color: var(--ink-dim);
	}

	h1 {
		margin: 0;
		font-size: 1.25rem;
		overflow-wrap: anywhere;
	}

	.save-status {
		margin: 0 0 0 auto;
		font-size: 0.875rem;
		color: var(--ink-dim);
		white-space: nowrap;
	}

	.leave-error {
		margin: 0;
		font-size: 0.875rem;
		color: var(--tone-red);
	}

	.retry {
		margin-left: 0.5rem;
	}

	.notice {
		flex: none;
		margin: 0;
		padding: 0.5rem 1rem;
		border-bottom: 1px solid var(--divider);
		background: var(--page);
	}

	/* The graph, with the inputs panel on its right edge (IMM-3199). */
	.body {
		display: flex;
		flex: 1 1 auto;
		min-height: 0;
	}

	.inputs-button {
		margin-left: auto;
		white-space: nowrap;
	}

	.save-status + .inputs-button {
		margin-left: 0;
	}

	/* IMM-3199: the phone's inputs sheet, over the lower part of the page. */
	.sheet {
		position: fixed;
		inset: auto 0 0 0;
		z-index: 20;
		display: flex;
		flex-direction: column;
		max-height: 70dvh;
		border-top: 1px solid var(--divider);
		border-radius: var(--radius-xs) var(--radius-xs) 0 0;
		background: var(--surface-raised);
		box-shadow: 0 -2px 12px var(--shadow);
	}

	.sheet-close {
		align-self: flex-end;
		margin: 0.5rem 0.5rem 0;
		min-height: 44px;
	}

	.graph-area {
		position: relative;
		flex: 1 1 auto;
		width: 100%;
		min-height: 0;
		overflow: auto;
		background: var(--page);
	}

	.status {
		margin: 0;
		padding: 1rem;
	}

	.error {
		color: var(--tone-red);
	}
</style>
