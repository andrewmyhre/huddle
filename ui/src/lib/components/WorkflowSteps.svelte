<script lang="ts">
	import { onMount, tick } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { ANY_ANSWER, workflowStepErrorText, workflowStepsRegistry, type StepKind, type WorkflowStep } from '$lib/api/workflowSteps';
	import { workflowsRegistry, type Workflow } from '$lib/api/workflows';
	import { ADDABLE_KINDS, DEFAULT_GATE_ANSWERS, callSummary, callsWorkflow, hasPrompt, kindLabel, kindOf, listPathOptions, referenceSuggestions, showOutputOptions, takesAnswers } from '$lib/workflowKinds';
	import StepShowOutputs from './StepShowOutputs.svelte';
	import { END, linksOfOutput } from '$lib/workflowLinkPlan';
	import WorkflowKindFields from './WorkflowKindFields.svelte';
	import { workflowLinkErrorText, workflowLinksRegistry, type GraphWarning, type WorkflowStepLink, type WorkflowValidation } from '$lib/api/workflowLinks';
	import { workflowGroupErrorText, workflowGroupsRegistry, type GroupColor, type WorkflowGroup } from '$lib/api/workflowGroups';
	import { DEFAULT_GROUP_COLOR, GROUP_COLORS } from '$lib/workflowGroups';
	import { ApiError } from '$lib/api';
	import NamePicker, { type NameList } from './NamePicker.svelte';
	import ResourceLimitsFields from './ResourceLimitsFields.svelte';
	import StepOutputs from './StepOutputs.svelte';
	import { outputsProblem, toFields, toRows, type FieldRow } from '$lib/api/outputFields';
	import PromptField from './PromptField.svelte';
	import { promptSuggestions } from '$lib/promptPlaceholders';
	import type { WorkflowDeclaredInput } from '$lib/api/workflows';
	import { limitsSummary, validateResourceLimits, type ResourceLimits } from '$lib/api/resourceLimits';

	/**
	 * A workflow's steps (IMM-2029, epic IMM-1997): the ordered list, and for
	 * whoever may write, add, edit, move and delete. A step sends one prompt and
	 * declares the answers it can return; every step also has an implicit "Any"
	 * output (the fall-through when no declared answer is chosen), which is shown
	 * on every step and never sent.
	 *
	 * Links (IMM-2030): every output of a step, each declared answer and Any, has a
	 * target picker: a step of this workflow, End, or no link. An output with no link
	 * ENDS THE RUN (any step can act as an End step), so nothing is a dead end. A list-based
	 * picker (a native select), not a canvas. A reader sees the same targets as
	 * text. An answer with no link of its own falls through to the step's Any link,
	 * and the picker says so. The server advises on the whole graph (a step no path
	 * reaches, a loop with no way out) and its warnings are shown, as warnings and
	 * never errors, on the step they are about. Linking is never refused for them.
	 *
	 * A step may name a skill. The name resolves when the workflow runs, against
	 * the running project's skills (project, then organization, then install), so
	 * the picker lists only the organization's and the install's, and also takes
	 * any typed name. `loadSkills` supplies those names; a person who may not read
	 * them just gets an empty list and the typed field.
	 *
	 * Groups (IMM-3170): a step may be in a visual group. The list shows a heading where a run of steps in one group
	 * starts, a Group select in the step form puts a step in a group, and a manager adds, renames, recolours and
	 * deletes groups below the list. Groups never change how a run executes.
	 *
	 * Reading is Workflows: Read and the controls show only with `canManage`. /me
	 * only decides what to show: the API decides, so a 403, a 409 and a 422 are
	 * shown as it words them.
	 */
	let {
		orgID,
		workflowID,
		canManage = false,
		loadSkills = async () => null,
		loadProfiles = async () => null,
		inputs = []
	}: {
		orgID: string;
		workflowID: string;
		canManage?: boolean;
		/** The workflow's declared inputs, offered as `{{name}}` suggestions in a prompt. */
		inputs?: WorkflowDeclaredInput[];
		/** The names of the organization's and the install's skills, for the picker. */
		loadSkills?: () => Promise<NameList | null>;
		/** The names of the organization's and the install's profiles, for the picker. */
		loadProfiles?: () => Promise<NameList | null>;
	} = $props();

	const reg = $derived(workflowStepsRegistry(orgID, workflowID));
	const linkReg = $derived(workflowLinksRegistry(orgID, workflowID));
	const groupReg = $derived(workflowGroupsRegistry(orgID, workflowID));

	/** What an output with no link does, and what a reader is told. */
	const ENDS_THE_RUN = 'Ends the run';

	let steps: WorkflowStep[] = $state([]);
	let links: WorkflowStepLink[] = $state([]);
	let groups: WorkflowGroup[] = $state([]);
	let validation: WorkflowValidation | null = $state(null);
	let linksError: string | null = $state(null);
	let skillNames: string[] = $state([]);
	let skillComplete = $state(false);
	let profileComplete = $state(false);
	let skillStatus: 'loading' | 'ready' | 'unknown' | 'error' = $state('loading');
	let profileNames: string[] = $state([]);
	let profileStatus: 'loading' | 'ready' | 'unknown' | 'error' = $state('loading');
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);
	let confirm: WorkflowStep | null = $state(null);

	// null: the form is closed; id null: a new step.
	let form: { id: string | null } | null = $state(null);
	let name = $state('');
	let prompt = $state('');
	// An answer being edited keeps the id it has, so a rename is not a delete and an add.
	let answers: { id?: string; label: string; condition: string }[] = $state([]);
	let skill = $state('');
	let profile = $state('');
	/** The group the step being edited is in, by id; empty for none. */
	let groupID = $state('');
	// The kind (fixed when the step is created) and a sub-workflow or for-each step's own fields (IMM-3169).
	let kind: StepKind = $state('prompt');
	let callID = $state('');
	let inputMap: Record<string, string> = $state({});
	let listPath = $state('');
	let concurrency = $state(1);
	let outputRows: FieldRow[] = $state([]);
	/** An approval gate's shown outputs: bare paths (IMM-3179). */
	let showOutputs: string[] = $state([]);
	let limits: ResourceLimits = $state({ memory_limit: '', memory_request: '', cpu_limit: '' });
	// The install's ceiling, read by the fields when this person may (IMM-3094).
	let limitsCeiling: ResourceLimits | null = $state(null);
	let formError: string | null = $state(null);
	let formEl: HTMLFormElement | undefined = $state();

	async function load() {
		loading = true;
		listError = null;
		try {
			steps = await reg.list();
			await loadLinks();
			await loadGroups();
		} catch (e) {
			steps = [];
			listError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this workflow’s steps.'
					: 'Could not load the steps. Please try again.';
		} finally {
			loading = false;
		}
	}

	/** The groups only decorate the list: when they cannot be read the steps are still shown, ungrouped. */
	async function loadGroups() {
		try {
			groups = await groupReg.list();
		} catch {
			groups = [];
		}
	}
	const groupOf = (id: string | null | undefined) => (id ? groups.find((g) => g.id === id) : undefined);
	/** A heading goes where a run of steps in one group starts, and where steps leave groups for none. */
	function headingAt(i: number): string | null | undefined {
		if (groups.length === 0) return undefined;
		const here = groupOf(steps[i].group_id)?.id ?? null;
		const before = i === 0 ? undefined : (groupOf(steps[i - 1].group_id)?.id ?? null);
		if (here === before) return undefined;
		if (here === null && before === undefined) return undefined;
		return here;
	}

	/** The links and the server's verdict on the graph. A failure is shown beside the steps, which still work. */
	async function loadLinks() {
		try {
			const g = await linkReg.list();
			links = g.links;
			validation = g.validation;
			linksError = null;
		} catch (e) {
			links = [];
			validation = null;
			linksError = e instanceof ApiError && e.status === 403 ? 'You do not have permission to see this workflow’s links.' : 'Could not load the links. Please try again.';
		}
	}

	/** Every link of an output: more than one is a parallel split (IMM-3164). */
	const linksOf = (stepID: string, answerID: string | null) => linksOfOutput(links, stepID, answerID);
	const linkOf = (stepID: string, answerID: string | null) => linksOf(stepID, answerID)[0];
	let workflows: Workflow[] = $state([]);
	const workflowName = (id: string | null | undefined) => (id ? workflows.find((w) => w.id === id)?.name : undefined);
	const stepName = (id: string) => steps.find((s) => s.id === id)?.name ?? 'a deleted step';
	const targetValue = (stepID: string, answerID: string | null) => {
		const l = linkOf(stepID, answerID);
		return l === undefined ? '' : (l.to_step_id ?? END);
	};
	/** The target in words, for a reader. An answer with no link of its own follows the step's Any link. */
	function targetText(stepID: string, answerID: string | null): string {
		const own = linksOf(stepID, answerID);
		if (own.length > 0) return own.map((l) => (l.to_step_id ? stepName(l.to_step_id) : 'End')).join(' and ') + (own.length > 1 ? ' (in parallel)' : '');
		const anyLinks = answerID === null ? [] : linksOf(stepID, null);
		if (anyLinks.length === 0) return ENDS_THE_RUN;
		return `${anyLinks.map((a) => (a.to_step_id ? stepName(a.to_step_id) : 'End')).join(' and ')} (follows Any)`;
	}
	const warningCount = $derived.by(() => validation?.warnings?.length ?? 0);
	const warningsOf = (stepID: string): GraphWarning[] => (validation?.warnings ?? []).filter((p) => p.step_id === stepID);

	/** The single picker: it replaces the output's link (and, cleared, removes it). It is shown for an output with at most one link. */
	async function setTarget(s: WorkflowStep, answerID: string | null, value: string) {
		busy = true;
		clearMessages();
		try {
			const have = linksOf(s.id, answerID);
			if (value === '') {
				for (const l of have) await linkReg.remove(l.id);
			} else {
				await linkReg.set(s.id, answerID, value === END ? null : value);
			}
			await loadLinks();
		} catch (e) {
			actionError = workflowLinkErrorText(e, 'change');
			await load();
		} finally {
			busy = false;
		}
	}

	/** Adds one more target to an output: a parallel branch (`add: true`), the others stay. */
	async function addTarget(s: WorkflowStep, answerID: string | null, value: string) {
		if (value === '') return;
		busy = true;
		clearMessages();
		try {
			await linkReg.set(s.id, answerID, value, true);
			await loadLinks();
		} catch (e) {
			actionError = workflowLinkErrorText(e, 'change');
			await load();
		} finally {
			busy = false;
		}
	}

	/** Removes one link of an output by its own id; the other branches of a split stay. */
	async function removeBranch(l: WorkflowStepLink) {
		busy = true;
		clearMessages();
		try {
			await linkReg.remove(l.id);
			await loadLinks();
		} catch (e) {
			actionError = workflowLinkErrorText(e, 'change');
			await load();
		} finally {
			busy = false;
		}
	}

	onMount(async () => {
		void workflowsRegistry(orgID)
			.list()
			.then((w) => (workflows = w))
			.catch(() => (workflows = []));
		void loadSkills()
			.then((names) => (names ? ((skillNames = [...new Set(names.names)].sort()), (skillComplete = names.complete), (skillStatus = 'ready')) : (skillStatus = 'unknown')))
			.catch(() => (skillStatus = 'error'));
		void loadProfiles()
			.then((names) => (names ? ((profileNames = [...new Set(names.names)].sort()), (profileComplete = names.complete), (profileStatus = 'ready')) : (profileStatus = 'unknown')))
			.catch(() => (profileStatus = 'error'));
		await load();
	});

	function clearMessages() {
		actionError = null;
		notice = null;
	}

	async function open(s: WorkflowStep | null) {
		clearMessages();
		formError = null;
		name = s?.name ?? '';
		prompt = s?.prompt ?? '';
		answers = (s?.answers ?? []).map((a) => ({ id: a.id, label: a.label, condition: a.condition ?? '' }));
		skill = s?.skill ?? '';
		profile = s?.profile ?? '';
		groupID = s?.group_id ?? '';
		kind = s ? kindOf(s) : 'prompt';
		callID = s?.call_workflow_id ?? '';
		inputMap = { ...(s?.input_map ?? {}) };
		listPath = s?.list_path ?? '';
		concurrency = s?.concurrency ?? 1;
		outputRows = toRows(s?.output_fields);
		showOutputs = [...(s?.show_outputs ?? [])];
		limits = { memory_limit: s?.memory_limit ?? '', memory_request: s?.memory_request ?? '', cpu_limit: s?.cpu_limit ?? '' };
		form = { id: s?.id ?? null };
		await tick();
		formEl?.scrollIntoView?.({ block: 'nearest' });
	}

	function addAnswer() {
		answers = [...answers, { label: '', condition: '' }];
	}

	function removeAnswer(i: number) {
		answers = answers.filter((_, j) => j !== i);
	}

	async function save(event: SubmitEvent) {
		event.preventDefault();
		if (!form) return;
		clearMessages();
		formError = null;
		if (name.trim() === '') {
			formError = 'Give the step a name.';
			return;
		}
		// A blank row is an answer not yet written: leave it out rather than refuse the whole step.
		const answerBody = answers.map((a) => ({ ...(a.id ? { id: a.id } : {}), label: a.label.trim(), condition: a.condition.trim() })).filter((a) => a.label !== '');
		// What a kind may send (the server refuses a prompt on a join, answers on a for-each, and so on).
		const map = Object.fromEntries(Object.entries(inputMap).filter(([, v]) => v.trim() !== ''));
		const adding = form.id === null;
		const call = { call_workflow_id: callID === '' ? (adding ? undefined : null) : callID, input_map: map };
		const declared = toFields(outputRows);
		const was0 = steps.find((x) => x.id === form?.id);
		const body: Record<string, unknown> = { name: name.trim() };
		if (adding && kind !== 'prompt') body.kind = kind;
		if (kind === 'prompt') Object.assign(body, { prompt, answers: answerBody, skill: skill.trim(), profile: profile.trim(), ...(declared.length > 0 || was0?.output_fields?.length ? { output_fields: declared } : {}) });
		if (kind === 'approval') Object.assign(body, { prompt, answers: answerBody, show_outputs: showOutputs, ...(declared.length > 0 || was0?.output_fields?.length ? { output_fields: declared } : {}) });
		if (kind === 'sub_workflow') Object.assign(body, { answers: answerBody, ...call });
		if (kind === 'for_each') Object.assign(body, { ...call, list_path: listPath.trim(), concurrency });
		const limitsProblem = kind === 'prompt' ? (validateResourceLimits(limits, limitsCeiling) ?? outputsProblem(outputRows)) : kind === 'approval' ? outputsProblem(outputRows) : null;
		if (limitsProblem) {
			formError = limitsProblem;
			return;
		}
		const id = form.id;
		// A field emptied on an edit that had a value is cleared with null; one never set is left out.
		const was = steps.find((x) => x.id === id);
		const lim = (k: keyof ResourceLimits) => (limits[k].trim() !== '' ? limits[k].trim() : was?.[k] ? null : undefined);
		const withLimits = { ...body, ...(kind === 'prompt' ? Object.fromEntries((['memory_limit', 'memory_request', 'cpu_limit'] as const).map((k) => [k, lim(k)]).filter(([, v]) => v !== undefined)) : {}) };
		busy = true;
		try {
			const saved = id === null ? await reg.create(withLimits as Parameters<typeof reg.create>[0]) : await reg.patch(id, { ...withLimits, ...(groupID !== (was?.group_id ?? '') ? { group_id: groupID || null } : {}) } as Parameters<typeof reg.patch>[1]);
			// A new step is created first and then put in its group: the create route has no group.
			if (id === null && groupID) await reg.patch(saved.id, { group_id: groupID });
			form = null;
			notice = id === null ? `${saved.name} added.` : `${saved.name} saved.`;
			await load();
		} catch (e) {
			formError = workflowStepErrorText(e, id === null ? 'add' : 'change');
			if (e instanceof ApiError && e.status === 404) {
				form = null;
				await load();
			}
		} finally {
			busy = false;
		}
	}

	let newGroupLabel = $state('');
	let newGroupColor: GroupColor = $state(DEFAULT_GROUP_COLOR);
	let confirmGroup: WorkflowGroup | null = $state(null);
	/** A group write: the groups and the steps are read again after it, since a delete clears the steps' group. */
	async function groupWrite(what: () => Promise<void>) {
		busy = true;
		clearMessages();
		try {
			await what();
			await load();
		} catch (e) {
			actionError = workflowGroupErrorText(e, 'change');
			confirmGroup = null;
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}
	const addGroup = () =>
		groupWrite(async () => {
			const made = await groupReg.create({ label: newGroupLabel.trim(), color: newGroupColor });
			newGroupLabel = '';
			notice = `${made.label} added.`;
		});
	const renameGroup = (g: WorkflowGroup, input: HTMLInputElement) => {
		const label = input.value.trim();
		if (label === g.label) return;
		if (label === '') {
			actionError = 'Give the group a name.';
			input.value = g.label;
			return;
		}
		return groupWrite(() => groupReg.patch(g.id, { label }).then(() => undefined));
	};
	const recolorGroup = (g: WorkflowGroup, tint: GroupColor) => (tint === g.color ? undefined : groupWrite(() => groupReg.patch(g.id, { color: tint }).then(() => undefined)));
	const removeGroup = (g: WorkflowGroup) =>
		groupWrite(async () => {
			await groupReg.remove(g.id);
			confirmGroup = null;
			notice = `${g.label} deleted; its steps stay.`;
		});

	async function move(s: WorkflowStep, to: number) {
		busy = true;
		clearMessages();
		try {
			await reg.patch(s.id, { position: to });
			notice = `${s.name} moved to place ${to + 1}.`;
			await load();
		} catch (e) {
			actionError = workflowStepErrorText(e, 'change');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}

	async function remove(s: WorkflowStep) {
		busy = true;
		clearMessages();
		try {
			await reg.remove(s.id);
			confirm = null;
			if (form?.id === s.id) form = null;
			notice = `${s.name} deleted.`;
			await load();
		} catch (e) {
			confirm = null;
			actionError = workflowStepErrorText(e, 'delete');
			if (e instanceof ApiError && e.status === 404) await load();
		} finally {
			busy = false;
		}
	}
</script>

{#snippet target(s: WorkflowStep, answerID: string | null, label: string)}
	<span class="arrow" aria-hidden="true">→</span>
	{#if canManage && linksOf(s.id, answerID).length > 1}
		<!-- A parallel split: every branch has its own remove control, and one more can be added. -->
		<ul class="branches" aria-label="Parallel next steps after {label} of {s.name}">
			{#each linksOf(s.id, answerID) as l (l.id)}
				<li>
					<span class="target-text">{l.to_step_id ? stepName(l.to_step_id) : 'End'}</span>
					<button type="button" class="button" disabled={busy} onclick={() => removeBranch(l)} aria-label="Remove the link from {label} of {s.name} to {l.to_step_id ? stepName(l.to_step_id) : 'End'}">Remove</button>
				</li>
			{/each}
		</ul>
		{@render addBranch(s, answerID, label)}
	{:else if canManage}
		<select
			class="target"
			aria-label="Next step after {label} of {s.name}"
			disabled={busy}
			value={targetValue(s.id, answerID)}
			onchange={(e) => setTarget(s, answerID, e.currentTarget.value)}
		>
			<option value="">{answerID === null ? 'Ends the run (no link)' : 'Follows Any'}</option>
			{#each steps as t (t.id)}<option value={t.id}>{t.name}</option>{/each}
			<option value={END}>End</option>
		</select>
		{@render addBranch(s, answerID, label)}
	{:else}
		<span class="target-text">{targetText(s.id, answerID)}</span>
	{/if}
{/snippet}

{#snippet addBranch(s: WorkflowStep, answerID: string | null, label: string)}
	{@const have = linksOf(s.id, answerID)}
	{#if have.length > 0 && !have.some((l) => !l.to_step_id)}
		<select class="target" aria-label="Add a parallel next step after {label} of {s.name}" disabled={busy} value="" onchange={(e) => { const el = e.currentTarget; void addTarget(s, answerID, el.value).finally(() => (el.value = '')); }}>
			<option value="">Add a parallel next step…</option>
			{#each steps.filter((t) => !have.some((l) => l.to_step_id === t.id)) as t (t.id)}<option value={t.id}>{t.name}</option>{/each}
		</select>
	{/if}
{/snippet}

<div class="steps-editor">
	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading steps…</p>
	{:else if listError}
		<p class="error" role="alert">{listError}</p>
	{:else if steps.length === 0}
		<p class="empty">This workflow has no steps yet.</p>
	{:else}
		{#if linksError}
			<p class="error" role="alert">{linksError}</p>
		{:else if validation}
			{#if validation.ok}
				<p class="ok">No warnings.</p>
			{:else}
				<p class="warning">Check this workflow: {warningCount} {warningCount === 1 ? 'warning' : 'warnings'}. A step that no path reaches never runs, and a loop with no way out never ends.</p>
			{/if}
		{/if}
		<ol class="list" aria-label="Workflow steps">
			{#each steps as s, i (s.id)}
				{@const heading = headingAt(i)}
				{#if heading !== undefined}
					{@const g = groupOf(heading)}
					<li class="group-head" data-color={g?.color ?? 'none'}>
						<h3 class="group-title">{g ? g.label : 'No group'}</h3>
					</li>
				{/if}
				<li class="row" class:grouped={!!s.group_id && !!groupOf(s.group_id)} data-color={groupOf(s.group_id)?.color}>
					<div class="row-head">
						<span class="place" aria-hidden="true">{i + 1}</span>
						<span class="name">{s.name}</span>
						{#if kindOf(s) !== 'prompt'}<span class="skill">{kindLabel(kindOf(s))}</span>{/if}
						{#if s.skill}<span class="skill">Skill: {s.skill}</span>{/if}
						{#if s.profile}<span class="skill">Profile: {s.profile}</span>{/if}
						{#if limitsSummary(s)}<span class="skill">Limits: {limitsSummary(s)}</span>{/if}
					</div>
					{#if s.prompt}<p class="prompt">{s.prompt}</p>{/if}
					{#if callsWorkflow(kindOf(s))}<p class="prompt">{callSummary(s, workflowName(s.call_workflow_id))}</p>{/if}
					{#if kindOf(s) === 'join'}<p class="prompt">Waits for every branch of the split before it.</p>{/if}
					<ul class="answers" aria-label="Answers of {s.name}">
						{#each s.answers ?? [] as a (a.id)}
							<li class="output">
								<span class="answer">{a.label}</span>
								{@render target(s, a.id, a.label)}
								{#if a.condition}<span class="condition">When: {a.condition}</span>{/if}
							</li>
						{/each}
						<li class="output">
							<span class="answer implicit" title="Every step has this output: the fall-through when no answer above is chosen.">{ANY_ANSWER}</span>
							{@render target(s, null, ANY_ANSWER)}
						</li>
					</ul>
					{#each warningsOf(s.id) as p, k (k)}
						<p class="warning">{p.message}</p>
					{/each}
					{#if canManage}
						<div class="row-actions">
							<button type="button" class="button" disabled={busy} onclick={() => open(s)}>
								Edit<span class="sr-only"> {s.name}</span>
							</button>
							<button type="button" class="button" disabled={busy || i === 0} onclick={() => move(s, i - 1)}>
								Move up<span class="sr-only"> {s.name}</span>
							</button>
							<button type="button" class="button" disabled={busy || i === steps.length - 1} onclick={() => move(s, i + 1)}>
								Move down<span class="sr-only"> {s.name}</span>
							</button>
							<button type="button" class="button danger" disabled={busy} onclick={() => ((confirm = s), clearMessages())}>
								Delete<span class="sr-only"> {s.name}</span>
							</button>
						</div>
					{/if}
				</li>
			{/each}
		</ol>
	{/if}

	{#if confirm}
		<ConfirmDialog
			title="Delete {confirm.name}?"
			confirmLabel="Delete"
			busyLabel="Deleting…"
			{busy}
			oncancel={() => (confirm = null)}
			onconfirm={() => confirm && remove(confirm)}
		>
			<p>The step is removed, and the steps after it move up one place.</p>
		</ConfirmDialog>
	{/if}

	{#if canManage && !loading && !listError}
		<section class="groups" aria-label="Groups">
			<h4>Groups</h4>
			{#each groups as g (g.id)}
				<div class="group-row">
					<input type="text" aria-label="Name of group {g.label}" value={g.label} maxlength="100" disabled={busy} onchange={(e) => renameGroup(g, e.currentTarget)} />
					<select aria-label="Colour of group {g.label}" value={g.color} disabled={busy} onchange={(e) => recolorGroup(g, e.currentTarget.value as GroupColor)}>
						{#each GROUP_COLORS as c (c)}<option value={c}>{c}</option>{/each}
					</select>
					<button type="button" class="button danger" disabled={busy} onclick={() => ((confirmGroup = g), clearMessages())}>Delete<span class="sr-only"> group {g.label}</span></button>
				</div>
			{/each}
			<div class="group-row">
				<input type="text" aria-label="Name of the new group" placeholder="New group" bind:value={newGroupLabel} maxlength="100" disabled={busy} />
				<select aria-label="Colour of the new group" value={newGroupColor} onchange={(e) => (newGroupColor = e.currentTarget.value as GroupColor)} disabled={busy}>
					{#each GROUP_COLORS as c (c)}<option value={c}>{c}</option>{/each}
				</select>
				<button type="button" class="button" disabled={busy || newGroupLabel.trim() === ''} onclick={addGroup}>Add a group</button>
			</div>
			<p class="field-note">A group is only a labelled box on the graph: it does not change how the workflow runs. Deleting one keeps its steps.</p>
		</section>
	{/if}

	{#if confirmGroup}
		<ConfirmDialog title="Delete group {confirmGroup.label}?" confirmLabel="Delete group" busyLabel="Deleting…" {busy} oncancel={() => (confirmGroup = null)} onconfirm={() => confirmGroup && removeGroup(confirmGroup)}>
			<p>This removes the heading only. Its steps stay.</p>
		</ConfirmDialog>
	{/if}

	{#if canManage}
		{#if form === null}
			<div class="form-actions">
				<button type="button" class="button primary" disabled={busy || loading} onclick={() => open(null)}>Add a step</button>
			</div>
		{:else}
			<form class="set" bind:this={formEl} onsubmit={save} aria-label={form.id === null ? 'Add a step' : 'Edit a step'} novalidate>
				<h4>{form.id === null ? 'Add a step' : `Edit ${name}`}</h4>

				<div class="field">
					<label for="step-name">Name</label>
					<input id="step-name" type="text" bind:value={name} disabled={busy} maxlength="100" autocomplete="off" aria-describedby="step-name-note" />
					<p class="field-note" id="step-name-note">Up to 100 characters. Unique in the workflow, ignoring case.</p>
				</div>

				<div class="field">
					<label for="step-kind">Kind</label>
					<select id="step-kind" value={kind} onchange={(e) => ((kind = e.currentTarget.value as StepKind), kind === 'approval' && answers.length === 0 && (answers = DEFAULT_GATE_ANSWERS.map((label) => ({ label, condition: '' }))))} disabled={busy || form.id !== null} aria-describedby="step-kind-note">
						{#each ADDABLE_KINDS as k (k.kind)}<option value={k.kind}>{k.label}</option>{/each}
					</select>
					<p class="field-note" id="step-kind-note">{form.id === null ? 'A prompt step runs an agent. A join waits for parallel branches. A sub-workflow runs another workflow; a for-each runs it once per item of a list.' : 'The kind of a step cannot change. Delete the step and add a new one to change it.'}</p>
				</div>

				{#if hasPrompt(kind)}
				<div class="field">
					<label for="step-prompt">{kind === 'approval' ? 'Message' : 'Prompt'}</label>
					<PromptField id="step-prompt" rows={5} bind:value={prompt} disabled={busy} maxlength={20000} suggestions={kind === 'approval' ? referenceSuggestions(inputs, steps, form.id ?? undefined) : promptSuggestions(inputs)} />
					{#if kind === 'approval'}<p class="field-note">What the person reads when the run waits here. Type {'{{'} to put in an input or an earlier step’s result.</p>{/if}
				</div>
				{/if}

				{#if kind === 'approval'}
					<StepShowOutputs idPrefix="step" bind:value={showOutputs} options={showOutputOptions(steps, form.id ?? undefined)} disabled={busy} />
				{/if}

				{#if callsWorkflow(kind)}
					<WorkflowKindFields idPrefix="step-call" {kind} {workflows} bind:callID bind:inputMap bind:listPath bind:concurrency suggestions={referenceSuggestions(inputs, steps, form.id ?? undefined)} listOptions={listPathOptions(steps, form.id ?? undefined)} disabled={busy} />
				{/if}

				{#if takesAnswers(kind)}
				<fieldset class="field" aria-describedby="step-answers-note">
					<legend>Answers</legend>
					<p class="field-note" id="step-answers-note">
						The answers this step can return, each up to 50 characters and none repeated. Every step also has an <strong>Any</strong> output
						that is used when no answer is chosen, so it is not declared here.
					</p>
					{#each answers as _, i (i)}
						<div class="answer-row">
							<input type="text" aria-label="Answer {i + 1}" bind:value={answers[i].label} disabled={busy} maxlength="50" autocomplete="off" />
							<button type="button" class="button" disabled={busy} onclick={() => removeAnswer(i)} aria-label="Remove answer {i + 1}">Remove</button>
							<textarea
								class="condition-input"
								rows="2"
								aria-label="When to pick answer {i + 1} (optional)"
								placeholder="When should the agent pick this answer? (optional)"
								bind:value={answers[i].condition}
								disabled={busy}
								maxlength="1000"
							></textarea>
						</div>
					{/each}
					<div>
						<button type="button" class="button" disabled={busy || answers.length >= 20} onclick={addAnswer}>Add an answer</button>
					</div>
				</fieldset>
				{/if}

				{#if kind === 'prompt'}
				<div class="field">
					<label for="step-skill">Skill (optional)</label>
					<NamePicker id="step-skill" label="Skill (optional)" bind:value={skill} names={skillNames} status={skillStatus} complete={skillComplete} disabled={busy} describedby="step-skill-note" resetKey={form?.id ?? 'new'} />
					<p class="field-note" id="step-skill-note">
						Pick an organization or install skill, or choose Other for any skill name. A project’s own skills are looked up when the workflow
						runs, so a name that is not listed is fine.
					</p>
				</div>

				<div class="field">
					<label for="step-profile">Profile (optional)</label>
					<NamePicker id="step-profile" label="Profile (optional)" bind:value={profile} names={profileNames} status={profileStatus} complete={profileComplete} disabled={busy} describedby="step-profile-note" resetKey={form?.id ?? 'new'} />
					<p class="field-note" id="step-profile-note">
						The profile the step runs on. None is the project’s default. A project’s own profiles are looked up when the workflow runs, so choose
						Other for a name that is not listed.
					</p>
				</div>

				{#if groups.length > 0}
					<div class="field">
						<label for="step-group">Group (optional)</label>
						<select id="step-group" value={groupID} onchange={(e) => (groupID = e.currentTarget.value)} disabled={busy}>
							<option value="">No group</option>
							{#each groups as g (g.id)}<option value={g.id}>{g.label}</option>{/each}
						</select>
						<p class="field-note">A group is only a labelled box on the graph: it does not change how the workflow runs.</p>
					</div>
				{/if}

				<ResourceLimitsFields idPrefix="step" bind:value={limits} disabled={busy} bind:ceiling={limitsCeiling} />
				{/if}

				{#if hasPrompt(kind)}<StepOutputs idPrefix="step" bind:rows={outputRows} disabled={busy} gate={kind === 'approval'} />{/if}

				{#if formError}<p class="field-error" role="alert">{formError}</p>{/if}
				<div class="form-actions">
					<button type="submit" class="button primary" disabled={busy}>{busy ? 'Saving…' : form.id === null ? 'Add step' : 'Save step'}</button>
					<button type="button" class="button" disabled={busy} onclick={() => ((form = null), (formError = null))}>Cancel</button>
				</div>
			</form>
		{/if}
	{/if}
</div>

<style>
	.steps-editor {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.error,
	.field-error,
	.notice {
		margin: 0;
	}

	.error,
	.field-error {
		color: var(--tone-red);
	}

	.field-error {
		font-size: 0.85rem;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s, 0.5rem);
	}

	.row {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		padding: var(--space-s, 0.5rem);
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
	}

	.row-head {
		display: flex;
		align-items: baseline;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.group-head {
		margin-top: var(--space-xs, 0.25rem);
		border-bottom: 2px solid var(--divider);
	}

	.group-head[data-color='blue'],
	.row[data-color='blue'] {
		--tint: var(--tone-blue);
	}
	.group-head[data-color='green'],
	.row[data-color='green'] {
		--tint: var(--tone-green);
	}
	.group-head[data-color='amber'],
	.row[data-color='amber'] {
		--tint: var(--tone-amber);
	}
	.group-head[data-color='red'],
	.row[data-color='red'] {
		--tint: var(--tone-red);
	}
	.group-head[data-color='purple'],
	.row[data-color='purple'] {
		--tint: var(--tone-purple);
	}
	.group-head[data-color='teal'],
	.row[data-color='teal'] {
		--tint: var(--tone-teal);
	}
	.group-head[data-color='pink'],
	.row[data-color='pink'] {
		--tint: var(--tone-pink);
	}
	.group-head[data-color='gray'],
	.row[data-color='gray'] {
		--tint: var(--tone-gray);
	}
	.group-head[data-color] {
		border-bottom-color: var(--tint, var(--divider));
	}
	.row.grouped {
		border-left: 4px solid var(--tint, var(--border));
	}

	.group-title {
		margin: 0;
		font-size: 1rem;
		overflow-wrap: anywhere;
	}

	.groups {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.groups h4 {
		margin: 0;
	}

	.group-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-s, 0.5rem);
	}

	.group-row input,
	.group-row select,
	.field select {
		font: inherit;
		min-height: 44px;
		box-sizing: border-box;
	}

	.group-row input {
		flex: 1;
		min-width: 8rem;
		max-width: 24rem;
	}

	.place {
		color: var(--ink-dim);
	}

	.name {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	.skill {
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.prompt {
		margin: 0;
		overflow-wrap: anywhere;
		white-space: pre-wrap;
		color: var(--ink-dim);
	}

	.answers {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
	}

	.answer {
		padding: 0.1rem 0.5rem;
		border: var(--edge-width) solid var(--border);
		border-radius: var(--radius-xs);
		overflow-wrap: anywhere;
	}

	.output {
		display: flex;
		align-items: center;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		max-width: 100%;
	}

	.answers:has(.output) {
		display: grid;
	}

	.target {
		font: inherit;
		min-height: 44px;
		max-width: 100%;
		min-width: 0;
		box-sizing: border-box;
	}

	.branches {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		margin: 0;
		padding: 0;
		list-style: none;
	}
	.branches li {
		display: flex;
		align-items: center;
		gap: var(--space-xs, 0.25rem);
	}
	.target-text {
		overflow-wrap: anywhere;
	}

	.warning {
		margin: 0;
		color: var(--tone-amber);
		font-size: 0.9rem;
		overflow-wrap: anywhere;
	}

	.ok {
		margin: 0;
		color: var(--ink-dim);
	}

	.answer.implicit {
		border-style: dashed;
		color: var(--ink-dim);
	}

	.row-actions,
	.form-actions {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}

	.set {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.set h4 {
		margin: 0;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
		margin: 0;
		padding: 0;
		border: 0;
	}

	.field label,
	.field legend {
		font-weight: var(--font-semibold);
		padding: 0;
	}

	.field-note {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.field input[type='text'],
	.field textarea {
		font: inherit;
		min-height: 44px;
		max-width: 40rem;
		width: 100%;
		box-sizing: border-box;
	}

	.field textarea {
		resize: vertical;
	}

	.answer-row {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		align-items: center;
		max-width: 40rem;
	}

	.answer-row input {
		flex: 1;
		min-width: 0;
	}

	.condition-input {
		flex: 1 1 100%;
		min-width: 0;
		resize: vertical;
	}

	.condition {
		flex-basis: 100%;
		font-size: var(--font-size-s, 0.875rem);
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.steps-editor :global(.button) {
		min-height: 44px;
		display: inline-flex;
		align-items: center;
		justify-content: center;
	}

	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
</style>
