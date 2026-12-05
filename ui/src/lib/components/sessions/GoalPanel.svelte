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
	 *
	 * IMM-3069: the dialog is the form, with two buttons only: Set and Clear. The objective and criteria are fields
	 * prefilled from the pending proposal, else the goal; a cleared goal is not prefilled (the fields are empty, IMM-3073). Set with a proposal
	 * pending approves it when the fields still equal it, else PUTs the edited goal and rejects the proposal so it does
	 * not linger. Clear rejects a pending proposal and clears an active goal. IMM-3070: the dialog has no Done button: a successful Set or Clear closes it and returns focus to the flag button; an error keeps it open. Escape or a tap on the backdrop closes it too (the only ways for a read-only viewer).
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
	let open = $state(false);
	let opener: HTMLElement | undefined = $state();
	let acting = $state<'' | 'set' | 'clear'>('');
	let error = $state('');
	let objective = $state('');
	let criteria = $state('');
	let seq = 0;
	const busy = $derived(acting !== '');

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

	// What the fields are prefilled from: the pending proposal, else the goal. A cleared goal is not prefilled (IMM-3073).
	const base = $derived(proposal ? { objective: proposal.objective, criteria: proposal.criteria ?? '' } : goal && goal.status !== 'cleared' ? { objective: goal.objective, criteria: goal.criteria ?? '' } : { objective: '', criteria: '' });
	const baseKey = $derived(proposal ? `p|${proposal.proposed_at}|${proposal.objective}|${proposal.criteria ?? ''}` : goal && goal.status !== 'cleared' ? `g|${goal.updated_at}|${goal.status}|${goal.objective}|${goal.criteria ?? ''}` : '');
	let seeded = { key: '', objective: '', criteria: '' };
	function seed() {
		objective = base.objective;
		criteria = base.criteria;
		seeded = { key: baseKey, objective: base.objective, criteria: base.criteria };
	}
	// A new source reseeds the fields unless the person has edited them; opening the dialog always reseeds.
	$effect(() => {
		const k = baseKey;
		untrack(() => {
			if (k === seeded.key) return;
			if (objective === seeded.objective && criteria === seeded.criteria) seed();
			else seeded = { ...seeded, key: k };
		});
	});
	let wasOpen = false;
	$effect(() => {
		const o = open;
		untrack(() => {
			if (o && !wasOpen) seed();
			wasOpen = o;
		});
	});

	// Another session: nothing of this one's stays on screen.
	let was = untrack(() => sessionID);
	$effect.pre(() => {
		if (sessionID === was) return;
		was = sessionID;
		goal = null;
		proposal = null;
		refused = false;
		open = false;
		error = '';
		objective = '';
		criteria = '';
		seeded = { key: '', objective: '', criteria: '' };
	});

	function refusal(e: unknown, what: string): string {
		if (e instanceof ApiError) return problemText(e.problem) || `Could not ${what} (${e.status}).`;
		return `Could not ${what}. Please try again.`;
	}

	/** A failed call: a 403 turns the controls off for good, a 409 on a proposal reads the new one. */
	function fail(e: unknown, what: string) {
		if (e instanceof ApiError && e.status === 403) refused = true;
		else if (e instanceof ApiError && e.status === 409) {
			error = 'The proposal changed before you decided. Read the new one and decide again.';
			void load(projectID, sessionID);
		} else error = refusal(e, what);
	}

	const sameAsProposal = $derived(!!proposal && objective.trim() === proposal.objective.trim() && criteria.trim() === (proposal.criteria ?? '').trim());

	// The edited goal was saved and only dismissing the proposal failed: a retry rejects, and does not PUT again.
	let saved: string | null = null;
	const savedKey = () => `${proposal?.proposed_at}|${objective.trim()}|${criteria.trim()}`;
	const unchanged = $derived(!proposal && !!goal && goal.status !== 'cleared' && objective.trim() === goal.objective.trim() && criteria.trim() === (goal.criteria ?? '').trim());

	/** A change went through: close the dialog and give focus back to the flag button. */
	async function finish() {
		open = false;
		await tick();
		opener?.focus();
	}

	async function set() {
		if (invalid || busy || unchanged) return;
		const shown = proposal;
		let phase = shown && sameAsProposal ? 'approve the proposal' : 'save the goal';
		acting = 'set';
		error = '';
		try {
			if (shown && sameAsProposal) {
				const got = await api.approve(client, projectID, sessionID, shown.proposed_at);
				++seq;
				proposal = null;
				goal = got ?? goal;
			} else {
				if (!shown || saved !== savedKey()) {
					const got = await api.set(client, projectID, sessionID, goalBody(objective, criteria));
					++seq;
					goal = got;
					if (shown) saved = savedKey();
				}
				if (shown) {
					// The edited goal replaces the proposal: reject it so it does not linger.
					phase = 'dismiss the proposal';
					await api.reject(client, projectID, sessionID, shown.proposed_at);
					saved = null;
					proposal = null;
				}
			}
			void finish();
		} catch (e) {
			if (phase === 'dismiss the proposal' && !(e instanceof ApiError && (e.status === 403 || e.status === 409))) error = 'Saved the goal, but could not dismiss the proposal.';
			else fail(e, phase);
		} finally {
			acting = '';
		}
	}

	async function clear() {
		if (busy) return;
		const shown = proposal;
		acting = 'clear';
		error = '';
		try {
			if (shown) {
				await api.reject(client, projectID, sessionID, shown.proposed_at);
				++seq;
				proposal = null;
			}
			if (goal?.status === 'active') {
				const got = await api.clear(client, projectID, sessionID);
				++seq;
				goal = got;
			}
			void finish();
		} catch (e) {
			fail(e, 'clear the goal');
		} finally {
			acting = '';
		}
	}

	const SHAPES = { active: 'filled', met: 'check', blocked: 'bang', cleared: 'ring' } as const;
	const MARKS = { active: '', met: '\u2713', blocked: '!', cleared: '' } as const;
	const LABELS = { active: 'Active', met: 'Met', blocked: 'Blocked', cleared: 'Cleared' } as const;
	const outcome = $derived(goal?.status === 'met' ? goal.evidence : goal?.status === 'blocked' ? goal.reason : '');
	const buttonLabel = $derived(
		proposal ? `Session goal: proposal pending${goal ? `, goal ${LABELS[goal.status].toLowerCase()}` : ''}` : goal ? `Session goal: ${LABELS[goal.status].toLowerCase()}` : 'Session goal: none set'
	);
	const visible = $derived(!!(goal || proposal || mayChange));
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
	const canClear = $derived(goal?.status === 'active' || !!proposal);
</script>

{#if goal || proposal || mayChange}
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
	<ModalDialog bind:open {opener} title="Session goal" titleID={`goal-title-${sessionID}`} testid="goal-backdrop" closeButton={false}>
	<section class="goal" data-testid="goal-panel" data-status={goal?.status ?? 'none'}>
		<p class="state">Status: <span data-testid="goal-status" data-status={goal?.status ?? 'none'}>{goal ? LABELS[goal.status] : 'No goal'}</span></p>
		{#if outcome}<p class="text outcome" data-testid="goal-outcome"><strong>{goal?.status === 'met' ? 'Evidence.' : 'Reason.'}</strong> {outcome}</p>{/if}
		{#if proposal}
			{#if mayChange}<p class="text" data-testid="goal-proposal">Proposed by the agent{proposal.note ? `: ${proposal.note}` : ''}. Nothing changes until you Set it.</p>{/if}
		{/if}
		{#if mayChange}
			<form
				class="form"
				onsubmit={(e) => {
					e.preventDefault();
					void set();
				}}>
				<label class="field">
					<span>Objective</span>
					<input type="text" bind:value={objective} aria-label="Goal objective" aria-describedby={`goal-objective-hint-${sessionID}`} aria-invalid={problems.objective ? 'true' : undefined} />
					<small id={`goal-objective-hint-${sessionID}`}>What this session should achieve, in one line.</small>
					{#if problems.objective}<small class="error">{problems.objective}</small>{/if}
				</label>
				<label class="field">
					<span>Criteria</span>
					<textarea rows="4" bind:value={criteria} aria-label="Goal criteria" aria-describedby={`goal-criteria-hint-${sessionID}`} aria-invalid={problems.criteria ? 'true' : undefined}></textarea>
					<small id={`goal-criteria-hint-${sessionID}`}>Optional. The checks that prove it is done; the agent must show evidence for each before it reports the goal met.</small>
					{#if problems.criteria}<small class="error">{problems.criteria}</small>{/if}
				</label>
				{#if error}<p class="error" role="alert">{error}</p>{/if}
				<div class="actions">
					<button type="submit" class="button" disabled={invalid || busy || unchanged}>{acting === 'set' ? 'Setting…' : 'Set'}</button>
					<button type="button" class="button danger" disabled={busy || !canClear} onclick={() => void clear()}>{acting === 'clear' ? 'Clearing…' : 'Clear'}</button>
				</div>
			</form>
		{:else}
			{#if goal}
				<p class="text"><strong>Objective.</strong> <span data-testid="goal-objective">{goal.objective}</span></p>
				{#if goal.criteria}<p class="text" data-testid="goal-criteria"><strong>Criteria.</strong> {goal.criteria}</p>{/if}
			{/if}
			{#if proposal}
				<div class="proposal" data-testid="goal-proposal">
					<p class="text"><strong>Proposed by the agent.</strong> Nothing changes until the owner approves it.</p>
					<p class="text" data-testid="proposal-objective"><strong>Objective.</strong> {proposal.objective}</p>
					{#if proposal.criteria}<p class="text" data-testid="proposal-criteria"><strong>Criteria.</strong> {proposal.criteria}</p>{/if}
					{#if proposal.note}<p class="text" data-testid="proposal-note"><strong>Why.</strong> {proposal.note}</p>{/if}
					<small data-testid="proposal-readonly">The session's owner decides.</small>
				</div>
			{/if}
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

	.state,
	.text {
		margin: 0;
	}

	.text {
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		max-height: 10rem;
		overflow-y: auto;
	}

	.proposal {
		display: grid;
		gap: 0.3rem;
	}

	.state span {
		font-weight: 600;
	}

	.button {
		font: inherit;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
		border: var(--edge-control, 1px) solid var(--border);
		border-radius: 0.35rem;
	}

	.button.danger {
		border-color: var(--tone-red);
		color: var(--tone-red);
	}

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
