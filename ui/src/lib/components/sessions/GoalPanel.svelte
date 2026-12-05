<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { ApiError, problemText, type ApiClient, type LabEvent } from '$lib/api';
	import {
		approveGoalProposal,
		clearSessionGoal,
		CRITERIA_MAX,
		getSessionGoalState,
		goalBody,
		goalProblems,
		OBJECTIVE_MAX,
		rejectGoalProposal,
		setSessionGoal,
		type GoalProposal,
		type SessionGoal
	} from '$lib/api/goal';
	import type { AgentEventJSON } from '$lib/agentEvent';
	import ModalDialog from './ModalDialog.svelte';

	/**
	 * A session's goal (IMM-3059), compact above the stream: the objective, a status badge, the criteria on demand and
	 * the agent's evidence (met) or reason (blocked). Set, Edit and Clear are for the person who started the session or a
	 * Project Manager. `canManage` is what the participants read already says (absent until it is read, when the controls
	 * show and the server's answer decides); a 403 on a change hides them for good and leaves the goal read-only. A
	 * `goal_changed` or `goal_proposed` notice on the session stream (found in `events`) makes it read the goal again.
	 *
	 * A goal an agent proposed (IMM-3060) is shown as pending, with the agent's note: nothing changes until the owner
	 * approves it, and Approve and Reject are for whoever may change the goal. Everyone else reads it.
	 *
	 * IMM-3068: the goal is a compact icon button, mounted beside the permission mode button in the status row, in place
	 * of the panel that sat above the stream. The button carries the status (a coloured dot, and its name in the label)
	 * and a pending proposal (an amber dot), so both stay noticeable; it opens the panel in a dialog. The panel, and who
	 * may change what, are as they were.
	 */
	let {
		client,
		projectID,
		sessionID,
		events = [],
		canManage,
		api = { get: getSessionGoalState, set: setSessionGoal, clear: clearSessionGoal, approve: approveGoalProposal, reject: rejectGoalProposal }
	}: {
		client?: ApiClient;
		projectID: string;
		sessionID: string;
		/** The session's events held so far: the newest `goal_changed` or `goal_proposed` notice among them triggers a read. */
		events?: readonly LabEvent[];
		/** The viewer may change the goal (ParticipantYou.can_manage); left out until known. */
		canManage?: boolean;
		/** The calls, so a test can stand in for the server. */
		api?: {
			get: typeof getSessionGoalState;
			set: typeof setSessionGoal;
			clear: typeof clearSessionGoal;
			approve: typeof approveGoalProposal;
			reject: typeof rejectGoalProposal;
		};
	} = $props();

	let goal = $state<SessionGoal | null>(null);
	let proposal = $state<GoalProposal | null>(null);
	let refused = $state(false);
	let editing = $state(false);
	let open = $state(false);
	let opener: HTMLElement | undefined = $state();
	let confirming = $state(false);
	let showMore = $state(false);
	let busy = $state(false);
	let error = $state('');
	let proposalError = $state('');
	let objective = $state('');
	let criteria = $state('');
	let seq = 0;

	const mayChange = $derived(canManage !== false && !refused);
	const problems = $derived(goalProblems(objective, criteria));
	const invalid = $derived(Object.keys(problems).length > 0);
	// The newest goal_changed or goal_proposed notice: reading again whenever it moves, and once on mount.
	const marker = $derived.by(() => {
		for (let i = events.length - 1; i >= 0; i--) {
			const e = events[i];
			const code = e.kind === 'notice' ? (e.event as AgentEventJSON | undefined)?.notice?.code : undefined;
			if (code === 'goal_changed' || code === 'goal_proposed') return e.seq;
		}
		return 0;
	});

	async function load(pid: string, sid: string) {
		const n = ++seq;
		try {
			const got = await api.get(client, pid, sid);
			if (n === seq) {
				goal = got.goal;
				proposal = got.proposal;
			}
		} catch {
			// The goal is a convenience: a failed read keeps what is shown, and the next notice reads again.
		}
	}

	$effect(() => {
		void marker;
		const pid = projectID;
		const sid = sessionID;
		untrack(() => void load(pid, sid));
	});

	// Another session: nothing of this one's stays on screen.
	let was = untrack(() => sessionID);
	$effect.pre(() => {
		if (sessionID === was) return;
		was = sessionID;
		goal = null;
		proposal = null;
		proposalError = '';
		refused = false;
		editing = false;
		confirming = false;
		showMore = false;
		open = false;
		error = '';
	});

	function refusal(e: unknown, what: string): string {
		if (e instanceof ApiError) return problemText(e.problem) || `Could not ${what} (${e.status}).`;
		return `Could not ${what}. Please try again.`;
	}

	/** Run a change; a 403 turns the controls off. */
	async function change(what: string, run: () => Promise<SessionGoal | null>): Promise<boolean> {
		busy = true;
		error = '';
		try {
			const got = await run();
			++seq;
			goal = got;
			return true;
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) {
				refused = true;
				editing = false;
				confirming = false;
			} else error = refusal(e, what);
			return false;
		} finally {
			busy = false;
		}
	}

	/** Decide the pending proposal as it was shown; a proposal replaced since is 409, and the panel reads again. */
	async function decide(approve: boolean) {
		const shown = proposal;
		if (!shown || busy) return;
		busy = true;
		proposalError = '';
		try {
			const got = await (approve ? api.approve : api.reject)(client, projectID, sessionID, shown.proposed_at);
			++seq;
			proposal = null;
			goal = got ?? goal;
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) refused = true;
			else if (e instanceof ApiError && e.status === 409) {
				proposalError = 'The proposal changed before you decided. Read the new one and decide again.';
				void load(projectID, sessionID);
			} else proposalError = refusal(e, approve ? 'approve the proposal' : 'reject the proposal');
		} finally {
			busy = false;
		}
	}

	function startEdit() {
		objective = goal?.objective ?? '';
		criteria = goal?.criteria ?? '';
		error = '';
		confirming = false;
		editing = true;
	}

	async function save() {
		if (invalid || busy) return;
		if (await change('save the goal', () => api.set(client, projectID, sessionID, goalBody(objective, criteria)))) editing = false;
	}

	async function clear() {
		if (busy) return;
		if (await change('clear the goal', () => api.clear(client, projectID, sessionID))) confirming = false;
	}

	const SHAPES = { active: 'filled', met: 'check', blocked: 'bang', cleared: 'ring' } as const;
	const MARKS = { active: '', met: '\u2713', blocked: '!', cleared: '' } as const;
	const LABELS = { active: 'Active', met: 'Met', blocked: 'Blocked', cleared: 'Cleared' } as const;
	const outcome = $derived(goal?.status === 'met' ? goal.evidence : goal?.status === 'blocked' ? goal.reason : '');
	const buttonLabel = $derived(
		proposal ? `Session goal: proposal pending${goal ? `, goal ${LABELS[goal.status].toLowerCase()}` : ''}` : goal ? `Session goal: ${LABELS[goal.status].toLowerCase()}` : 'Session goal: none set'
	);
	const visible = $derived(!!(goal || proposal || editing || mayChange));
	// IMM-3068: when everything this shows goes away while the dialog is open (the goal or proposal went elsewhere),
	// the button and dialog unmount and focus would fall to the page. Take it to the composer, else the status row.
	let fallbackRow: HTMLElement | null = null;
	$effect.pre(() => {
		if (open && visible) fallbackRow = opener?.closest<HTMLElement>('[data-testid="status-row"]') ?? null;
	});
	$effect(() => {
		if (visible || !untrack(() => open)) return;
		open = false;
		const row = fallbackRow;
		fallbackRow = null;
		void tick().then(() => {
			const at = document.activeElement;
			if (at && at !== document.body) return;
			const target = row?.closest('.follow')?.querySelector<HTMLElement>('textarea, input[type="text"]') ?? row;
			if (!target) return;
			if (target === row) target.tabIndex = -1;
			target.focus();
		});
	});
	const details = $derived((goal?.criteria ?? '') !== '' || outcome !== '');
</script>

{#if goal || proposal || editing || mayChange}
	<span class="entry" data-testid="goal-entry">
		<button
			type="button"
			class="icon"
			data-testid="goal-button"
			data-status={goal?.status ?? 'none'}
			data-proposal={proposal ? 'pending' : undefined}
			bind:this={opener}
			aria-haspopup="dialog"
			aria-expanded={open}
			aria-label={buttonLabel}
			title={buttonLabel}
			onclick={() => (open = true)}>
			<svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false"><path d="M6 21V4" /><path d="M6 4h11l-2.5 4 2.5 4H6" /></svg>
			<!-- Each state has its own shape as well as its own colour (WCAG 1.4.1); the label above carries the state in words. -->
			{#if proposal}<span class="dot proposal-dot" data-testid="goal-proposal-dot" data-shape="question" aria-hidden="true">?</span>
			{:else if goal}<span class="dot" data-testid="goal-dot" data-status={goal.status} data-shape={SHAPES[goal.status]} aria-hidden="true">{MARKS[goal.status]}</span>{/if}
		</button>
	</span>
	<ModalDialog bind:open {opener} title="Session goal" titleID={`goal-title-${sessionID}`} testid="goal-backdrop">
	<section class="goal" data-testid="goal-panel" data-status={goal?.status ?? 'none'}>
		{#if editing}
			<form
				class="form"
				onsubmit={(e) => {
					e.preventDefault();
					void save();
				}}>
				<label class="field">
					<span>Objective</span>
					<input type="text" bind:value={objective} aria-label="Goal objective" aria-invalid={problems.objective ? 'true' : undefined} />
					<small class:error={!!problems.objective}>{problems.objective ?? `${[...objective.trim()].length} of ${OBJECTIVE_MAX} characters.`}</small>
				</label>
				<label class="field">
					<span>Criteria (optional)</span>
					<textarea rows="3" bind:value={criteria} aria-label="Goal criteria" aria-invalid={problems.criteria ? 'true' : undefined}></textarea>
					<small class:error={!!problems.criteria}>{problems.criteria ?? `How the session knows it is done. At most ${CRITERIA_MAX} characters.`}</small>
				</label>
				{#if error}<p class="error" role="alert">{error}</p>{/if}
				<div class="actions">
					<button type="submit" class="button" disabled={invalid || busy}>{busy ? 'Saving…' : 'Save goal'}</button>
					<button type="button" class="button" disabled={busy} onclick={() => (editing = false)}>Cancel</button>
				</div>
			</form>
		{:else if goal}
			<div class="row">
				<span class="badge" data-status={goal.status} data-testid="goal-status">{LABELS[goal.status]}</span>
				<span class="objective" data-testid="goal-objective">{goal.objective}</span>
				{#if details}
					<button type="button" class="link" aria-expanded={showMore} onclick={() => (showMore = !showMore)}>{showMore ? 'Hide details' : 'Details'}</button>
				{/if}
				{#if mayChange && !confirming}
					<button type="button" class="link" onclick={startEdit}>{goal.status === 'cleared' ? 'Set again' : 'Edit goal'}</button>
					{#if goal.status !== 'cleared'}<button type="button" class="link" onclick={() => (confirming = true)}>Clear goal</button>{/if}
				{/if}
			</div>
			{#if showMore && details}
				<div class="more" data-testid="goal-details">
					{#if goal.criteria}<p><strong>Criteria.</strong> {goal.criteria}</p>{/if}
					{#if outcome}<p><strong>{goal.status === 'met' ? 'Evidence.' : 'Reason.'}</strong> {outcome}</p>{/if}
				</div>
			{/if}
			{#if confirming}
				<div class="confirm" role="group" aria-label="Clear the goal?">
					<span>Clear this goal? Its objective is kept in the record.</span>
					<button type="button" class="button danger" disabled={busy} onclick={() => void clear()}>{busy ? 'Clearing…' : 'Clear goal'}</button>
					<button type="button" class="button" disabled={busy} onclick={() => (confirming = false)}>Keep goal</button>
				</div>
			{/if}
			{#if error}<p class="error" role="alert">{error}</p>{/if}
		{:else if mayChange && !proposal}
			<button type="button" class="link" onclick={startEdit}>Set goal</button>
		{/if}
		{#if proposal && !editing}
			<div class="proposal" role="group" aria-label="Proposed goal" data-testid="goal-proposal">
				<p><strong>The agent proposes {goal && goal.status === 'active' ? 'a different goal' : 'a goal'}.</strong> It is pending: nothing changes until the owner approves it.</p>
				<p class="text" data-testid="proposal-objective"><strong>Objective.</strong> {proposal.objective}</p>
				{#if proposal.criteria}<p class="text" data-testid="proposal-criteria"><strong>Criteria.</strong> {proposal.criteria}</p>{/if}
				{#if proposal.note}<p class="text" data-testid="proposal-note"><strong>Why.</strong> {proposal.note}</p>{/if}
				{#if mayChange}
					<div class="actions">
						<button type="button" class="button" disabled={busy} onclick={() => void decide(true)}>Approve proposal</button>
						<button type="button" class="button" disabled={busy} onclick={() => void decide(false)}>Reject proposal</button>
					</div>
					{#if goal && goal.status === 'active'}<small>Approving replaces the current goal and starts it over.</small>{/if}
				{:else}
					<small data-testid="proposal-readonly">The session's owner decides.</small>
				{/if}
				{#if proposalError}<p class="error" role="alert">{proposalError}</p>{/if}
			</div>
		{/if}
	</section>
	</ModalDialog>
{/if}

<style>
	.entry {
		display: inline-flex;
		align-items: center;
		flex: none;
	}

	.icon {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0;
		border: none;
		border-radius: 0.35rem;
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.icon:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	.icon svg {
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.dot {
		position: absolute;
		top: 0.35rem;
		right: 0.35rem;
		display: grid;
		place-items: center;
		box-sizing: border-box;
		width: 0.9rem;
		height: 0.9rem;
		border-radius: 999px;
		background: var(--tone-blue);
		color: var(--text-on-accent);
		font-size: 0.65rem;
		font-weight: 800;
		line-height: 1;
	}

	.dot[data-status='met'] {
		background: var(--tone-green);
	}

	.dot[data-status='blocked'] {
		background: var(--tone-red);
	}

	/* Cleared is a hollow ring: no fill, so it differs from the filled active dot without colour. */
	.dot[data-shape='ring'] {
		background: transparent;
		border: 2px solid var(--ink-dim);
	}

	.dot.proposal-dot {
		background: var(--tone-amber);
	}

	.goal {
		display: grid;
		gap: 0.4rem;
		min-width: 0;
		padding: 0.4rem 0.6rem;
		border: var(--edge-width, 1px) solid var(--divider);
		border-radius: 0.4rem;
		font-size: var(--text-s, 0.9rem);
	}

	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.6rem;
		min-width: 0;
	}

	.objective {
		flex: 1 1 12rem;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.badge {
		flex: none;
		padding: 0.05rem 0.5rem;
		border: 1px solid currentColor;
		border-radius: 999px;
		font-weight: 600;
		color: var(--tone-blue);
	}

	.badge[data-status='met'] {
		color: var(--tone-green);
	}

	.badge[data-status='blocked'] {
		color: var(--tone-red);
	}

	.badge[data-status='cleared'] {
		color: var(--ink-dim);
	}

	.proposal {
		display: grid;
		gap: 0.3rem;
		padding-top: 0.3rem;
		border-top: var(--edge-width, 1px) dashed var(--divider);
	}

	.proposal p {
		margin: 0;
	}

	.proposal .text {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.more p {
		margin: 0.2rem 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}

	.link,
	.button {
		font: inherit;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.link {
		border: none;
		text-decoration: underline;
	}

	.button {
		border: var(--edge-control, 1px) solid var(--border);
		border-radius: 0.35rem;
	}

	.button.danger {
		border-color: var(--tone-red);
		color: var(--tone-red);
	}

	.confirm,
	.actions {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
	}

	.form,
	.field {
		display: grid;
		gap: 0.3rem;
	}

	.field > span {
		font-weight: 600;
	}

	input,
	textarea {
		font: inherit;
		color: inherit;
		width: 100%;
		min-width: 0;
	}

	textarea {
		resize: vertical;
	}

	small {
		color: var(--ink-dim);
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	@media (max-width: 640px) {
		input,
		textarea {
			font-size: 1rem;
		}
	}
</style>
