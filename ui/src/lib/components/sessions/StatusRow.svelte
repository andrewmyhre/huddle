<script lang="ts">
	import type { SessionController } from './sessionController.svelte';
	import type { Snippet } from 'svelte';
	import PermissionModeControl from './PermissionModeControl.svelte';
	import { hasRunStatus } from '$lib/projectSessions';
	import { composerState, waitingFor, contextPercent, runningAgents, sessionProviderLabel, type Conv } from './sessionState';

	/**
	 * The comms area's one line (IMM-2490, merged with the status line by IMM-2586). On the left, `lead`: the live
	 * status text and Stop (or why the composer takes nothing). On the right, the icons: the permission mode (Auto),
	 * how full the context is, the filters, and how many agents are running. The model and the image it runs are in the
	 * context button's title and its dialog, not in the row. One line at every width; the lead is what gives way.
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
		lead,
		names,
		goal
	}: {
		ctrl: SessionController;
		s: Conv;
		/** Whether the filter dialog is open, for the glyph's aria-expanded. */
		filtersOpen?: boolean;
		/** The display settings could not be read: the glyph carries a mark (IMM-2490). */
		filtersFailed?: boolean;
		/** Opens the filter dialog; gets the glyph, which takes focus back on close. Absent, there is no glyph. */
		onfilters?: (opener: HTMLElement) => void;
		/** Whether the agents dialog is open, for the count's aria-expanded (IMM-2491). */
		agentsOpen?: boolean;
		/** Opens the agents dialog; gets the count, which takes focus back on close. Absent, the count is plain text. */
		onagents?: (opener: HTMLElement) => void;
		/** Whether the context dialog is open, for the indicator's aria-expanded (IMM-2491). */
		contextOpen?: boolean;
		/** Opens the context dialog (detail and Compact); gets the indicator. Absent, the fill is plain text. */
		oncontext?: (opener: HTMLElement) => void;
		/** The left side: the live status line with Stop (IMM-2575, IMM-2578). */
		lead?: Snippet;
		/** The model and image links (IMM-2868): between the lead and the icons, truncating before anything else gives way. */
		names?: Snippet;
		/** The session goal's button (IMM-3068): beside the permission mode button, the same row and size. */
		goal?: Snippet;
	} = $props();

	const fill = $derived(s.session.context);
	const percent = $derived(fill ? contextPercent(fill.used_tokens, fill.window_tokens) : null);
	const agents = $derived(runningAgents(s.view));
	// Why the composer takes no message now, in one word (IMM-2490): the old explanation lines' replacement.
	// Something waits for the owner: on a phone the filters and agents icons give their room to the status text.
	const waiting = $derived(waitingFor(s.view).total > 0);
	const composerWord = $derived(composerState(s, ctrl.stopping));
</script>

<div class="status-row" class:waiting={waiting} data-testid="status-row">
	<div class="lead" data-testid="status-lead">
		{@render lead?.()}
		{#if composerWord}<span class="item state" data-testid="composer-state">{composerWord}</span>{/if}
	</div>
	{@render names?.()}
	<div class="icons" data-testid="status-icons">
	{@render goal?.()}
	<PermissionModeControl
		mode={s.session.permission_mode}
		locked={s.session.permission_mode_locked ?? false}
		capped={s.session.permission_mode_capped ?? false}
		title={s.session.title}
		toggle={hasRunStatus(s.session.status)}
		onset={ctrl.setPermissionMode} />
	{#snippet contextFill()}
		{#if fill && percent !== null}
			<span class="fillbox" data-testid="context-fill"
				><span class="visually-hidden">{'Context used: '}</span>{percent}%{s.session.compacting ? ', compacting…' : ''}
				<!-- The percentage says it; the bar is for the eye only, so the fill is announced once. -->
				<meter min="0" max="1" high="0.8" value={Math.min(fill.fraction, 1)} aria-hidden="true"></meter></span
			>
		{:else if s.session.compacting}
			<span class="fillbox" data-testid="context-fill">compacting…</span>
		{/if}
	{/snippet}
	<!-- The indicator opens the context's detail and Compact (IMM-2491). With no reading yet it says Context, so
	     Compact stays reachable. -->
	{#if oncontext}
		<button
			type="button"
			class="item context opens"
			data-testid="context-button"
			title={`Context: details and Compact · ${sessionProviderLabel(ctrl.subscriptions, s.session)} · ${s.session.model}`}
			aria-haspopup="dialog"
			aria-expanded={contextOpen}
			onclick={(e) => oncontext(e.currentTarget)}
			>{#if (fill && percent !== null) || s.session.compacting}{@render contextFill()}{:else}Context{/if}</button
		>
	{:else if (fill && percent !== null) || s.session.compacting}
		<span class="item context">{@render contextFill()}</span>
	{/if}
	{#if onfilters}
	<button
		type="button"
		class="item glyph"
		aria-label={filtersFailed ? 'Filters (your display settings could not be loaded)' : 'Filters'}
		aria-haspopup="dialog"
		aria-expanded={filtersOpen}
		title={filtersFailed ? 'Filters: your display settings could not be loaded' : 'Filters'}
		class:failed={filtersFailed}
		onclick={(e) => onfilters(e.currentTarget)}
	>
		<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" focusable="false"><path d="M3 5h18l-7 8v6l-4 2v-8z" /></svg>
		{#if filtersFailed}<span class="mark" aria-hidden="true" data-testid="filters-failed">!</span>{/if}
	</button>
	{/if}
	{#snippet agentsCount()}
		<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" focusable="false"
			><circle cx="9" cy="8" r="3.2" /><path d="M3 20c0-3.3 2.7-6 6-6s6 2.7 6 6" /><path d="M16 5.2a3 3 0 0 1 0 5.6M18 14.4c1.8.9 3 2.9 3 5.6" /></svg
		><span class="count">{agents}</span><span class="visually-hidden">{` ${agents === 1 ? 'agent' : 'agents'} running`}</span>
	{/snippet}
	<!-- The count opens the agent tree (IMM-2491); its name is what it shows, "2 agents running". -->
	{#if onagents}
		<button
			type="button"
			class="item agents opens"
			data-testid="agents-running"
			title="Agents running: show the agents"
			aria-haspopup="dialog"
			aria-expanded={agentsOpen}
			onclick={(e) => onagents(e.currentTarget)}>{@render agentsCount()}</button
		>
	{:else}
		<span class="item agents" data-testid="agents-running" title="Agents running">{@render agentsCount()}</span>
	{/if}
	</div>
</div>

<style>
	.status-row {
		display: flex;
		align-items: center;
		gap: 0.25rem 0.5rem;
		min-width: 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	/* The status text and Stop: they take what the icons leave, and the text clips inside. */
	.lead {
		display: flex;
		flex: 1 1 0;
		align-items: center;
		min-width: 0;
		overflow: hidden;
	}

	.lead > :global(*) {
		flex: 1 1 auto;
	}

	.icons {
		display: flex;
		flex: none;
		align-items: center;
		gap: 0.25rem 0.5rem;
	}

	.item {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		min-width: 0;
		white-space: nowrap;
	}

	meter {
		width: 3.5rem;
	}

	.fillbox {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
	}

	svg {
		flex: none;
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.glyph {
		justify-content: center;
		min-width: 2rem;
		min-height: 2rem;
		padding: 0;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.state {
		font-weight: 600;
		color: var(--ink, inherit);
	}

	.glyph {
		position: relative;
	}

	.glyph.failed {
		color: var(--red);
		border-color: currentColor;
	}

	.mark {
		position: absolute;
		top: -0.35rem;
		right: -0.35rem;
		min-width: 1rem;
		height: 1rem;
		border-radius: 999px;
		background: var(--red-solid);
		color: var(--text-on-red);
		font-size: 0.7rem;
		font-weight: 700;
		line-height: 1rem;
		text-align: center;
	}

	/* The count as a button: bordered like the glyph, so it reads as one. */
	.opens {
		min-height: 2rem;
		padding: 0 0.5rem;
		font: inherit;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.count {
		font-variant-numeric: tabular-nums;
		font-weight: 600;
	}

	/* A phone: the glyph is a touch target; the row stays one line (IMM-2574, IMM-2586). */
	@media (max-width: 640px) {
		.glyph,
		.opens {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}

		.status-row {
			flex-wrap: nowrap;
		}

		/* The lead gives way before the names do. */
		.lead:has(> *) {
			min-width: 0;
		}

		/* Each name keeps a floor, so a running turn with Stop leaves them readable; the lead gives way first. */
		.status-row :global(.change) {
			min-width: 4rem;
		}

		/* A confirmation or a note from the model and image links is the one thing that may take a line of its own. */
		.status-row:has(:global(.links > .confirm), :global(.links > .note)) {
			flex-wrap: wrap;
		}

		/* Room for the status text: the bar goes (the percentage stays), and the icon buttons give up padding. */
		meter {
			display: none;
		}

		.opens {
			padding: 0 0.35rem;
		}

		/* The goal button makes the icons wider: at 320px they wrap onto a second line, end-aligned, rather than push the row out. */
		.icons {
			flex: 0 1 auto;
			flex-wrap: wrap;
			justify-content: flex-end;
			gap: 0.1rem;
		}

		.status-row.waiting .glyph,
		.status-row.waiting .agents {
			display: none;
		}
	}
</style>
