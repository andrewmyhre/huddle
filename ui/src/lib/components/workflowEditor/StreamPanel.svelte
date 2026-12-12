<script lang="ts" module>
	/** IMM-3214: the smallest the panel may be resized to, in px. */
	export const STREAM_MIN_W = 288;
	export const STREAM_MIN_H = 192;
	/** IMM-3214: the gap the panel keeps from the edges of the area it floats in, in px. */
	export const STREAM_EDGE = 12;
	/** IMM-3214: one arrow key press on the resize handle, in px. */
	export const STREAM_KEY_STEP = 24;
</script>

<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { heldPermissions, heldQuestions, sessionStream } from '$lib/agentEvent';
	import { visibleEntries, withToolSummary } from '$lib/displayFilter';
	import { foldToolCalls } from '$lib/foldToolCalls';
	import { staleRequests, staleToolCalls } from '$lib/staleRequests';
	import { sessionHref } from '$lib/sessions';
	import { inertOutside } from '$lib/inertOutside';
	import SessionStream from '$lib/components/SessionStream.svelte';
	import StreamStatus from '$lib/components/sessions/StreamStatus.svelte';
	import { SessionController } from '$lib/components/sessions/sessionController.svelte';
	import { live, shownMessages, statusLabel } from '$lib/components/sessions/sessionState';
	import type { RunnableProject } from '$lib/components/RunWorkflowDialog.svelte';

	/**
	 * IMM-3214: a step's agent stream in the workflow editor, floating over the graph (bottom-right, resizable from its
	 * top-left corner) or, on a phone, a full-screen sheet. It shows the step's session read-only: the stream as the
	 * session page draws it (SessionStream, read-only: an attachment's menu only opens, and a held prompt or question says to
	 * answer it in Sessions) and its status, with "Open in Sessions" for the rest. Not SessionThread: that
	 * is page-sized (it follows the window's scroll and takes over the phone's page bar) and brings the follow-up box,
	 * and a message typed here would steer an agent the workflow engine is driving.
	 *
	 * One SessionController at a time: it is made per session id in an effect whose cleanup destroys it (closing its
	 * EventSource and timers) before the next is made, and on unmount.
	 */
	let {
		sessionID,
		stepName,
		project,
		organization,
		phone = false,
		above,
		onclose
	}: {
		/** The step execution's session. */
		sessionID: string;
		/** The step's name, for the header. */
		stepName: string;
		/** The project the run, and so the session, is in. */
		project: RunnableProject;
		/** The organization's slug: the Huddle-Organization header of the session's reads. */
		organization: string;
		/** A phone: a full-screen sheet, not resizable. */
		phone?: boolean;
		/** What the panel stays below (the editor's floating toolbar and inputs, in the same area), so it never covers them. */
		above?: HTMLElement;
		onclose: () => void;
	} = $props();

	let ctrl = $state<SessionController | null>(null);
	$effect(() => {
		const id = sessionID;
		const pid = project.id;
		const org = organization;
		const c = untrack(() => new SessionController(pid, org));
		ctrl = c;
		void c.sync(id);
		return () => {
			c.destroy();
			if (untrack(() => ctrl) === c) ctrl = null;
		};
	});

	const s = $derived(ctrl?.session ?? null);
	const stale = $derived.by(() => {
		if (!s) return { requests: new Map<string, string>(), calls: new Map<string, string>() };
		const ctx = { view: s.view, live: live(s), loaded: s.loaded, gone: s.gone, windowStart: s.windowStart };
		return { requests: staleRequests(s.events, ctx), calls: staleToolCalls(s.events, ctx) };
	});
	// The same entries the session page shows with the default filters (SessionThread), folded the same way.
	const entries = $derived.by(() => {
		if (!s) return [];
		const all = sessionStream(shownMessages(s.messages, s.events, s.hasOlder), s.events, live(s));
		const held = new Set(heldPermissions(s.view).keys());
		return foldToolCalls(withToolSummary(all, visibleEntries(all, null, held), null), stale);
	});
	const href = $derived(sessionHref(sessionID));
	const status = $derived(s ? statusLabel(s.session.status) : ctrl?.openError ? 'Unavailable' : 'Loading');

	// ---- Focus: into the panel on open and on each switch; Esc inside closes it. The page puts focus back. A phone's
	// sheet is modal: the page behind it is inert while it is open. ----
	let heading: HTMLElement | undefined = $state();
	$effect(() => {
		void sessionID;
		void tick().then(() => heading?.focus({ preventScroll: true }));
	});
	$effect(() => {
		if (!phone || !panel) return;
		return inertOutside(panel);
	});
	function keydown(e: KeyboardEvent) {
		if (e.key !== 'Escape' || e.defaultPrevented) return;
		e.preventDefault();
		e.stopPropagation();
		onclose();
	}

	// ---- Follow the newest entry while the reader is at the bottom. ----
	let body: HTMLElement | undefined = $state();
	let pinned = true;
	function scrolled() {
		if (body) pinned = body.scrollHeight - body.scrollTop - body.clientHeight < 32;
	}
	$effect(() => {
		void entries.length;
		void sessionID;
		void tick().then(() => {
			if (pinned && body) body.scrollTop = body.scrollHeight;
		});
	});
	$effect(() => {
		void sessionID;
		pinned = true;
	});

	// ---- Size (desktop): null is the CSS default; a resize sets both, clamped to the area the panel floats in. ----
	let panel: HTMLElement | undefined = $state();
	let size = $state<{ w: number; h: number } | null>(null);
	/** How far down the area `above` reaches, in px: the panel's top edge stays below it. */
	let reserve = $state(0);
	function measure() {
		const area = panel?.offsetParent as HTMLElement | null;
		reserve = above && area ? Math.max(0, Math.round(above.getBoundingClientRect().bottom - area.getBoundingClientRect().top)) : 0;
	}
	function bounds(): { w: number; h: number } {
		const area = panel?.offsetParent as HTMLElement | null;
		const w = area?.clientWidth || window.innerWidth;
		const h = area?.clientHeight || window.innerHeight;
		return { w: Math.max(STREAM_MIN_W, w - 2 * STREAM_EDGE), h: Math.max(STREAM_MIN_H, h - reserve - 2 * STREAM_EDGE) };
	}
	/** The tallest the panel may be (desktop): the area below `above`; null before it is measured. */
	let maxH = $state<number | null>(null);
	function clamp(w: number, h: number) {
		const max = bounds();
		return { w: Math.round(Math.min(max.w, Math.max(STREAM_MIN_W, w))), h: Math.round(Math.min(max.h, Math.max(STREAM_MIN_H, h))) };
	}
	let drag: { x: number; y: number; w: number; h: number; id: number } | null = null;
	function grab(e: PointerEvent) {
		if (!panel || e.button !== 0) return;
		e.preventDefault();
		const r = panel.getBoundingClientRect();
		drag = { x: e.clientX, y: e.clientY, w: r.width, h: r.height, id: e.pointerId };
		(e.currentTarget as HTMLElement).setPointerCapture?.(e.pointerId);
	}
	function pull(e: PointerEvent) {
		if (!drag || e.pointerId !== drag.id) return;
		// The button came up where no pointerup reached the grip: the drag is over.
		if (!(e.buttons & 1)) {
			drag = null;
			return;
		}
		// Anchored bottom-right, so pulling the top-left corner up and left grows it.
		size = clamp(drag.w - (e.clientX - drag.x), drag.h - (e.clientY - drag.y));
	}
	function release(e: PointerEvent) {
		if (drag && e.pointerId === drag.id) drag = null;
	}
	function resizeKey(e: KeyboardEvent) {
		const d = { ArrowLeft: [1, 0], ArrowRight: [-1, 0], ArrowUp: [0, 1], ArrowDown: [0, -1] }[e.key];
		if (!d || !panel) return;
		e.preventDefault();
		const r = panel.getBoundingClientRect();
		size = clamp((size?.w ?? r.width) + d[0] * STREAM_KEY_STEP, (size?.h ?? r.height) + d[1] * STREAM_KEY_STEP);
	}
	// A smaller window, or the floating panel above growing, keeps a resized panel inside the room it has.
	function refit() {
		measure();
		maxH = panel?.offsetParent ? bounds().h : null;
		if (size) size = clamp(size.w, size.h);
	}
	$effect(() => {
		if (phone || !panel) return;
		const area = panel.offsetParent;
		untrack(refit);
		const ro = typeof ResizeObserver === 'undefined' ? undefined : new ResizeObserver(() => refit());
		if (above) ro?.observe(above);
		if (area) ro?.observe(area);
		return () => ro?.disconnect();
	});
</script>

<svelte:window onresize={refit} />

<div
	class="stream-panel"
	class:sheet={phone}
	bind:this={panel}
	role="dialog"
	tabindex="-1"
	aria-modal={phone ? 'true' : undefined}
	aria-labelledby="stream-panel-title"
	data-testid="stream-panel"
	data-session-id={sessionID}
	style:width={!phone && size ? `${size.w}px` : undefined}
	style:height={!phone && size ? `${size.h}px` : undefined}
	style:max-height={!phone && maxH !== null ? `${maxH}px` : undefined}
	onkeydown={keydown}>
	{#if !phone}
		<!-- IMM-3214: the resize handle, top-left (the panel is anchored bottom-right). Arrow keys resize it too. -->
		<button
			type="button"
			class="grip"
			aria-label="Resize the agent stream (arrow keys)"
			title="Drag to resize"
			data-testid="stream-panel-resize"
			onpointerdown={grab}
			onpointermove={pull}
			onpointerup={release}
			onpointercancel={release}
			onlostpointercapture={release}
			onkeydown={resizeKey}>
			<svg viewBox="0 0 10 10" width="10" height="10" aria-hidden="true"><path d="M1 9V1h8M1 5V1h4" fill="none" stroke="currentColor" stroke-width="1.4" /></svg>
		</button>
	{/if}
	<header class="head">
		<h2 id="stream-panel-title" tabindex="-1" bind:this={heading}>
			<span class="kicker">Agent stream</span>
			<span class="name">{stepName}</span>
		</h2>
		<span class="status" data-testid="stream-panel-status" data-status={s?.session.status ?? ''}>{status}</span>
		<a class="out" {href} target="_blank" rel="noopener">Open in Sessions</a>
		<button type="button" class="close" onclick={onclose}>Close</button>
	</header>
	<div class="body" bind:this={body} onscroll={scrolled} data-testid="stream-panel-body">
		{#if ctrl?.openError}
			<p class="error" role="alert" data-testid="stream-panel-error">{ctrl.openError.message} <a {href} target="_blank" rel="noopener">Open in Sessions</a></p>
		{:else if !s}
			<p class="dim" role="status">Loading the session…</p>
		{:else}
			{#if s.error}<p class="error" role="alert">{s.error}</p>{/if}
			{#if s.hasOlder}
				<div class="older">
					{#if s.olderError}<span role="alert">{s.olderError}</span>{/if}
					<button type="button" disabled={s.loadingOlder} onclick={() => void ctrl?.loadOlder()}>{s.loadingOlder ? 'Loading earlier history…' : 'Load earlier history'}</button>
				</div>
			{/if}
			{#if s.loaded && entries.length === 0}<p class="dim">Nothing from the agent yet.</p>{/if}
			<!-- Read-only (IMM-3214): no answer handlers and `readonly`, so an attachment's menu only opens, and a held prompt or
			     question shows no controls, only "answer in Sessions". -->
			<SessionStream {entries} pending={heldPermissions(s.view)} stale={stale.requests} pendingQuestions={heldQuestions(s.view)} projectFiles={{ projectID: project.id, organization, slug: project.slug, sessionID }} readonly answerHref={href} />
			<StreamStatus {s} readonly {href} />
		{/if}
	</div>
</div>

<style>
	/* IMM-3214: floats over the graph's bottom-right corner, styled like the editor's floating inputs panel (IMM-3209). Short
	   by default, so the graph above it stays in view; never taller than the room below the floating panel (max-height,
	   set when measured). */
	.stream-panel {
		position: absolute;
		right: 1.25rem;
		bottom: 0.75rem;
		z-index: 11;
		display: flex;
		flex-direction: column;
		width: min(32rem, calc(100% - 1.75rem));
		height: min(28rem, 45%);
		min-width: min(18rem, calc(100% - 1.5rem));
		min-height: min(12rem, calc(100% - 1.5rem));
		max-width: calc(100% - 1.5rem);
		max-height: calc(100% - 1.5rem);
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 2px 12px var(--shadow);
		overflow: hidden;
	}

	/* IMM-3214 (owner 2026-12-11): a phone shows it as a full-screen sheet. */
	.stream-panel.sheet {
		position: fixed;
		inset: 0;
		z-index: 60;
		width: auto;
		height: auto;
		min-width: 0;
		min-height: 0;
		max-width: none;
		max-height: none;
		border: 0;
		border-radius: 0;
		box-shadow: none;
		background: var(--page);
	}

	.grip {
		position: absolute;
		top: 0;
		left: 0;
		z-index: 1;
		display: grid;
		place-items: center;
		width: 1.25rem;
		height: 1.25rem;
		padding: 0;
		border: 0;
		background: transparent;
		color: var(--ink-dim);
		cursor: nwse-resize;
		touch-action: none;
	}

	.grip:hover,
	.grip:focus-visible {
		color: var(--ink);
	}

	.head {
		flex: none;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.1875rem var(--space-s);
		padding: var(--space-xxs) 0.375rem var(--space-xxs) 1rem;
		border-bottom: 1px solid var(--divider);
	}

	.sheet .head {
		padding: 0.375rem 0.5625rem;
	}

	h2 {
		flex: 1 1 8rem;
		display: flex;
		flex-direction: column;
		min-width: 0;
		margin: 0;
		font-size: 0.8125rem;
		line-height: 1.25;
	}

	.kicker {
		font-size: var(--text-s);
		font-weight: normal;
		color: var(--ink-dim);
	}

	.name {
		overflow-wrap: anywhere;
	}

	.status {
		font-size: var(--text-s);
		color: var(--ink-dim);
		text-transform: capitalize;
	}

	.status[data-status='running'],
	.status[data-status='queued'] {
		color: var(--tone-blue);
	}

	.status[data-status='failed'] {
		color: var(--red);
	}

	.out {
		font-size: var(--text-s);
		color: var(--accent-text);
		text-decoration: underline;
	}

	.close,
	.older button {
		min-height: 1.75rem;
		padding: 0.125rem 0.375rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		color: var(--ink);
		font: inherit;
		cursor: pointer;
	}

	.sheet .close {
		min-height: var(--touch, 44px);
		padding: 0 0.625rem;
	}

	.close:hover,
	.close:focus-visible,
	.older button:hover,
	.older button:focus-visible {
		background: var(--hover);
	}

	.body {
		flex: 1 1 auto;
		min-height: 0;
		overflow: auto;
		padding: 0.375rem 0.5625rem;
		overscroll-behavior: contain;
	}

	.older {
		display: flex;
		flex-wrap: wrap;
		justify-content: center;
		gap: 0.375rem;
		padding-bottom: 0.375rem;
		font-size: var(--text-s);
	}

	.dim {
		margin: 0.375rem 0;
		color: var(--ink-dim);
	}

	.error {
		margin: 0.375rem 0;
		color: var(--red);
		overflow-wrap: anywhere;
	}

	.error a {
		color: var(--accent-text);
		text-decoration: underline;
	}
</style>
