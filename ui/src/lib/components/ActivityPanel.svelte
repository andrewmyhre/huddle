<script lang="ts">
	import { onDestroy, onMount, tick } from 'svelte';
	import {
		ApiError,
		getMySettings,
		getSession,
		listSessionEvents,
		problemText,
		stopSession,
		answerPermission,
		alwaysAllowPermission,
		answerQuestion,
		type PermissionAnswer,
		type QuestionReply,
		type ActivitySession,
		type SessionDetail,
		type LabAgent,
		type LabEvent,
		type SessionMessage
	} from '$lib/api';
	import { createLivePoller } from '$lib/livePoller';
	import { STATE_LABELS, TONE_VAR, formatSince, rollUp, stateMarker, type RowState } from '$lib/activity';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { stopConflict } from '$lib/bulkActions';
	import {
		panelLimits,
		firstReadAfter,
		keepNewest,
		atEnd,
		sessionLive,
		eventsOfAgent,
		fullViewHref,
		sessionPageHref,
		onNewEntries,
		showsStop,
		sessionStopping,
		subAgentOf,
		maybeClipped,
		subAgentTask,
		type ActivitySelection
	} from '$lib/activityPanel';
	import { sessionStream, heldPermissions, heldQuestions } from '$lib/agentEvent';
	import AgentTree from './AgentTree.svelte';
	import SessionStream from './SessionStream.svelte';
	import MessageActions from './sessions/MessageActions.svelte';
	import { QueuedRequests } from './sessions/queuedRequests.svelte';
	import { shownMessages } from './sessions/sessionState';
	import type { StreamEntry } from '$lib/agentEvent';

	/**
	 * The Activity side panel (IMM-2155, mockup v5): the selected session or
	 * sub-agent, with a header (state, organization when there are several,
	 * project, who started it, time in state), the session's agent tree, where
	 * picking an agent switches the panel, and the stream, which scrolls on
	 * its own and follows new events only while it is at its end. A
	 * sub-agent's panel links back to its session. Stop shows for a live
	 * session the caller may stop, and Open full view links to its page.
	 *
	 * Given `hrefOf`, it is that full page instead (IMM-2187): a section with
	 * an h1 rather than an aside, no close button or Escape, the link back to
	 * the session an <a>, and the tree and stream side by side when wide.
	 *
	 * The page mounts one panel per session ({#key}), so the poll, the event
	 * cursor and the scroll start fresh when the session changes, and
	 * switching between a session's agents keeps the events already read.
	 * Unmounting (closing the panel, leaving the page) stops the poll and
	 * aborts the request in flight.
	 */
	let {
		row,
		agentID,
		multiOrg,
		now,
		meID,
		canStop,
		fullView = false,
		hrefOf,
		onselect,
		onclose,
		onanswered
	}: {
		/** The session's latest Activity row: the header's state and time in state come from it. */
		row: ActivitySession;
		/** The sub-agent shown, or none for the session itself. */
		agentID?: string;
		multiOrg: boolean;
		now: number;
		meID?: string;
		/** /me allows stopping this session (canStopSession). */
		canStop: boolean;
		/** Show Open full view (FULL_VIEW_READY). */
		fullView?: boolean;
		/** The full view page (IMM-2187): each selection's path. Unset for the side panel. */
		hrefOf?: (s: ActivitySelection) => string;
		onselect: (s: ActivitySelection) => void;
		onclose: () => void;
		/** An answer was sent or refused as stale: the page reads its listing again so the row's state follows. */
		onanswered?: () => void;
	} = $props();

	// The session is fixed for this panel's life (the page keys it on the id).
	// svelte-ignore state_referenced_locally
	const projectID = row.project.id;
	// svelte-ignore state_referenced_locally
	const sessionID = row.id;

	const page = $derived(hrefOf !== undefined);

	let detail = $state<SessionDetail | null>(null);
	let events = $state<LabEvent[]>([]);
	let afterSeq = 0;
	// Events before the ones held are not shown here (IMM-2823): the session page has them.
	let older = $state(false);
	let error: string | null = $state(null);
	let gone = $state(false);
	let stopping = $state(false);
	let stopError: string | null = $state(null);
	// A poll has read the detail and every event once: only then can the
	// panel say a sub-agent is not in this session.
	let read = $state(false);

	// The queued messages of this session (IMM-2784, which retired the /queue page): their rows of GET /api/v1/requests
	// carry the server's flags for the ellipsis menu under each queued line. Read after each poll that shows a queued
	// message, and again after an action.
	const queue = new QueuedRequests(undefined);
	let said = $state('');
	const hasQueued = (d: SessionDetail) => d.messages.some((m) => m.queued);

	function describe(e: unknown): string {
		if (e instanceof ApiError) {
			if (e.status === 401) return 'Sign in to read this session.';
			if (e.status === 403) return 'You do not have permission to read this session.';
			if (e.status === 404) return 'This session no longer exists.';
		}
		return 'Could not read this session. Retrying.';
	}

	const poller = createLivePoller(async ({ active, signal }) => {
		try {
			const d = await getSession(undefined, projectID, sessionID, { signal });
			if (!active()) return;
			detail = d;
			if (hasQueued(d)) void queue.reload(sessionID);
			else queue.clear();
			if (!read && afterSeq === 0) {
				afterSeq = firstReadAfter(d.session.last_seq);
				older = afterSeq > 0;
			}
			for (;;) {
				const page = await listSessionEvents(undefined, projectID, sessionID, afterSeq, panelLimits.page, {
					signal
				});
				if (!active()) return;
				// Only events after the cursor come back, so they are appended as they are.
				if (page.events.length > 0) {
					const all = [...events, ...page.events];
					const kept = keepNewest(all);
					if (kept !== all) older = true;
					events = kept;
				}
				const moved = page.next_after_seq > afterSeq;
				afterSeq = page.next_after_seq;
				if (!moved || page.events.length < panelLimits.page) break;
			}
			error = null;
			read = true;
			// Ended: every event is read, so there is nothing more to poll for
			// until the listing shows it live again (a resume).
			if (!sessionLive(d)) poller.stop();
		} catch (e) {
			// Replaced by a newer poll (aborted) or the panel has closed.
			if (!active()) return;
			error = describe(e);
			if (e instanceof ApiError && [401, 403, 404].includes(e.status)) {
				gone = e.status === 404;
				poller.stop();
				return;
			}
			// 5xx or the network: the poller waits longer each time.
			throw e;
		}
	});

	// The heading takes focus on open, so the next Tab is inside the panel
	// (a reader on a phone, where it covers the page, is not left behind it).
	let heading: HTMLElement | undefined = $state();
	// The saved Timestamps switch (IMM-2927), read once when the panel opens; a failed read leaves it hidden.
	let showTimes = $state(false);
	onMount(() => {
		poller.start();
		heading?.focus({ preventScroll: true });
		getMySettings()
			.then((s) => (showTimes = s.display.timestamps === true))
			.catch(() => {});
	});
	onDestroy(() => poller.stop());

	// A change can remove the focused control: the link back to the session
	// when switching to it, Stop or a tree button when the session ends. Focus
	// then goes to the heading rather than being dropped on the page. A
	// control that stays (the tree when switching agents) keeps it.
	let lastFocused: Element | null = null;
	function onfocusin(e: FocusEvent) {
		lastFocused = e.target as Element;
	}
	$effect(() => {
		void [agentID, detail, row, read];
		tick().then(() => {
			const f = document.activeElement;
			if (lastFocused && !lastFocused.isConnected && (!f || f === document.body)) {
				heading?.focus({ preventScroll: true });
			}
		});
	});

	// A session the listing shows running again (resumed by a message) is read
	// again. Idle is not enough: an ended session is stored idle too.
	$effect(() => {
		const live = row.status === 'running' || row.status === 'queued';
		if (live && !gone && !error && detail && !sessionLive(detail) && !poller.running()) poller.start();
	});

	const sub = $derived(subAgentOf(row, agentID));
	const roots: LabAgent[] = $derived(detail?.view?.roots ?? []);
	const rootIDs = $derived(new Set(roots.map((a) => a.id)));

	/** The sub-agent as the live view has it, for its name once the listing has dropped it. */
	function inView(id: string, agents: LabAgent[]): LabAgent | undefined {
		for (const a of agents) {
			if (a.id === id) return a;
			const hit = inView(id, a.children ?? []);
			if (hit) return hit;
		}
		return undefined;
	}

	// Every sub-agent's name and model as last seen. Both sources are live
	// only (the listing's sub_agents and the detail's view), so once the
	// session ends the panel keeps the last name rather than dropping to the
	// raw id.
	let known: Record<string, { name: string; model: string }> = $state({});
	$effect(() => {
		if (!agentID) return;
		const a = sub ?? inView(agentID, roots);
		if (!a) return;
		const k = known[agentID];
		// One source can lack what the other had (the view may carry no model).
		const next = { name: a.name || k?.name || '', model: a.model || k?.model || '' };
		if (k && k.name === next.name && k.model === next.model) return;
		known = { ...known, [agentID]: next };
	});
	const agentInfo = $derived.by(() => {
		if (!agentID) return undefined;
		const a = sub ?? inView(agentID, roots);
		const k = known[agentID];
		if (!a) return k;
		return { name: a.name || k?.name || '', model: a.model || k?.model || '' };
	});

	/**
	 * A sub-agent this session has never had (a mistyped or stale link): not
	 * in the listing, not in the live view, never seen, and no event of its
	 * own once everything has been read.
	 */
	// With older events not held, an agent missing from them may simply be older: not said to be missing.
	const noSuchAgent = $derived(!!agentID && read && !older && !agentInfo && eventsOfAgent(events, agentID).length === 0);

	const title = $derived(
		agentID
			? noSuchAgent
				? 'No such sub-agent'
				: agentInfo?.name || agentID
			: row.title || 'Untitled'
	);
	const shownState: RowState | undefined = $derived(
		agentID ? sub?.state : detail?.view?.stopping && rollUp(row).state !== 'lost' ? 'stopping' : rollUp(row).state
	);
	const model = $derived(agentID ? agentInfo?.model || '' : row.model);
	const who = $derived.by(() => {
		if (!agentID) return userDirectory.label(row.created_by, meID);
		const parent = sub ? row.sub_agents.find((a) => a.id === sub.parent_id) : undefined;
		return parent ? parent.name || parent.id : 'the root agent';
	});
	const since = $derived(agentID ? (sub ? formatSince(sub.state_since, now) : '') : formatSince(row.state_since, now));
	// The who tooltip: the email where the API gave one, and the id (IMM-2202).
	const whoTitle = $derived.by(() => {
		const more = agentID ? undefined : userDirectory.title(row.created_by);
		return `Started by ${who}${more ? ` (${more})` : ''}`;
	});
	$effect(() => userDirectory.want([row.created_by]));

	// The task the shown sub-agent was given (IMM-2207), from the events read.
	// Clipped to three lines; Show all (only when it may be clipped) reads the
	// whole of it, and another agent starts clipped again.
	const taskInfo = $derived(subAgentTask(events, agentID));
	const task = $derived(taskInfo.text);
	let taskOpen = $state(false);
	let taskEl: HTMLElement | undefined = $state();
	// Whether the clamped text is really cut: its content is taller than its
	// box. A test DOM lays nothing out (both heights 0), so the text's length
	// stands in there.
	let taskCut = $state(false);
	function measureTask() {
		if (!taskEl || taskOpen) return;
		const { scrollHeight: h, clientHeight: c } = taskEl;
		taskCut = h === 0 && c === 0 ? maybeClipped(task) : h > c;
	}
	// Open, the text is not clamped, so it says nothing about being cut: the
	// last closed measurement stands (and keeps Show less). After each render
	// of the task, and when its width changes.
	$effect(() => {
		void task;
		void taskOpen;
		void taskEl;
		measureTask();
	});
	$effect(() => {
		if (!taskEl) return;
		const ro = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(() => measureTask());
		ro?.observe(taskEl);
		window.addEventListener('resize', measureTask);
		return () => {
			ro?.disconnect();
			window.removeEventListener('resize', measureTask);
		};
	});
	let taskFor: string | undefined;
	$effect(() => {
		if (agentID !== taskFor) {
			taskFor = agentID;
			taskOpen = false;
		}
	});

	const live = $derived(sessionLive(detail));
	const entries = $derived(
		agentID
			? sessionStream([], eventsOfAgent(events, agentID), live)
			: sessionStream(shownMessages(detail?.messages ?? [], events, older), events, live)
	);

	function pick(id: string) {
		onselect(rootIDs.has(id) ? { sessionID } : { sessionID, agentID: id });
	}

	// The stream follows its end only while the reader is at it.
	let scroller: HTMLElement | undefined = $state();
	let following = true;
	let shown = 0;
	let shownFor: string | undefined = undefined;
	let pill = $state(false);

	function onscroll() {
		if (!scroller) return;
		following = atEnd(scroller);
		if (following) pill = false;
	}

	$effect(() => {
		const n = entries.length;
		const key = agentID;
		if (key !== shownFor) {
			// Another agent of the session: start at its end.
			shownFor = key;
			following = true;
			shown = 0;
			pill = false;
		}
		const what = onNewEntries(following, shown, n);
		shown = n;
		if (what === 'follow') tick().then(() => scroller && (scroller.scrollTop = scroller.scrollHeight));
		else if (what === 'pill') pill = true;
	});

	function jump() {
		if (!scroller) return;
		scroller.scrollTop = scroller.scrollHeight;
		following = true;
		pill = false;
	}

	// The prompts and questions the live view holds: only these are
	// answerable, so one answered elsewhere drops out on the next poll and its
	// controls go with it. The same components and routes as the session
	// page; a caller without the role gets that page's 403 note.
	// IMM-2847: answering needs PermissionPrompts: Answer, which the roles that may stop a session hold (Contributor and
	// above), so a reader is shown the prompts as history, with no buttons, rather than controls that answer 403.
	const heldPrompts = $derived(canStop ? heldPermissions(detail?.view) : new Map());
	const heldAsks = $derived(canStop ? heldQuestions(detail?.view) : new Map());

	/** A refused answer for a request that is gone (404, 409) is read again, so the stale prompt closes. */
	function afterAnswer(e?: unknown) {
		if (e !== undefined && !(e instanceof ApiError && (e.status === 404 || e.status === 409))) return;
		if (poller.running()) poller.now();
		else poller.start();
		onanswered?.();
	}

	async function answerPrompt(requestID: string, a: PermissionAnswer) {
		try {
			await answerPermission(undefined, projectID, sessionID, requestID, a);
		} catch (e) {
			afterAnswer(e);
			throw e;
		}
		afterAnswer();
	}

	async function alwaysAllowPrompt(requestID: string, suggestionID: string) {
		try {
			await alwaysAllowPermission(undefined, projectID, sessionID, requestID, suggestionID);
		} catch (e) {
			afterAnswer(e);
			throw e;
		}
		afterAnswer();
	}

	async function answerAsk(requestID: string, replies: QuestionReply[]) {
		try {
			await answerQuestion(undefined, projectID, sessionID, requestID, replies);
		} catch (e) {
			afterAnswer(e);
			throw e;
		}
		afterAnswer();
	}

	/** After a queue action: the session and its requests are read again, so the line follows what the server did. */
	async function queueChanged() {
		if (poller.running()) poller.now();
		else poller.start();
		await queue.reload(sessionID);
		onanswered?.();
	}

	async function stop() {
		if (stopping) return;
		stopping = true;
		stopError = null;
		try {
			detail = await stopSession(undefined, projectID, sessionID);
			// Read the last events now; the poll then stops on its own.
			if (poller.running()) poller.now();
			else poller.start();
		} catch (e) {
			const conflict = e instanceof ApiError && e.status === 409 ? stopConflict(e) : null;
			stopError = conflict
				? conflict.ended
					? 'This session had already ended.'
					: conflict.text
				: e instanceof ApiError && e.status === 403
						? 'You do not have permission to stop this session.'
						: (e instanceof ApiError && problemText(e.problem)) || 'Could not stop the session. Please try again.';
		} finally {
			stopping = false;
		}
	}

	/**
	 * Escape closes the panel, unless something else has used it or focus is
	 * in a form control (a filter's select, where Escape belongs to it).
	 */
	function onkeydown(e: KeyboardEvent) {
		if (page || e.key !== 'Escape' || e.defaultPrevented) return;
		const t = e.target as Element | null;
		if (t && typeof t.closest === 'function' && t.closest('select, input, textarea, [contenteditable="true"]')) return;
		onclose();
	}
</script>

<svelte:window {onkeydown} />

{#snippet queuedActions(x: StreamEntry)}
	{@const item = x.source === 'message' && x.turn === 'queued' ? queue.of(sessionID, (x.json as SessionMessage).n) : undefined}
	{#if item}
		<MessageActions
			{item}
			menu
			changed={queueChanged}
			announce={(t) => (said = t)}
			focusFallback={() => heading?.focus({ preventScroll: true })}
		/>
	{/if}
{/snippet}

<svelte:element
	this={page ? 'section' : 'aside'}
	class="panel"
	class:page
	aria-label={page ? (agentID ? 'Sub-agent' : 'Session') : agentID ? 'Selected sub-agent' : 'Selected session'}
	data-state={shownState}
	style:--tone={shownState ? TONE_VAR[shownState] : undefined}
	data-session-id={sessionID}
	data-agent-id={agentID}
	{onfocusin}
>
	<header>
		{#if agentID}
			<p class="crumb">
				Sub-agent of {#if hrefOf}<a class="link back" href={hrefOf({ sessionID })}>{row.title || 'Untitled'}</a
					>{:else}<button type="button" class="link back" onclick={() => onselect({ sessionID })}
						>{row.title || 'Untitled'}</button
					>{/if}
			</p>
		{/if}
		<div class="head">
			<svelte:element this={page ? 'h1' : 'h2'} class="title" {title} tabindex="-1" bind:this={heading}
				>{title}</svelte:element
			>
			{#if shownState}<span class="pill" data-state={shownState} style:--tone={TONE_VAR[shownState]} data-marker={stateMarker(shownState)}
					>{STATE_LABELS[shownState]}</span
				>{/if}
			{#if !page}
				<button type="button" class="icon-btn" aria-label="Close panel" onclick={onclose}>&times;</button>
			{/if}
		</div>
		<p class="meta">
			<span class="where"
				>{multiOrg ? `${row.organization.name} / ${row.project.name}` : row.project.name}</span
			>{#if model}<span>{model}</span>{/if}<span class="who" title={whoTitle}>started by {who}</span
			>{#if since}<span>{since} in this state</span>{/if}
		</p>
		{#if task}
			<div class="task" role="group" aria-labelledby="task-label-{sessionID}" data-testid="panel-task">
				<p class="task-label" id="task-label-{sessionID}">
					Task from {who}{taskInfo.source === 'description' ? ' (summary)' : ''}
				</p>
				<p class="task-text" id="task-text-{sessionID}" class:open={taskOpen} bind:this={taskEl}>{task}</p>
				{#if taskCut}<button
						type="button"
						class="link"
						aria-expanded={taskOpen}
						aria-controls="task-text-{sessionID}"
						onclick={() => (taskOpen = !taskOpen)}>{taskOpen ? 'Show less' : 'Show all'}</button
					>{/if}
			</div>
		{/if}
		{#if shownState === 'lost'}
			<!-- Not a live region: its text is static, and the pill already says it. -->
			<p class="lost">The harness has stopped responding: nothing has arrived from it for longer than its heartbeat timeout.</p>
		{/if}
	</header>

	<div class="body">
		<div class="tree" role="group" aria-label="Agents">
		{#if roots.length > 0}
			<AgentTree {roots} selected={agentID ?? roots[0]?.id ?? null} onselect={pick} />
		{:else if detail === null && !error}
			<p class="dim">Loading...</p>
		{:else if live}
			<p class="dim">Waiting for the harness...</p>
		{:else}
			<p class="dim">No live view: this session has ended.</p>
		{/if}
	</div>

	<div class="stream-wrap">
		<div class="scroller" bind:this={scroller} {onscroll} data-testid="panel-stream">
			{#if error}<p class="error" role="status">{error}</p>{/if}
			{#if detail === null && !error}
				<p class="dim">Loading...</p>
			{:else if noSuchAgent}
				<p class="missing" role="status">
					No such sub-agent in this session.
					{#if hrefOf}<a class="link" href={hrefOf({ sessionID })}>Go to the session</a>{:else}<button
							type="button"
							class="link"
							onclick={() => onselect({ sessionID })}>Go to the session</button
						>{/if}
				</p>
			{:else}
				{#if older}<p class="dim older" data-testid="panel-older">
						Earlier events are on the session page. <a class="link" href={sessionPageHref(row)}>Open session</a>
					</p>{/if}
				<SessionStream
					{entries}
					{meID}
					times={showTimes}
					pending={heldPrompts}
					answer={answerPrompt}
					alwaysAllow={alwaysAllowPrompt}
					pendingQuestions={heldAsks}
					answerQuestion={answerAsk}
					lineActions={agentID ? undefined : queuedActions}
				/>
			{/if}
		</div>
		{#if pill}
			<button type="button" class="jump" onclick={jump}>New events &darr;</button>
		{/if}
	</div>
	</div>

	<p class="visually-hidden" aria-live="polite" data-testid="queue-said">{said}</p>

	<footer>
		{#if stopError}<p class="error" role="alert">{stopError}</p>{/if}
		<span class="actions">
			{#if showsStop({ agentID, detail, canStop })}
				<button type="button" class="btn danger" onclick={stop} disabled={stopping || sessionStopping(row, detail)}
					>{stopping || sessionStopping(row, detail) ? 'Stopping...' : 'Stop'}</button
				>
			{/if}
			{#if fullView && !page}
				<a class="btn" href={sessionPageHref(row)}>Open session</a>
				<a class="btn" href={fullViewHref(row, multiOrg, agentID)}>Open full view &#8599;</a>
			{/if}
		</span>
	</footer>
</svelte:element>

<style>
	.panel {
		height: 100%;
		min-height: 0;
		min-width: 0;
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-l);
		background: var(--page);
		display: flex;
		flex-direction: column;
		overflow: hidden;
		container: panel / inline-size;
	}

	header {
		flex: none;
		padding: var(--space-m);
		border-bottom: 1px solid var(--divider);
		display: grid;
		gap: 0.25rem;
		min-width: 0;
	}

	.crumb {
		margin: 0;
		font-size: var(--text-s);
		color: var(--ink-dim);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
	}

	.task {
		display: grid;
		gap: 0.125rem;
		justify-items: start;
		margin-top: 0.25rem;
		font-size: var(--text-s);
	}

	.task-label {
		margin: 0;
		color: var(--ink-dim);
	}

	.task-text {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
		display: -webkit-box;
		-webkit-box-orient: vertical;
		-webkit-line-clamp: 3;
		line-clamp: 3;
		overflow: hidden;
	}

	.task-text.open {
		display: block;
		max-height: 12rem;
		overflow-y: auto;
	}

	.link {
		font: inherit;
		padding: 0;
		border: 0;
		background: none;
		color: var(--tone-blue);
		text-decoration: underline;
		cursor: pointer;
	}

	.head {
		display: flex;
		align-items: center;
		gap: var(--space-s);
		min-width: 0;
	}

	.title:focus:not(:focus-visible) {
		outline: none;
	}

	.title {
		margin: 0;
		font-size: 1.05rem;
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.pill {
		flex: none;
		font-size: var(--text-xs);
		font-weight: var(--font-semibold);
		color: var(--tone);
		border: 1px solid var(--tone);
		border-radius: 999px;
		padding: 0.05rem 0.5rem;
		white-space: nowrap;
	}

	/* Not responding's diamond in the pill, as on its row (IMM-2157). */
	.pill[data-marker='diamond'],
	.pill[data-marker='square'] {
		display: inline-flex;
		align-items: center;
		gap: 0.35rem;
	}

	.pill[data-marker='square']::before {
		content: '';
		flex: none;
		width: 0.5rem;
		height: 0.5rem;
		border-radius: 1px;
		background: var(--tone);
	}

	.pill[data-marker='diamond']::before {
		content: '';
		flex: none;
		width: 0.45rem;
		height: 0.45rem;
		border-radius: 1px;
		transform: rotate(45deg);
		background: var(--tone);
	}

	/* A narrow panel (340px beside the list at 1024): the state pill goes
	   under the title, so the title keeps the row's width. */
	@container panel (max-width: 26rem) {
		.head {
			flex-wrap: wrap;
			row-gap: 0.25rem;
		}

		.title {
			flex: 1 0 calc(100% - 2.5rem);
		}

		.pill {
			order: 3;
		}
	}

	.icon-btn {
		flex: none;
		border: var(--edge-control) solid var(--border);
		background: none;
		color: inherit;
		border-radius: var(--radius-xs);
		width: 2rem;
		height: 2rem;
		cursor: pointer;
		font: inherit;
		font-size: 1.1rem;
		line-height: 1;
	}

	.meta {
		margin: 0;
		font-size: var(--text-s);
		color: var(--ink-dim);
		display: flex;
		flex-wrap: wrap;
		gap: 0 var(--space-s);
		min-width: 0;
	}

	/* Each part keeps to one line, clipped, so a long project name or a
	   foreign subject cannot widen the panel. */
	.meta > span {
		min-width: 0;
		max-width: 100%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	/* The separator ends a part rather than starting the next, so a part
	   that wraps to a new line does not open with it. */
	.meta > span:not(:last-child)::after {
		content: '\00a0\00b7';
	}

	/* The tree over the stream; side by side on a wide full view (below). */
	.body {
		flex: 1;
		min-height: 0;
		display: flex;
		flex-direction: column;
	}

	.tree {
		flex: none;
		max-height: 30%;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: var(--space-s) var(--space-m);
		border-bottom: 1px solid var(--divider);
	}

	.stream-wrap {
		position: relative;
		flex: 1;
		min-height: 0;
		display: flex;
	}

	.scroller {
		flex: 1;
		min-width: 0;
		min-height: 0;
		overflow-y: auto;
		overscroll-behavior: contain;
		padding: var(--space-s) var(--space-m);
	}

	.jump {
		position: absolute;
		left: 50%;
		bottom: var(--space-s);
		transform: translateX(-50%);
		border: 1px solid var(--tone-blue);
		color: var(--tone-blue);
		background: var(--page);
		border-radius: 999px;
		padding: 0.2rem 0.8rem;
		font: inherit;
		font-size: var(--text-xs);
		cursor: pointer;
		box-shadow: 0 2px 8px var(--shadow);
		white-space: nowrap;
	}

	footer {
		flex: none;
		padding: var(--space-s) var(--space-m);
		border-top: 1px solid var(--divider);
		font-size: var(--text-s);
		display: flex;
		flex-wrap: wrap;
		justify-content: flex-end;
		align-items: center;
		gap: var(--space-s);
	}

	footer:not(:has(.btn, .error)) {
		display: none;
	}

	footer .error {
		flex: 1 1 100%;
		margin: 0;
	}

	.actions {
		display: flex;
		gap: var(--space-s);
	}

	.btn {
		border: var(--edge-control) solid var(--border);
		background: none;
		color: inherit;
		border-radius: var(--radius-xs);
		padding: 0.25rem 0.7rem;
		min-height: 2rem;
		cursor: pointer;
		font: inherit;
		text-decoration: none;
		display: inline-flex;
		align-items: center;
	}

	.btn.danger {
		color: var(--tone-red);
		border-color: var(--tone-red);
	}

	.missing {
		margin: 0;
		font-size: var(--text-s);
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s);
		margin: 0;
	}

	.error {
		color: var(--tone-red);
		font-size: var(--text-s);
		margin: 0 0 var(--space-s);
	}

	/* Not responding, under the meta line, so it stays in view while the
	   stream scrolls (mockup v5 shows it as a stream entry). */
	.lost {
		color: var(--tone);
		font-size: var(--text-s);
		margin: var(--space-xs) 0 0;
		padding: var(--space-xs) var(--space-s);
		border: 1px solid var(--tone);
		border-radius: var(--radius-m);
	}

	/* Phone (mockup v5's 760px): the panel opens full screen over the page. */
	@media (max-width: 760px) {
		.panel:not(.page) {
			position: fixed;
			inset: 0;
			height: auto;
			z-index: 20;
			border: 0;
			border-radius: 0;
		}
	}

	/* The full view (IMM-2187) fills the height its page gives it. With room
	   for both, the tree is a column beside the stream, so the stream gets
	   the full height. */
	.page .title {
		font-size: 1.25rem;
	}

	@container panel (min-width: 48rem) {
		.page .body {
			flex-direction: row;
		}

		.page .tree {
			width: clamp(16rem, 28%, 24rem);
			max-height: none;
			border-bottom: 0;
			border-right: 1px solid var(--divider);
		}

		.page .stream-wrap {
			min-width: 0;
		}
	}
</style>
