<script lang="ts">
	import type { SessionController } from './sessionController.svelte';
	import Composer from './Composer.svelte';
	import ChangeModel from './ChangeModel.svelte';
	import ChangeImage from './ChangeImage.svelte';
	import { enterToSend } from './enterToSend';
	import StatusRow from './StatusRow.svelte';
	import StopTurn from './StopTurn.svelte';
	import WaitingBar from './WaitingBar.svelte';
	import AllowAll from './AllowAll.svelte';
	import { heldPermissions } from '$lib/agentEvent';
	import { pendingToAllow } from '$lib/allowAll';
	import type { Snippet } from 'svelte';
	import RestartSession from './RestartSession.svelte';
	import type { ParticipantsController } from './participants.svelte';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import PermissionModeControl from './PermissionModeControl.svelte';
	import { hasRunStatus } from '$lib/projectSessions';
	import { composerState, contextPercent, composerPlaceholder, reopenable, launchChangeable, restarted, RESTARTED_NOTE, restartable, runningTurnID, type Conv } from './sessionState';

	/**
	 * The comms area under an open session's stream (IMM-2399): one line (IMM-2586) of status text and Stop on the
	 * left and the icons (Auto, context, filters, agents) on the right, the waiting bar when something waits, and the
	 * one-line composer. At rest that is two lines.
	 */
	let {
		ctrl,
		s,
		filtersOpen = false,
		filtersFailed = false,
		onfilters,
		agentsOpen = false,
		onagents,
		contextOpen = false,
		oncontext,
		height = $bindable(0),
		optionsOpen = $bindable(false),
		people,
		meID,
		goal,
		parentTitle = '',
		compact = false
	}: {
		/**
		 * A phone (IMM-3104): the status row folds into the composer. Stop takes Send's place while a turn runs and the field is empty (with text, Send stays so a message can queue), the context
		 * fill is a ring on that button, and the model, image, goal, permission mode, filters and context are in the options panel.
		 */
		compact?: boolean;
		ctrl: SessionController;
		s: Conv;
		/** Whether the filter dialog is open. */
		filtersOpen?: boolean;
		/** The display settings could not be read. */
		filtersFailed?: boolean;
		/** Opens the filter dialog from the status row's glyph. */
		onfilters?: (opener: HTMLElement) => void;
		/** Whether the agents dialog is open (IMM-2491). */
		agentsOpen?: boolean;
		/** Opens the agents dialog from the status row's count (IMM-2491). */
		onagents?: (opener: HTMLElement) => void;
		/** Whether the context dialog is open (IMM-2491). */
		contextOpen?: boolean;
		/** Opens the context dialog from the status row's indicator (IMM-2491). */
		oncontext?: (opener: HTMLElement) => void;
		/** The sticky area's measured height in px (IMM-2491), so the jump button floats just above it; 0 until measured. */
		height?: number;
		/** Whether the composer's options panel is open (IMM-2781): bindable so the thread can read it. */
		optionsOpen?: boolean;
		/** The session's people (IMM-2608): the @ in the field suggests them and the project's other members. Left out, no suggestions. */
		people?: ParticipantsController;
		meID?: string;
		/** The session goal's button (IMM-3068), passed on to the status row. */
		goal?: Snippet;
		/** The title of the session this one is a sub-agent of (IMM-3101), for the note a sub-agent shows in place of the box. */
		parentTitle?: string;
	} = $props();

	const nameOf = (id: string) => {
		const u = userDirectory.user(id);
		return u?.name.trim() || u?.email?.split('@')[0]?.trim() || undefined;
	};
	// Stop shows only while a turn runs (IMM-2578). The status words moved to the stream's end (IMM-2854).
	const turnRunning = $derived(runningTurnID(s) !== '');
	const candidates = $derived(people?.mentionCandidates(meID, nameOf));
	$effect(() => {
		ctrl.mentionNames = (candidates ?? []).map((c) => c.name);
	});
	$effect(() => {
		if (people) userDirectory.want([...people.participants.map((p) => p.user_id), ...people.members]);
	});

	const fill = $derived(s.session.context);
	const percent = $derived(fill ? contextPercent(fill.used_tokens, fill.window_tokens) : null);
	const composerWord = $derived(composerState(s, ctrl.stopping));
	const changeable = $derived(s.session.status !== 'failed' && launchChangeable(s));
	const composerShown = $derived(!(s.session.status === 'failed' || s.session.single_reply || reopenable(s)));
	let toolsOpen = $state(false);

	// Measured, not assumed: Cancel, an error line or a taller box all change it (IMM-2491 review).
	let box: HTMLElement | undefined = $state();
	$effect(() => {
		if (!box) return;
		const el = box;
		const measure = () => (height = Math.ceil(el.getBoundingClientRect().height));
		measure();
		const ro = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(measure);
		ro?.observe(el);
		return () => ro?.disconnect();
	});
</script>

{#snippet stopButton()}
	<StopTurn {ctrl} {s} />
{/snippet}
{#snippet tools()}
	<!-- The status row's controls, folded into the options panel on a phone (IMM-3104): each keeps its own name. -->
	<div class="tools" data-testid="composer-tools">
		{#if composerWord}<p class="tool-state" data-testid="composer-state">{composerWord}</p>{/if}
		<div class="tool-row">
			{#if changeable}
				<div class="links" data-testid={reopenable(s) ? 'stopped-change' : 'session-links'}>
					<ChangeModel {ctrl} {s} {meID} />
					<ChangeImage {ctrl} {s} />
				</div>
			{/if}
		</div>
		<div class="tool-row">
			{@render goal?.()}
			<PermissionModeControl
				mode={s.session.permission_mode}
				locked={s.session.permission_mode_locked ?? false}
				capped={s.session.permission_mode_capped ?? false}
				title={s.session.title}
				toggle={hasRunStatus(s.session.status)}
				onset={ctrl.setPermissionMode} />
			{#if oncontext}
				<button type="button" class="tool" data-testid="context-button" aria-haspopup="dialog" aria-expanded={contextOpen} onclick={(e) => oncontext(e.currentTarget)}>
					{#if percent !== null}<span data-testid="context-fill"><span class="visually-hidden">Context used: </span>{percent}%{s.session.compacting ? ', compacting…' : ''}</span>{:else}Context{/if}
				</button>
			{/if}
			{#if onfilters}
				<button
					type="button"
					class="tool"
					aria-label={filtersFailed ? 'Filters (your display settings could not be loaded)' : 'Filters'}
					aria-haspopup="dialog"
					aria-expanded={filtersOpen}
					onclick={(e) => onfilters(e.currentTarget)}
					>Filters{#if filtersFailed}<span data-testid="filters-failed"> !</span>{/if}</button
				>
			{/if}
		</div>
	</div>
{/snippet}
<div class="follow" bind:this={box} class:compact>
	{#if !compact}
	<StatusRow {ctrl} {s} {filtersOpen} {filtersFailed} {onfilters} {agentsOpen} {onagents} {contextOpen} {oncontext} {goal}>
		{#snippet lead()}
			{#if turnRunning}<StopTurn {ctrl} {s} />{/if}
		{/snippet}
		{#snippet names()}
			<!-- Change model and Change image (IMM-2790), in the status row since IMM-2868; each hides itself where it is not offered. -->
			{#if s.session.status !== 'failed' && launchChangeable(s)}
				<div class="links" data-testid={reopenable(s) ? 'stopped-change' : 'session-links'}>
					<ChangeModel {ctrl} {s} {meID} />
					<ChangeImage {ctrl} {s} />
				</div>
			{/if}
		{/snippet}
	</StatusRow>
	{/if}
	<WaitingBar {ctrl} {s} />
	<!-- Allow all (IMM-2582): with more than one prompt waiting, under the waiting bar that names them. -->
	<AllowAll pending={pendingToAllow(heldPermissions(s.view))} title={s.session.title} answer={ctrl.answerPrompt} />
	{#if ctrl.cancelFailure}<p class="error" role="alert">{ctrl.cancelFailure}</p>{/if}
	{#if s.session.settings_changed && restartable(s)}
		<!-- A secret, the instructions or the image's resources changed after this harness launched (IMM-2641). -->
		<p class="settings-note" role="status" data-testid="settings-note">
			<span>Project settings changed. Restart to apply.</span>
			<RestartSession {ctrl} {s} />
		</p>
	{/if}
	{#if s.session.status === 'failed'}
		<!-- A failed session never resumes (the server answers 409), so there is nothing to type into (IMM-2618). -->
		<p class="failed-note" role="status" data-testid="failed-note">
			This session failed and cannot take more messages. Its stream is above; start a new session to continue the work.
		</p>
	{:else if s.session.single_reply}
		<!-- The server refuses a message to a single-reply session (409): say so rather than offer a box that sends nowhere. A dispatched sub-agent never resumes (IMM-3108): its parent is the one to message. Static text: no role="status". -->
		{#if !s.session.parent_session_id}
			<p class="failed-note" data-testid="single-reply-note">This conversation takes one message.</p>
		{:else if s.session.status === 'running' || s.session.status === 'queued'}
			<p class="failed-note" data-testid="single-reply-note">This sub-agent is working on its task.</p>
		{:else}
			<p class="failed-note" data-testid="single-reply-note">This sub-agent has finished and can't be resumed. To follow up, message its parent session{parentTitle ? `, ${parentTitle}` : ''}.</p>
		{/if}
	{:else if reopenable(s)}
		<!-- A stopped session takes no message (the server answers 409): Resume reopens it from here (IMM-2641). -->
		<p class="resume-note" data-testid="resume-note">
			<span>This session was stopped.</span>
			<button type="button" class="resume" data-testid="resume-button" disabled={ctrl.reopening} onclick={ctrl.resume}>{ctrl.reopening ? 'Resuming…' : 'Resume'}</button>
		</p>
		{#if ctrl.resumeError}<p class="error" role="alert">{ctrl.resumeError}</p>{/if}
	{:else}
	{#if restarted(s)}
		<!-- Restart ends the harness; it relaunches on the next message, not at once (IMM-2641). -->
		<p class="restarted-note" role="status" data-testid="restarted-note">{RESTARTED_NOTE}</p>
	{/if}
	<Composer
		action={compact && turnRunning && ctrl.followUp.trim() === '' ? stopButton : undefined}
		inline
		label="Follow-up"
		bind:value={ctrl.followUp}
		disabled={!ctrl.followOpen}
		onkeydown={(e) => enterToSend(e, ctrl.canFollowUp, ctrl.sendFollowUp)}
		attachLocked={ctrl.sending}
		placeholder={composerPlaceholder(s)}
		tray={ctrl.followTray}
		inputSupport={ctrl.followInputSupport}
		actionLabel={ctrl.sending ? 'Sending…' : 'Send'}
		onaction={ctrl.sendFollowUp}
		actionDisabled={!ctrl.canFollowUp}
		showOptions={ctrl.followOpen || compact}
		ring={compact ? (percent === null ? null : Math.min(percent, 100) / 100) : undefined}
		mentionCandidates={candidates}
		mentionError={people?.membersError ? "Couldn't load project members" : ''}
		bind:mentioned={ctrl.followMentions}
		onmentionopen={people ? () => people.ensureMembers() : undefined}
		bind:optionsOpen
		optionsInvalid={!!(ctrl.followOptionErrors.temperature || ctrl.followOptionErrors.output_schema)}
	>
		{#snippet options()}
			{#if compact}{@render tools()}{/if}
			{#if ctrl.followOpen}
			<div class="optbody">
				<label class="field">
					<span>Temperature (optional)</span>
					<input type="text" inputmode="decimal" bind:value={ctrl.followTemperature} disabled={!!ctrl.followTemperatureRefusal} placeholder="Provider default" aria-label="Temperature" aria-invalid={ctrl.followOptionErrors.temperature ? 'true' : undefined} />
					{#if ctrl.followOptionErrors.temperature}<small class="error" role="alert">{ctrl.followOptionErrors.temperature}</small>{/if}
					{#if ctrl.followTemperatureRefusal}<small class="dim" data-testid="temperature-refusal">{ctrl.followTemperatureRefusal}</small>{:else}<small class="dim">0 to 2 on Ollama and OpenAI-compatible providers. Leave empty for the provider's default.</small>{/if}
				</label>
				<label class="field">
					<span>Output schema (optional)</span>
					<textarea bind:value={ctrl.followSchema} rows="5" spellcheck="false" placeholder={'{"type": "object", "properties": {}}'} aria-label="Output schema" aria-invalid={ctrl.followOptionErrors.output_schema ? 'true' : undefined}></textarea>
					{#if ctrl.followOptionErrors.output_schema}<small class="error" role="alert">{ctrl.followOptionErrors.output_schema}</small>{/if}
					<small class="dim">A JSON Schema object the reply must match. Leave empty for an ordinary reply.</small>
				</label>
			</div>
			{/if}
		{/snippet}
	</Composer>
	{/if}
	{#if compact && !composerShown}
		<!-- Nothing to type into (stopped, failed, one reply), so the controls have no composer to fold into: one button opens them here. -->
		<div class="fallback">
			<button type="button" class="tool" aria-expanded={toolsOpen} aria-controls="follow-tools" aria-label="Session controls" onclick={() => (toolsOpen = !toolsOpen)}>Controls</button>
			<div id="follow-tools" hidden={!toolsOpen}>{@render tools()}</div>
		</div>
	{/if}
	{#if ctrl.followError}<p class="error" role="alert">{ctrl.followError}</p>{/if}
</div>

<style>
	.field {
		display: grid;
		gap: 0.25rem;
		font-size: 0.9rem;
	}

	.field > span {
		font-weight: 600;
	}

	input,
	textarea {
		font: inherit;
		color: inherit;
		width: 100%;
		resize: vertical;
		box-sizing: border-box;
	}

	.dim {
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.error {
		color: var(--red);
	}

	.settings-note,
	.restarted-note,
	.resume-note {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem 0.75rem;
		margin: 0;
		padding: 0.4rem 0.2rem;
		font-size: var(--text-s, 0.85rem);
	}

	.resume {
		font: inherit;
		padding: 0.4rem 0.8rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.resume[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.failed-note {
		margin: 0;
		padding: 0.4rem 0.2rem;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	/* Stays in reach at the bottom of the viewport while the stream scrolls (IMM-2402). */
	.follow {
		position: sticky;
		bottom: 0;
		z-index: 1;
		display: grid;
		gap: 0.5rem;
		background: var(--page);
		padding: 0.5rem 0 max(0.5rem, env(safe-area-inset-bottom));
		border-top: 1px solid var(--divider);
	}

	/* The model and image links (IMM-2790, in the status row since IMM-2868): the box has no box of its own, so the two
	   links are items of the row and clip with their ellipsis, and a confirmation can take a line below it. */
	.links {
		display: contents;
	}

	.tools {
		display: grid;
		gap: 0.5rem;
		padding-bottom: 0.5rem;
	}

	.tool-row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.25rem 0.5rem;
	}

	.tool-row:empty {
		display: none;
	}

	.tool-state {
		margin: 0;
		font-weight: 600;
	}

	.tool {
		min-height: var(--touch, 44px);
		padding: 0 0.75rem;
		font: inherit;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.optbody {
		display: grid;
		gap: 0.75rem;
	}

	small {
		font-size: var(--text-s, 0.85rem);
	}

	input[inputmode="decimal"] {
		max-width: 12rem;
	}

	/* A phone: the composer stays reachable. It scrolls inside itself when the options (or the keyboard shrinking
	   the viewport, interactive-widget=resizes-content) leave it taller than most of the screen, so the stream
	   keeps a strip above it; fields are 16px so iOS does not zoom on focus; every control is a touch target. */
	@media (max-width: 640px) {
		.follow {
			max-height: 60dvh;
			overflow-y: auto;
			overscroll-behavior: contain;
		}

		.resume {
			min-height: var(--touch, 44px);
			flex: 1 1 auto;
		}

		textarea,
		input {
			font-size: 1rem;
		}

		input {
			min-height: var(--touch, 44px);
		}

		input[inputmode='decimal'] {
			max-width: none;
		}
	}
</style>
