<script lang="ts">
	import { untrack } from 'svelte';
	import { ApiError, problemText, type ApiClient, type LabEvent } from '$lib/api';
	import {
		clearSessionGoal,
		CRITERIA_MAX,
		getSessionGoal,
		goalBody,
		goalProblems,
		OBJECTIVE_MAX,
		setSessionGoal,
		type SessionGoal
	} from '$lib/api/goal';
	import type { AgentEventJSON } from '$lib/agentEvent';

	/**
	 * A session's goal (IMM-3059), compact above the stream: the objective, a status badge, the criteria on demand and
	 * the agent's evidence (met) or reason (blocked). Set, Edit and Clear are for the person who started the session or a
	 * Project Manager. `canManage` is what the participants read already says (absent until it is read, when the controls
	 * show and the server's answer decides); a 403 on a change hides them for good and leaves the goal read-only. A
	 * `goal_changed` notice on the session stream (found in `events`) makes it read the goal again.
	 */
	let {
		client,
		projectID,
		sessionID,
		events = [],
		canManage,
		api = { get: getSessionGoal, set: setSessionGoal, clear: clearSessionGoal }
	}: {
		client?: ApiClient;
		projectID: string;
		sessionID: string;
		/** The session's events held so far: the newest `goal_changed` notice among them triggers a read. */
		events?: readonly LabEvent[];
		/** The viewer may change the goal (ParticipantYou.can_manage); left out until known. */
		canManage?: boolean;
		/** The calls, so a test can stand in for the server. */
		api?: { get: typeof getSessionGoal; set: typeof setSessionGoal; clear: typeof clearSessionGoal };
	} = $props();

	let goal = $state<SessionGoal | null>(null);
	let refused = $state(false);
	let editing = $state(false);
	let confirming = $state(false);
	let showMore = $state(false);
	let busy = $state(false);
	let error = $state('');
	let objective = $state('');
	let criteria = $state('');
	let seq = 0;

	const mayChange = $derived(canManage !== false && !refused);
	const problems = $derived(goalProblems(objective, criteria));
	const invalid = $derived(Object.keys(problems).length > 0);
	// The newest goal_changed notice: reading again whenever it moves, and once on mount.
	const marker = $derived.by(() => {
		for (let i = events.length - 1; i >= 0; i--) {
			const e = events[i];
			if (e.kind === 'notice' && (e.event as AgentEventJSON | undefined)?.notice?.code === 'goal_changed') return e.seq;
		}
		return 0;
	});

	async function load(pid: string, sid: string) {
		const n = ++seq;
		try {
			const got = await api.get(client, pid, sid);
			if (n === seq) goal = got;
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
		refused = false;
		editing = false;
		confirming = false;
		showMore = false;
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

	const LABELS = { active: 'Active', met: 'Met', blocked: 'Blocked', cleared: 'Cleared' } as const;
	const outcome = $derived(goal?.status === 'met' ? goal.evidence : goal?.status === 'blocked' ? goal.reason : '');
	const details = $derived((goal?.criteria ?? '') !== '' || outcome !== '');
</script>

{#if goal || editing || mayChange}
	<section class="goal" aria-label="Session goal" data-testid="goal-panel" data-status={goal?.status ?? 'none'}>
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
		{:else if mayChange}
			<button type="button" class="link" onclick={startEdit}>Set goal</button>
		{/if}
	</section>
{/if}

<style>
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
