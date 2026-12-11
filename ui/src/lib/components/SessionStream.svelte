<script lang="ts">
	import CopyButton from './CopyButton.svelte';
	import MessageExtras from './MessageExtras.svelte';
	import ProjectAttachment from './ProjectAttachment.svelte';
	import { messageAttachments } from '$lib/attachmentFiles';
	import AttachmentChip from './AttachmentChip.svelte';
	import ImageLightbox from './ImageLightbox.svelte';
	import { messageExtrasOf } from '$lib/messageExtras';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { onDestroy, tick, untrack, type Snippet } from 'svelte';
	import { SvelteSet } from 'svelte/reactivity';
	import {
		permissionRequestOf,
		permissionResolutions,
		questionAskedOf,
		questionResolutions,
		type AgentEventJSON,
		type FoldedCall,
		type StreamEntry
	} from '$lib/agentEvent';
	import type { SessionMessage, LabEvent, LabPermissionRequest, LabQuestionRequest, PermissionAnswer, QuestionReply } from '$lib/api';
	import { renderMarkdown } from '$lib/markdown';
	import { createExternalImageLoader } from '$lib/externalImage';
	import RunStatus from './RunStatus.svelte';
	import { TOOL_SUMMARY_KIND, toolRunRunning, toolRunText } from '$lib/displayFilter';
	import { keepUnchanged } from '$lib/keepUnchanged';
	import { groupRuns, keepSegments, runText, type StreamSegment } from '$lib/streamRuns';
	import { markMentions } from '$lib/mentions';
	import { typed } from '$lib/typewriter';
	import PermissionPrompt from './PermissionPrompt.svelte';
	import QuestionCarousel from './QuestionCarousel.svelte';
	import SubAgentCard from './sessions/SubAgentCard.svelte';
	import WorkflowNotice from './sessions/WorkflowNotice.svelte';
	import { workflowNoticeOf } from '$lib/workflowNotice';
	import { SUBAGENT_PREFIX, subAgentResult } from '$lib/subagentMessage';

	/**
	 * A session as one chronological stream (IMM-2111): one line per
	 * message or event, colour-coded by type. The arrow opens an entry's full
	 * JSON. Open entries are keyed by message n or event seq, so they stay open
	 * as polling appends to the stream.
	 */
	let {
		entries,
		pending = new Map(),
		stale = new Map(),
		answer,
		alwaysAllow,
		pendingQuestions = new Map(),
		answerQuestion,
		meID,
		entryActions,
		lineActions,
		projectFiles,
		childOfCall,
		onopenchild,
		typing = null,
		typingDone,
		times = false,
		readonly = false,
		answerHref
	}: {
		entries: StreamEntry[];
		/** The key of the reply that types itself out (IMM-2863); its prose is shown whole again when this changes. */
		typing?: string | null;
		/** Its typing ended (finished or cut short): the page clears `typing` so the row never types again. */
		typingDone?: (key: string) => void;
		/** Whether each row shows its time (the Timestamps switch, IMM-2927). Off by default. */
		times?: boolean;
		/** The live view's held requests by request id (IMM-2011): only these can be answered. */
		pending?: Map<string, LabPermissionRequest>;
		/** Permission requests nobody holds any more, by request id, with why (IMM-2588): shown as one line, never answerable. */
		stale?: ReadonlyMap<string, string>;
		/** Answers a permission prompt; without it prompts are shown but not answerable. */
		answer?: (requestID: string, a: PermissionAnswer) => Promise<unknown>;
		/** Allow a prompt and store a project rule for it (IMM-2417); absent hides Always allow. */
		alwaysAllow?: (requestID: string, suggestionID: string) => Promise<void>;
		/** The live view's held questions by request id (IMM-2015): only these can be answered. */
		pendingQuestions?: Map<string, LabQuestionRequest>;
		/** Answers an agent's questions; without it they are shown but not answerable. */
		answerQuestion?: (requestID: string, replies: QuestionReply[]) => Promise<void>;
		/** The signed-in user's id, so their own answers read "you" (IMM-2202). */
		meID?: string;
		/** Extra controls under an entry (IMM-2404: the queue actions of a queued message). */
		entryActions?: Snippet<[StreamEntry]>;
		/** Extra controls ON an entry's line, after its badges (IMM-2784: the ellipsis menu of a queued message in Activity). */
		lineActions?: Snippet<[StreamEntry]>;
		/**
		 * The project whose files the attachments are in (IMM-2434): given, a message's
		 * project-file attachments are listed under it with their menu. `sessionID` is the open session, whose Files tab the menu's links open (IMM-2554)
		 * and which an external image's Load image button names to the image proxy (IMM-2933).
		 */
		projectFiles?: { projectID: string; organization?: string; slug: string; sessionID?: string };
		/** The sub-agent a tool call dispatched (IMM-2899): its id, or undefined when the call dispatched none. */
		childOfCall?: (toolCallID: string) => string | undefined;
		/** Opens that sub-agent's tab; with childOfCall, a dispatch_agent call gets an Open button. */
		onopenchild?: (id: string) => void;
		/**
		 * IMM-3214: a stream that changes nothing (the workflow editor's agent stream): an attachment's menu has only Open
		 * and Open folder, and a held prompt or question shows no controls, only "answer in Sessions" (`answerHref`).
		 */
		readonly?: boolean;
		/** The session's page, where a read-only stream's held prompts and questions are answered. */
		answerHref?: string;
	} = $props();

	/** The stored event of an entry, for an event. */
	function eventOf(x: StreamEntry): LabEvent | undefined {
		return x.source === 'event' ? (x.json as LabEvent) : undefined;
	}

	// Rows equal to the ones shown keep their object, so an arrival re-renders only new and changed rows (IMM-2823).
	const shownRows = new Map<string, StreamEntry>();
	const rows = $derived(keepUnchanged(shownRows, entries));

	/** The entries as they were before folding: a folded row stands for its parts, which an open fold shows (IMM-2588). */
	let flat = $derived(entries.flatMap((x) => (x.fold ? x.fold.parts : [x])));
	let resolutions = $derived(permissionResolutions(flat.flatMap((x) => eventOf(x) ?? [])));
	let answered = $derived(questionResolutions(entries.flatMap((x) => eventOf(x) ?? [])));

	/**
	 * Questions the live view holds that have no card in the loaded entries (IMM-2585: asked before the stretch the
	 * session opened on, or hidden by a filter). The waiting bar's Answer brings the card into view, so it
	 * must exist: it is drawn from the live request. A permission prompt needs none, the bar answers it itself.
	 */
	let orphanQuestions = $derived.by(() => {
		const shown = new Set(entries.flatMap((x) => (x.source === 'event' && !x.fold ? [questionAskedOf(x.json as LabEvent)?.request_id] : [])));
		return [...pendingQuestions.values()].filter((q) => !q.answered && !shown.has(q.request_id));
	});

	/** Runs of tool calls folded into one line (IMM-3105), and which of them are open. */
	const shownSegments = new Map<string, StreamSegment>();
	const segments = $derived(keepSegments(shownSegments, groupRuns(rows)));
	const openRuns = new SvelteSet<string>();

	const open = new SvelteSet<string>();

	function toggle(key: string) {
		if (open.has(key)) open.delete(key);
		else open.add(key);
	}

	/** Entries whose body is open: a tool's input and result. Keyed like `open`. */
	const bodies = new SvelteSet<string>();

	/** A tool call's output shows this many lines before "Show more" (IMM-2681). */
	const OUTPUT_LINES = 20;
	const moreOutput = new SvelteSet<string>();
	const inputs = new SvelteSet<string>();

	/**
	 * A run starts open when it first appears if anything that joined it was open: a lone row someone was
	 * reading (its key is in `open` or `bodies`) must not vanish into a closed run when the next event arrives.
	 * After that the person's own toggle rules, so a run that is open stays open as it grows. If focus was in
	 * one of those rows, which the run replaces, it moves to the run line.
	 */
	const seenRuns = new Map<string, Set<string>>();
	$effect.pre(() => {
		const segs = segments;
		untrack(() => {
			const active = typeof document === 'undefined' ? null : document.activeElement;
			let focusRun = '';
			const live = new Set<string>();
			for (const seg of segs) {
				if (seg.type !== 'run') continue;
				live.add(seg.key);
				// Members the run gained since the last pass (all of them the first time): a call that was waiting for a person joins a run it follows once it resolves.
				const before = seenRuns.get(seg.key);
				seenRuns.set(seg.key, new Set(seg.items.map((x) => x.key)));
				const added = seg.items.filter((x) => !before?.has(x.key));
				if (added.some((x) => open.has(x.key) || bodies.has(x.key) || inputs.has(x.key) || moreOutput.has(x.key))) openRuns.add(seg.key);
				if (active && active !== document.body && added.some((x) => document.querySelector(`li[data-key="${CSS.escape(x.key)}"]`)?.contains(active))) {
					openRuns.add(seg.key);
					focusRun = seg.key;
				}
			}
			for (const k of [...seenRuns.keys()]) if (!live.has(k)) seenRuns.delete(k);
			if (focusRun)
				void tick().then(() => document.querySelector<HTMLElement>(`li[data-testid="stream-run"][data-key="${CSS.escape(focusRun)}"] button.runline`)?.focus());
		});
	});
	function toggleSet(set: SvelteSet<string>, key: string) {
		if (set.has(key)) set.delete(key);
		else set.add(key);
	}

	/** The small note on a settled call: who allowed it when a person did, "denied" when it was; none for Auto mode or a rule (IMM-2681). */
	function decisionNote(f: FoldedCall): string {
		if (f.state === 'pending') return '';
		if (f.answeredBy === 'person' && f.decision === 'allowed') return f.answerer ? `allowed by ${userDirectory.label(f.answerer, meID)}` : 'allowed';
		if (f.answeredBy === 'person' || f.decision === 'timed out') return f.decision || 'denied';
		return f.state === 'denied' ? f.decision || 'denied' : '';
	}

	function autoWhy(f: FoldedCall): string {
		return f.answeredBy === 'rule' ? 'Allowed by a project rule.' : f.answeredBy === 'auto_edits' ? 'Allowed by Auto-accept edits.' : 'Allowed by Auto mode.';
	}

	function stateWord(f: FoldedCall): string {
		return f.state === 'done' ? 'finished' : f.state === 'pending' ? 'waiting for you' : f.state;
	}

	function toggleBody(key: string) {
		if (bodies.has(key)) bodies.delete(key);
		else bodies.add(key);
	}

	/** The tool_finished of each tool call in the stream, by call id, to show beside its start. */
	let finishes = $derived(
		new Map(flat.flatMap((x) => (x.result && x.toolCallID ? [[x.toolCallID, x] as const] : [])))
	);

	/** The subject that sent a user message (IMM-2568); empty for anything else. */
	function senderOf(x: StreamEntry): string {
		const by = x.type === 'user' && x.source === 'message' ? ((x.json as SessionMessage).created_by ?? '') : '';
		// A finished sub-agent's result is no person's message (IMM-3098): it has no sender to look up or show.
		return by.startsWith(SUBAGENT_PREFIX) ? '' : by;
	}

	/** A finished background sub-agent's result message (IMM-3098), rendered as its own card. */
	function subAgentOf(x: StreamEntry) {
		return x.type === 'user' && x.source === 'message' ? subAgentResult((x.json as SessionMessage).created_by, x.text) : undefined;
	}

	// Every user message names its sender, solo sessions included (IMM-1995): the label is never gated on a second person.
	// Who sent each user message: ask the directory for the subjects not resolved yet (it asks once per subject).
	$effect(() => userDirectory.want(entries.map(senderOf)));
	$effect(() => userDirectory.want(entries.map(clearedByOf)));

	/** The people a user message mentioned (IMM-2608): ids; none for any other entry. */
	function mentionsOf(x: StreamEntry): string[] {
		return x.type === 'user' && x.source === 'message' ? ((x.json as SessionMessage).mentions ?? []) : [];
	}
	$effect(() => userDirectory.want(entries.flatMap(mentionsOf)));
	// Who allowed a settled tool call, for the row's "allowed by <name>" note (IMM-2681).
	$effect(() => userDirectory.want(entries.flatMap((x) => [x, ...(x.members ?? [])]).flatMap((x) => (x.fold?.answerer ? [x.fold.answerer] : []))));

	// An image of a message opens full size on a tap (IMM-2932): the original, over the thread.
	let zoom = $state<{ src: string; alt: string } | undefined>();
	function zoomFrom(t: EventTarget | null): boolean {
		if (!(t instanceof HTMLImageElement)) return false;
		const full = t.getAttribute('data-full') ?? t.getAttribute('src') ?? '';
		// Only what the renderer vetted opens: a project file's original or an inline image, never an address read from text.
		if (full === '' || !(t.hasAttribute('data-full') || full.startsWith('data:image/'))) return false;
		zoom = { src: full, alt: t.alt };
		return true;
	}
	// A tap on "Load image from <host>" fetches that one external image through the proxy (IMM-2933).
	const external = createExternalImageLoader({ projectID: () => projectFiles?.projectID, sessionID: () => projectFiles?.sessionID });
	onDestroy(external.dispose);
	function zoomImage(e: MouseEvent) {
		if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
		if (external.click(e.target)) return;
		if (zoomFrom(e.target)) e.preventDefault();
	}
	function zoomImageKey(e: KeyboardEvent) {
		if ((e.key === 'Enter' || e.key === ' ') && zoomFrom(e.target)) e.preventDefault();
	}

	/** A message's markdown, with each `@name` of someone it mentioned shown as a chip. */
	function mentionHTML(x: StreamEntry): string {
		const html = renderMarkdown(x.text ?? '', { projectID: projectFiles?.projectID });
		const names = mentionsOf(x).flatMap((id) => {
			const u = userDirectory.user(id);
			const name = u?.name.trim() || u?.email?.split('@')[0]?.trim();
			return name ? [name] : [];
		});
		return markMentions(html, names);
	}

	/** Text shown whole as markdown: the user's and the assistant's messages. */
	function isProse(x: StreamEntry): boolean {
		return (x.type === 'user' || x.type === 'assistant') && x.text !== undefined;
	}

	/** Pretty JSON when the text is a JSON object or array, else the text as it is. */
	function pretty(s: string): string {
		const t = s.trim();
		if (t.startsWith('{') || t.startsWith('[')) {
			try {
				return JSON.stringify(JSON.parse(t), null, 2);
			} catch {
				/* not JSON: show it as sent */
			}
		}
		return s;
	}

	/** The colour family a type is painted in. */
	function tone(type: string): string {
		switch (type) {
			case 'user':
				return 'user';
			case 'assistant':
				return 'assistant';
			case 'thought':
				return 'thought';
			case 'tool_started':
			case 'tool_finished':
			case 'tools':
				return 'tool';
			case 'turn_started':
			case 'turn_completed':
				return 'turn';
			case 'hook':
				return 'hook';
			case 'agent_started':
			case 'agent_finished':
				return 'agent';
			case 'state_changed':
				return 'state';
			case 'provider_error':
			case 'notice':
				return 'error';
			case 'permission_requested':
			case 'permission_resolved':
				return 'tool';
			case 'question_asked':
			case 'question_answered':
				return 'user';
			default:
				return 'other';
		}
	}

	/** A goal notice (IMM-3071): a change of the session's goal, whoever made it. They name who and what in their own text. */
	function isGoalNotice(x: StreamEntry): boolean {
		if (x.type !== 'notice') return false;
		const code = ((x.json as LabEvent | undefined)?.event as AgentEventJSON | undefined)?.notice?.code;
		return code === 'goal_changed' || code === 'goal_proposed' || code === 'goal_stop_limit';
	}

	/** The subject of the person who cleared the goal (the "Goal cleared" notice names nobody in its text); empty for any other entry. */
	function clearedByOf(x: StreamEntry): string {
		if (!isGoalNotice(x)) return '';
		const n = ((x.json as LabEvent).event as AgentEventJSON | undefined)?.notice;
		return n?.action === 'cleared' ? (n.actor ?? '') : '';
	}

	/** The criteria, evidence or reason behind a goal notice, shown when its row is expanded; for a cleared goal, who cleared it. */
	function goalDetailOf(x: StreamEntry): string {
		if (!isGoalNotice(x)) return '';
		const by = clearedByOf(x);
		if (by) return `Cleared by ${userDirectory.author(by, meID)}`;
		return ((x.json as LabEvent).event as AgentEventJSON | undefined)?.notice?.detail ?? '';
	}

	function oneLineOf(s: string): string {
		return s.replace(/\s+/g, ' ').trim();
	}

	/** The time as 2:26 PM (IMM-2572); the full time is the title. */
	function time(iso: string): string {
		const d = new Date(iso);
		return Number.isNaN(d.getTime()) ? iso : d.toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
	}

	function fullTime(iso: string): string {
		const d = new Date(iso);
		return Number.isNaN(d.getTime()) ? iso : d.toLocaleTimeString();
	}
</script>

{#each orphanQuestions as q (q.request_id)}
	<div class="orphan" data-testid="orphan-question">
		<p class="dim">An earlier question, still waiting for you.</p>
		<QuestionCarousel asked={q} live={q} answer={answerQuestion} {meID} {readonly} {answerHref} />
	</div>
{/each}
{#if entries.length === 0}
	<p class="dim">Nothing yet.</p>
{:else}
	<ol class="stream" aria-label="Stream">
		{#each segments as seg (seg.type === 'run' ? seg.key : seg.x.key)}
			{#if seg.type === 'run'}
				{@const isOpen = openRuns.has(seg.key)}
				<li class="entry event run" data-testid="stream-run" data-key={seg.key} data-tone="tool" data-running={seg.running || undefined}>
					<div class="line">
						<button
							type="button"
							class="more runline"
							aria-expanded={isOpen}
							aria-label="{runText(seg.tools)}{seg.running ? ', running' : ''}"
							onclick={() => toggleSet(openRuns, seg.key)}
						>
							<span class="arrow" aria-hidden="true">{isOpen ? '▾' : '▸'}</span>
							{#if seg.running}<span class="spinner" aria-hidden="true" data-testid="run-spinner"></span>{/if}
							<span class="detail" data-testid="run-text">{runText(seg.tools)}</span>
						</button>
						<RunStatus running={seg.running} tools={seg.tools} />
					</div>
				</li>
				{#if isOpen}
					{#each seg.items as x (x.key)}
						{#if x.fold}
							{@render foldRow(x)}
						{:else}
							{@render item(x)}
						{/if}
					{/each}
				{/if}
			{:else if seg.x.fold}
				{@render foldRow(seg.x)}
			{:else}
				{@render item(seg.x)}
			{/if}
		{/each}
	</ol>
{/if}

{#snippet foldRow(x: StreamEntry)}
				{@const f = x.fold!}
				{@const shown = bodies.has(x.key)}
				{@const note = decisionNote(f)}
				<li class="entry event folded" data-key={x.key} data-type="tool_call" data-tone="tool" data-kind="tool_call" data-state={f.state} data-failed={f.failed || undefined}>
					<div class="line">
						<button
							type="button"
							class="more fold"
							aria-expanded={shown}
							aria-controls="call-body-{x.key}"
							aria-label="{f.verb}{f.summary ? ` ${f.summary}` : ''}, {stateWord(f)}{note ? `, ${note}` : ''}"
							onclick={() => toggleBody(x.key)}
							title={x.detail}
						>
							<span class="arrow" aria-hidden="true">{shown ? '▾' : '▸'}</span>
							{@render clock(x.at, false)}
							<span class="toolsummary"><span class="verb">{f.verb}</span>{#if f.summary}{' '}<code class="target">{f.summary}</code>{/if}</span>
							{#if f.state === 'running'}<span class="state running" data-testid="call-running"><span class="spinner" aria-hidden="true"></span>running</span>{/if}
							{#if f.state === 'pending'}<span class="state">waiting for you</span>{/if}
							{#if f.state === 'stopped'}<span class="state">stopped</span>{/if}
							{#if f.state === 'failed'}<span class="turn failed" data-testid="call-failed"><span aria-hidden="true">✕</span> error</span>{/if}
							{#if f.state === 'denied'}<span class="turn failed" data-testid="call-denied"><span aria-hidden="true">✕</span> {f.decision || 'denied'}</span>{/if}
							{#if note && f.state !== 'denied'}<span class="decision" data-decision={f.decision}>{note}</span>{/if}
						</button>
						{#if onopenchild && childOfCall}
							{@const kid = childOfCall(f.parts.find((p) => p.toolCallID)?.toolCallID ?? '')}
							{#if kid}<button type="button" class="openchild" data-testid="open-sub-agent" onclick={() => onopenchild(kid)}>Open sub-agent</button>{/if}
						{/if}
					</div>
					{#if f.state === 'pending'}
						{#each f.parts.filter((p) => p.kind === 'permission_requested') as part (part.key)}
							{@render prompt(part)}
						{/each}
					{/if}
					{#if shown}
						{@const outText = f.error ? (f.output ? `${f.error}\n${f.output}` : f.error) : f.output}
						{@const lines = outText.split('\n')}
						{@const capped = lines.length > OUTPUT_LINES && !moreOutput.has(x.key)}
						<div class="toolbody" id="call-body-{x.key}">
							{#if outText}
								<div class="label">{f.error ? 'Error' : 'Output'}</div>
								<CopyButton text={outText} label={`Copy ${f.error ? 'error' : 'output'} of ${f.verb}${f.summary ? ' ' + f.summary : ''}`} />
								<pre class="block output" class:failed={f.failed}>{capped ? lines.slice(0, OUTPUT_LINES).join('\n') : outText}</pre>
								{#if capped}
									<button type="button" class="showmore" onclick={() => moreOutput.add(x.key)}>Show more ({lines.length - OUTPUT_LINES} more {lines.length - OUTPUT_LINES === 1 ? 'line' : 'lines'})</button>
								{/if}
								{#if f.outputTruncated}<div class="truncnote">Output cut at 16 KiB.</div>{/if}
							{:else}
								<div class="label">{f.state === 'running' || f.state === 'pending' ? 'No output yet.' : 'No output.'}</div>
							{/if}
							{#if f.state === 'stopped' && f.decision}<div class="label">Never finished: {f.decision}.</div>{/if}
							{#if f.answeredBy === 'rule' || f.answeredBy === 'auto' || f.answeredBy === 'auto_edits'}
								<div class="label"><span class="autotag">auto</span> {autoWhy(f)}</div>
							{/if}
							{#if f.inputJson}
								<button type="button" class="showmore" aria-expanded={inputs.has(x.key)} onclick={() => toggleSet(inputs, x.key)}>{inputs.has(x.key) ? 'Hide input' : 'Show input'}</button>
								{#if inputs.has(x.key)}<CopyButton text={pretty(f.inputJson)} label={`Copy input of ${f.verb}${f.summary ? ' ' + f.summary : ''}`} /><pre class="block input">{pretty(f.inputJson)}</pre>{/if}
							{/if}
						</div>
					{/if}
				</li>
{/snippet}

<!-- The time: with seconds on a wide screen as before, as hour and minute on a phone (IMM-2572, IMM-2590); the full time is the title. -->
{#snippet clock(at: string, titled: boolean)}
	{#if times}
		<time class="at" datetime={at} title={titled ? fullTime(at) : undefined}><span class="at-full">{fullTime(at)}</span><span class="at-short">{time(at)}</span></time>
	{/if}
{/snippet}

{#snippet turnBadge(x: StreamEntry)}
	{#if x.turn === 'queued'}
		<span class="turn">queued</span>
	{:else if x.turn === 'unsent'}
		<span class="turn">not sent</span>
	{:else if x.turn === 'interrupted'}
		<span class="turn failed">interrupted</span>
	{:else if x.turn === 'open'}
		<span class="turn">in flight</span>
	{:else if x.turn === 'failed'}
		<span class="turn failed">failed</span>
	{:else if x.turn === 'cancelled'}
		<span class="turn" title="A person cancelled this turn">cancelled</span>
	{/if}
{/snippet}

{#snippet prompt(x: StreamEntry)}
					{@const ev = eventOf(x)}
					{@const req = ev ? permissionRequestOf(ev) : undefined}
					{#if req}
						<PermissionPrompt
							request={req}
							live={req.request_id ? pending.get(req.request_id) : undefined}
							resolution={req.request_id ? resolutions.get(req.request_id) : undefined}
							stale={req.request_id ? stale.get(req.request_id) : undefined}
							{answer}
							{alwaysAllow}
							{meID}
							{readonly}
							{answerHref}
						/>
					{/if}
{/snippet}

{#snippet item(x: StreamEntry)}
			{@const expanded = open.has(x.key)}
			{@const sub = subAgentOf(x)}
			{@const wf = workflowNoticeOf(x)}
			{#if wf}
				<!-- IMM-3093: workflow progress, its own element, never a member of a tool run. -->
				<li class="entry msg workflow" data-key={x.key} data-type="notice" data-turn={x.turn ?? undefined}>
					<WorkflowNotice notice={wf} />
				</li>
			{:else if sub}
				<li class="entry msg subagent" data-key={x.key} data-type="subagent_finished" data-turn={x.turn ?? undefined}>
					<SubAgentCard result={sub} {onopenchild}>
						{#snippet meta()}
							{@render clock(x.at, true)}
							{@render turnBadge(x)}
							{#if lineActions}{@render lineActions(x)}{/if}
						{/snippet}
					</SubAgentCard>
				</li>
			{:else}
			<li
				class="entry {x.source === 'event' ? 'event' : 'msg'}"
				data-key={x.key}
				data-type={x.type}
				data-tone={x.type === 'repo_clone' && x.result?.failed ? 'error' : isGoalNotice(x) ? 'goal' : tone(x.type)}
				data-kind={x.source === 'event' ? x.kind : undefined}
				data-turn={x.turn ?? undefined}
			>
				<div class="line">
					<button
						type="button"
						class="arrow"
						aria-expanded={expanded}
						aria-label={x.members ? (expanded ? 'Hide tool uses' : 'Show tool uses') : expanded ? 'Hide JSON' : 'Show JSON'}
						onclick={() => toggle(x.key)}>{expanded ? '▾' : '▸'}</button
					>
					{@render clock(x.at, true)}
					<span class="type"
						>{#if isGoalNotice(x)}<svg class="goalflag" data-testid="goal-notice-icon" viewBox="0 0 24 24" width="14" height="14" aria-hidden="true" focusable="false"><path d="M6 21V4" /><path d="M6 4h11l-2.5 4 2.5 4H6" /></svg>{/if}{x.type}</span
					>
					{#if senderOf(x)}
						<span class="author" title={userDirectory.title(senderOf(x))}>{userDirectory.author(senderOf(x), meID)}</span>
					{/if}
					{#if isProse(x)}
						<!-- The text is the body below, in full. -->
					{:else if x.type === 'thought' && x.text !== undefined}
						{#if !x.text.trim()}<span class="thoughtline" data-testid="thought-line">Thinking</span>{/if}
					{:else if x.tool}
						<button
							type="button"
							class="more tool"
							aria-expanded={bodies.has(x.key)}
							onclick={() => toggleBody(x.key)}
							title={x.detail}
						>
							<span class="detail"
								><span class="toolname">{x.tool.name}</span>{#if x.tool.input}: <span class="toolsummary">{oneLineOf(x.tool.input)}</span>{/if}</span
							>
							{#if x.toolCallID && finishes.get(x.toolCallID)?.result?.failed}<span class="turn failed">error</span>{/if}
						</button>
					{:else if x.kind === TOOL_SUMMARY_KIND}
						{@const running = toolRunRunning(x.members)}
						{@const n = (x.json as { tool_uses: number }).tool_uses}
						<!-- IMM-2948: Running N tools with the row's own wheel (decorative, as in the expanded row) until every call has finished. The visible text is not live, so growth of N is not re-announced; the hidden status reads Ran N tools once, when the run ends. -->
						<span class="detail toolrun" data-testid="tool-run" data-running={running || undefined} title={x.detail}>
							{#if running}<span class="spinner" aria-hidden="true" data-testid="tool-run-wheel"></span>{/if}
							<span>{toolRunText(n, running)}</span>
							<span class="visually-hidden" role="status" data-testid="tool-run-status">{running ? '' : toolRunText(n, false)}</span>
						</span>
					{:else}
						<!-- A server notice is the whole explanation (an image that would not start, IMM-2484): it wraps, never cut to one line. -->
						<span class="detail" class:failed={x.result?.failed} class:wrap={x.type === 'notice' || x.type === 'repo_clone' || x.type === 'volume_mount'} title={x.detail}>{x.detail}</span>
					{/if}
					{#if x.fresh}
						<span class="turn" title="This message's turn saw none of the earlier turns">fresh</span>
					{/if}
					{#if x.attachments > 0}
						<span class="attachments">{x.attachments === 1 ? '1 attachment' : `${x.attachments} attachments`}</span>
					{/if}
					{@render turnBadge(x)}
					{#if lineActions}{@render lineActions(x)}{/if}
				</div>
				{#if x.kind === 'permission_requested'}
					{@render prompt(x)}
				{/if}
				{#if x.source === 'event'}
					<!-- By body, not kind: a question is never lost to its kind (IMM-2015). -->
					{@const ev = eventOf(x)}
					{@const q = ev ? questionAskedOf(ev) : undefined}
					{#if q}
						<QuestionCarousel
							asked={q}
							live={q.request_id ? pendingQuestions.get(q.request_id) : undefined}
							resolution={q.request_id ? answered.get(q.request_id) : undefined}
							answer={answerQuestion}
							{meID}
							{readonly}
							{answerHref}
						/>
					{/if}
				{/if}
				{#if x.rawError}
					<!-- IMM-2751: the SDK's text under the friendly line; selectable, wraps, not read out by live announcements. -->
					<p class="raw-error">{x.rawError}</p>
				{/if}
				{#if isProse(x) && x.text}
					<!-- renderMarkdown sanitises: no raw HTML from the model reaches the DOM. -->
					<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
					<div class="prose detail" onclick={zoomImage} onkeydown={zoomImageKey} use:typed={{ on: typing === x.key, done: () => typingDone?.(x.key) }}>{@html mentionHTML(x)}</div>
				{:else if x.type === 'thought' && x.text?.trim()}
					<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
					<div class="prose thought" onclick={zoomImage} onkeydown={zoomImageKey}>{@html renderMarkdown(x.text, { projectID: projectFiles?.projectID })}</div>
				{:else if x.type === 'thought' && x.text !== undefined}
					<p class="prose thought nothought">This model did not share its reasoning.</p>
				{:else if x.tool && bodies.has(x.key)}
					{@const fin = x.toolCallID ? finishes.get(x.toolCallID) : undefined}
					{@const input = x.tool.inputJson || x.tool.input}
					<div class="toolbody">
						<div class="label">Input</div>
						{#if input}<CopyButton text={pretty(input)} label={`Copy input of ${x.tool.name}`} />{/if}
						<pre class="block">{input ? pretty(input) : '(none)'}</pre>
						{#if x.tool.inputTruncated}<div class="truncnote">Input cut at 16 KiB.</div>{/if}
						<div class="label">Result</div>
						{#if fin?.result}
							{@const resultText = `${fin.result.status}${fin.result.error ? `\n${pretty(fin.result.error)}` : ''}${fin.result.output ? `\n${fin.result.output}` : ''}`}
							<CopyButton text={resultText} label={`Copy output of ${x.tool.name}`} />
							<pre class="block" class:failed={fin.result.failed}>{fin.result.status}{fin.result.error ? `\n${pretty(fin.result.error)}` : ''}{fin.result.output ? `\n${fin.result.output}` : ''}</pre>
							{#if fin.result.outputTruncated}<div class="truncnote">Output cut at 16 KiB.</div>{/if}
						{:else}
							<pre class="block">(no result yet)</pre>
						{/if}
					</div>
				{/if}
				{#if x.source === 'message'}
					{@const extras = messageExtrasOf(x.json)}
					{#if extras}<MessageExtras {extras} />{/if}
					{@const attached = messageAttachments(x.json)}
					{#if attached.length > 0}
						<ul class="attached" aria-label="Attached files">
							{#each attached as a, i (`${i}:${a.path}`)}
								{#if projectFiles && a.path !== ''}
									<ProjectAttachment {...projectFiles} attachment={a} {readonly} />
								{:else}
									<li class="att"><AttachmentChip name={a.name} size={a.size} mediaType={a.mediaType} /></li>
								{/if}
							{/each}
						</ul>
					{/if}
				{/if}
				{#if entryActions}{@render entryActions(x)}{/if}
				{#if expanded && x.members}
					<!-- The run's own tool calls, rendered as they are with Tool uses on (IMM-2896). -->
					<ol class="stream members" aria-label="Tool uses">
						{#each x.members as m (m.key)}
							{#if m.fold}{@render foldRow(m)}{:else}{@render item(m)}{/if}
						{/each}
					</ol>
				{:else if expanded}
					{#if goalDetailOf(x)}<p class="goaldetail" data-testid="goal-notice-detail">{goalDetailOf(x)}</p>{/if}
					<div class="jsonbox">
						<CopyButton text={JSON.stringify(x.json, null, 2)} label={`Copy event JSON of ${x.type}`} />
						<pre class="json">{JSON.stringify(x.json, null, 2)}</pre>
					</div>
				{/if}
			</li>
			{/if}
{/snippet}

{#if zoom}
	<ImageLightbox src={zoom.src} alt={zoom.alt} onclose={() => (zoom = undefined)} />
{/if}

<style>
	.openchild {
		margin-left: 0.5rem;
		font-size: 0.8rem;
	}
	.stream {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 1px;
		font-size: var(--text-s);
	}

	.entry {
		--tone: var(--tone-gray);
		border-left: 3px solid var(--tone);
		padding: 0.1rem 0.4rem 0.1rem 0.2rem;
		min-width: 0;
	}

	.entry[data-tone='user'] {
		--tone: var(--tone-blue);
	}
	.entry[data-tone='assistant'] {
		--tone: var(--tone-green);
	}
	.entry[data-tone='thought'] {
		--tone: var(--tone-green);
		font-style: italic;
	}
	.entry[data-tone='tool'] {
		--tone: var(--tone-amber);
	}
	.entry[data-tone='hook'] {
		--tone: var(--tone-purple);
	}
	.entry[data-tone='agent'] {
		--tone: var(--tone-teal);
	}
	.entry[data-tone='state'] {
		--tone: var(--tone-pink);
	}
	.entry[data-tone='goal'] {
		--tone: var(--tone-teal);
	}
	.goaldetail {
		margin: 0.25rem 0 0.25rem 1.5rem;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
	.goalflag {
		vertical-align: -2px;
		margin-right: 0.25rem;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}
	.entry[data-tone='error'] {
		--tone: var(--tone-red);
	}

	/* A message still waiting for its turn (IMM-2784): grey text on a grey ground, so it reads as not yet running. */
	.entry[data-turn='queued'] {
		--tone: var(--ink-dim);
		background: var(--surface);
		color: var(--ink-dim);
	}

	/* A line that carries an inline action (the queued message's menu) may wrap its confirm and form below it. */
	.line:has(:global(.inline-actions)) {
		flex-wrap: wrap;
	}

	.line {
		display: flex;
		align-items: baseline;
		gap: 0.5rem;
		min-width: 0;
	}

	.arrow {
		flex: none;
		font: inherit;
		line-height: 1;
		width: 1.5rem;
		min-height: 1.5rem;
		padding: 0;
		border: none;
		border-radius: var(--radius-xxs);
		background: none;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.arrow:hover {
		background: color-mix(in srgb, currentColor 15%, transparent);
	}

	.arrow:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	.at {
		flex: none;
		color: var(--ink-dim);
		font-variant-numeric: tabular-nums;
	}

	.type {
		flex: none;
		min-width: 6.5rem;
		font-weight: var(--font-semibold);
		color: var(--tone);
	}

	/* Sized to its text, one line tall: the name arriving after the directory answers changes the width, never the height. */
	.author {
		flex: 0 1 auto;
		max-width: 12rem;
		min-height: 1lh;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		color: var(--ink-dim);
	}

	.detail {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
	}

	.detail.failed {
		color: var(--tone-red);
	}

	.raw-error {
		margin: 0.15rem 0 0;
		font-size: 0.8em;
		color: var(--ink-dim);
		white-space: normal;
		overflow-wrap: anywhere;
		user-select: text;
	}

	.detail.wrap {
		white-space: normal;
		overflow: visible;
		text-overflow: clip;
		overflow-wrap: anywhere;
	}

	.more {
		flex: 1 1 auto;
		min-width: 0;
		display: flex;
		gap: 0.5rem;
		align-items: baseline;
		font: inherit;
		text-align: left;
		padding: 0;
		border: none;
		background: none;
		color: inherit;
		cursor: pointer;
	}

	.more:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	.toolname {
		flex: none;
		font-weight: var(--font-semibold);
	}

	.toolsummary {
		font-family: monospace;
		color: var(--ink-dim);
	}

.folded .fold {
		min-height: 1.5rem;
		overflow: hidden;
	}

	.folded .fold .arrow {
		width: 1rem;
		min-height: 0;
		flex: none;
		color: var(--ink-dim);
	}

	.folded .fold .toolsummary {
		flex: 1 1 auto;
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
	}

	.folded .verb {
		font-weight: var(--font-semibold);
		font-family: inherit;
	}

	.folded .target {
		font-family: monospace;
		color: var(--ink-dim);
	}

	.state {
		flex: none;
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		color: var(--ink-dim);
	}

	.runline {
		align-items: center;
		min-height: var(--touch, 44px);
	}

	.toolrun {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
	}

	.spinner {
		width: 0.7em;
		height: 0.7em;
		border: 2px solid currentColor;
		border-right-color: transparent;
		border-radius: 50%;
		animation: toolspin 0.9s linear infinite;
	}

	@keyframes toolspin {
		to {
			transform: rotate(360deg);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.spinner {
			animation: none;
			border-right-color: currentColor;
		}
	}

	.showmore {
		font: inherit;
		font-size: 0.8rem;
		padding: 0.2rem 0;
		min-height: var(--touch, 44px);
		border: none;
		background: none;
		color: var(--tone-blue);
		text-decoration: underline;
		cursor: pointer;
	}

	.autotag {
		padding: 0 0.3rem;
		border: 1px solid currentColor;
		border-radius: var(--radius-xxs);
	}

	.toolbody .output,
	.toolbody .input {
		max-width: 100%;
		overflow-x: auto;
	}

	@media (forced-colors: active) {
		.folded .fold {
			border: 1px solid;
		}
		.folded .fold:focus-visible {
			outline: 2px solid;
		}
		.toolbody .block {
			border: 1px solid;
		}
	}

	.decision {
		flex: none;
		color: var(--ink-dim);
	}

	.decision[data-decision='denied'],
	.decision[data-decision='timed out'] {
		color: var(--tone-red);
	}

	.toolbody {
		margin: 0.2rem 0 0.4rem 2rem;
	}

	.truncnote {
		margin: -0.2rem 0 0.3rem;
		color: var(--ink-dim);
		font-size: 0.75rem;
		font-style: italic;
	}

	.label {
		color: var(--ink-dim);
		font-size: 0.75rem;
	}

	.block {
		margin: 0 0 0.3rem;
		padding: 0.5rem;
		max-height: 24rem;
		overflow: auto;
		border-radius: var(--radius-xxs);
		background: var(--surface);
		font-size: 0.8rem;
		/* Long lines scroll sideways rather than wrap (owner, 2026-11-23). */
		white-space: pre;
		user-select: text;
		-webkit-user-select: text;
	}

	.block.failed {
		color: var(--tone-red);
	}

	.prose {
		margin: 0.15rem 0 0.4rem 2rem;
		min-width: 0;
		overflow-wrap: anywhere;
		line-height: 1.45;
		user-select: text;
		-webkit-user-select: text;
	}

	.prose.detail {
		white-space: normal;
		overflow: visible;
		text-overflow: clip;
	}

	/* A person a message @mentioned (IMM-2608). The span is added after sanitising, so it is styled from here. */
	/* The block cursor of a reply typing itself out (IMM-2863); no animation, so reduced motion needs nothing more. */
	.prose :global(.tw-cursor) {
		color: var(--tone-green, currentColor);
		line-height: 1;
	}
	.prose :global(.mention) {
		padding: 0 0.3em;
		border-radius: 0.6em;
		background: var(--selected);
		color: var(--ink);
		font-weight: 600;
	}

	.thoughtline {
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		font-style: italic;
		color: var(--ink-dim);
	}

	.prose.thought {
		font-style: italic;
		color: var(--ink-dim);
	}

	.prose :global(> :first-child) {
		margin-top: 0;
	}

	.prose :global(> :last-child) {
		margin-bottom: 0;
	}

	.prose :global(pre) {
		max-width: 100%;
		overflow-x: auto;
		padding: 0.5rem;
		border-radius: var(--radius-xxs);
		background: var(--surface);
	}

	.prose :global(code) {
		font-family: monospace;
		font-size: 0.85em;
		overflow-wrap: anywhere;
	}

	.prose :global(pre code) {
		overflow-wrap: normal;
	}

	.prose :global(table) {
		display: block;
		max-width: 100%;
		overflow-x: auto;
	}

	/* An image the renderer vetted (IMM-2932): never wider than the stream, bounded in height, tappable. */
	.prose :global(img) {
		max-width: 100%;
		max-height: 24rem;
		height: auto;
		object-fit: contain;
		cursor: zoom-in;
	}

	/* An external image waits for a tap (IMM-2933): the link, the button naming the host, and why a load failed. */
	.prose :global(.ext-image) {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem;
		max-width: 100%;
	}

	.prose :global(.load-ext-image) {
		min-height: 44px;
		padding: 0.25rem 0.75rem;
		overflow-wrap: anywhere;
		text-align: left;
	}

	.prose :global(.ext-image-error) {
		color: var(--red);
	}

	.turn,
	.attachments {
		flex: none;
		color: var(--ink-dim);
	}

	.attached {
		margin: 0.25rem 0 0.4rem 2rem;
		padding: 0;
		display: grid;
		justify-items: start;
		gap: 0.4rem;
		min-width: 0;
	}

	.attached .att {
		list-style: none;
		max-width: 100%;
	}

	.turn.failed {
		color: var(--tone-red);
	}

	.jsonbox {
		margin: 0.25rem 0 0.4rem 2rem;
	}

	.json {
		margin: 0;
		padding: 0.5rem;
		max-height: 24rem;
		overflow: auto;
		border-radius: var(--radius-xxs);
		background: var(--surface);
		color: var(--ink);
		font-size: 0.8rem;
		white-space: pre;
		user-select: text;
		-webkit-user-select: text;
	}

	.at-short {
		display: none;
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	/* A phone: rows wrap (the label of a tool or thought drops under the time and type instead of being squeezed
	   to nothing), bodies lose the 2rem indent, prose is 16px, and every control is a touch target. Code, tables
	   and JSON already scroll inside their own boxes. */
	@media (max-width: 640px) {
		.stream {
			font-size: 0.9rem;
		}

		.line {
			flex-wrap: wrap;
			align-items: center;
			gap: 0 var(--space-s, 0.5rem);
		}

		/* IMM-2572: the caret is a narrow glyph in the row; its 44px touch target is a pseudo-element that takes no width. */
		.arrow {
			position: relative;
			width: 1.25rem;
			min-height: 1.5rem;
		}

		.arrow::after {
			content: '';
			position: absolute;
			/* Horizontal only: a vertical extension would overlap the next row's caret. The target is the row's own height.
			   To the right it stops at the gap to the next control (the .line gap), so it never sits over it (IMM-2590). */
			inset: 0 calc(-1 * var(--space-s, 0.5rem)) 0 -1rem;
		}

		.type {
			min-width: 0;
		}

		.at-full {
			display: none;
		}

		.at-short {
			display: inline;
		}

		/* The body sits on the type's line where it fits, and wraps after the type where it does not. */
		.line > .detail {
			flex: 1 1 auto;
		}

		/* Wrap onto a line of their own when under 10rem is left beside the type. */
		.more {
			flex: 1 1 10rem;
		}

		.more,
		.folded .fold {
			min-height: var(--touch, 44px);
			align-items: center;
		}

		.prose,
		.toolbody,
		.jsonbox,
		.attached {
			margin-left: var(--space-xs, 0.4rem);
		}

		.prose {
			font-size: 1rem;
			line-height: 1.5;
		}

		/* IMM-2573: a thinner side bar and no inset beyond the text's own, so message text starts about 10px from the edge. */
		.entry {
			border-left-width: 2px;
			padding-left: 0.1rem;
		}

		.block,
		.json {
			max-height: 50dvh;
			padding: 0.35rem 0.45rem;
		}
	}
</style>
