<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import type { SideMenuItem } from '@andrewmyhre/web-base-ui';
	import { listProjects, type Project } from '$lib/api';
	import { buildEntries, filterEntries, MAX_ROWS, KIND_LABELS, stateGlyph, type PaletteEntry } from '$lib/commandPalette';
	import { orgSelection } from '$lib/orgSelection.svelte';
	import { SESSION_STATE_LABELS, type DashboardSession } from '$lib/sessions';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { isSharedPersonal } from '$lib/orgLabel';

	/**
	 * The "Go to" palette (IMM-2800, nav-review B1): a modal sheet with one filtered list of sessions (every
	 * organization), projects, organizations and pages. A combobox over a listbox: focus stays in the input and
	 * `aria-activedescendant` names the highlighted row, so a screen reader follows the arrow keys and the phone
	 * keyboard's dictation key fills the same input. Choosing a row selects its organization (so the person need not
	 * switch first), then navigates and closes. Escape or a tap on the dim area closes and `onclose(true)` asks the
	 * host to give focus back to what opened it.
	 */
	let {
		sessions,
		pages,
		me,
		onclose
	}: {
		/** The shared sessions list, every organization the caller is in. */
		sessions: readonly DashboardSession[];
		/** The side menu's entries (menuItems), so the pages are the menu's. */
		pages: readonly SideMenuItem[];
		me: { id: string } | null;
		onclose: (refocus: boolean) => void;
	} = $props();

	const uid = $props.id();
	let query = $state('');
	let active = $state(0);
	let input = $state<HTMLInputElement | undefined>();
	let closeButton = $state<HTMLButtonElement | undefined>();
	let root = $state<HTMLElement | undefined>();
	let listbox = $state<HTMLElement | undefined>();

	let projects = $state<Project[]>([]);
	let projectsFailed = $state(false);
	let projectsLoading = $state(true);
	onMount(() => {
		let gone = false;
		listProjects()
			.then((p) => {
				if (!gone) projects = p;
			})
			.catch(() => {
				if (!gone) projectsFailed = true;
			})
			.finally(() => {
				if (!gone) projectsLoading = false;
			});
		if (root && typeof root.showPopover === 'function' && !root.matches(':popover-open')) root.showPopover();
		input?.focus();
		return () => (gone = true);
	});

	const organizations = $derived(orgSelection.organizations);
	$effect(() => {
		userDirectory.want(organizations.filter((o) => isSharedPersonal(o, orgSelection.userID)).map((o) => o.created_by!));
	});
	const all = $derived(
		buildEntries({
			sessions,
			projects,
			organizations,
			pages,
			userID: me?.id ?? null,
			ownerName: (s) => userDirectory.label(s)
		})
	);
	// At most MAX_ROWS rows are drawn (a long project list is not a long DOM); the status line says how many more match.
	const matched = $derived(filterEntries(all, query));
	const shown = $derived(matched.slice(0, MAX_ROWS));
	// A new query starts at the top again; the clamp covers the list shrinking under the highlight.
	$effect(() => {
		void query;
		active = 0;
	});
	const at = $derived(Math.min(active, Math.max(0, shown.length - 1)));
	const optionID = (i: number) => `${uid}-opt-${i}`;

	$effect(() => {
		const el = listbox?.children[at] as HTMLElement | undefined;
		if (el && typeof el.scrollIntoView === 'function') el.scrollIntoView({ block: 'nearest' });
	});

	function choose(e: PaletteEntry) {
		// The organization first, so the page the link opens reads it (orgSelection.select clears the organization filters
		// the way the switcher does).
		if (e.organizationID) orgSelection.select(e.organizationID);
		onclose(false);
		void goto(e.href, { noScroll: true });
	}

	function onKey(ev: KeyboardEvent) {
		// An IME composition owns Escape, the arrows and Enter (keyCode 229 on browsers that report no isComposing).
		if (ev.isComposing || ev.keyCode === 229) return;
		if (ev.key === 'Escape') {
			ev.preventDefault();
			ev.stopPropagation();
			onclose(true);
		} else if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
			ev.preventDefault();
			if (shown.length === 0) return;
			active = (at + (ev.key === 'ArrowDown' ? 1 : shown.length - 1)) % shown.length;
		} else if (ev.key === 'Enter') {
			if (ev.target === closeButton) return;
			ev.preventDefault();
			const e = shown[at];
			if (e) choose(e);
		} else if (ev.key === 'Tab') {
			// Modal: Tab moves between the input and Close only.
			ev.preventDefault();
			(document.activeElement === input ? closeButton : input)?.focus();
		}
	}

	function onRootClick(ev: MouseEvent) {
		if (ev.target === root) onclose(true);
	}

	const status = $derived(
		matched.length === 0
			? 'No matches'
			: matched.length > shown.length
				? `Showing the first ${shown.length} of ${matched.length} results. Keep typing to narrow them.`
				: `${shown.length} ${shown.length === 1 ? 'result' : 'results'}`
	);
</script>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions, a11y_click_events_have_key_events -->
<div class="palette" popover="manual" role="dialog" aria-modal="true" aria-label="Go to" tabindex="-1" bind:this={root} onkeydown={onKey} onclick={onRootClick}>
	<div class="palette-panel">
		<div class="palette-bar">
			<input
				bind:this={input}
				bind:value={query}
				class="palette-input"
				type="text"
				role="combobox"
				aria-label="Go to"
				aria-autocomplete="list"
				aria-expanded="true"
				aria-controls="{uid}-list"
				aria-activedescendant={shown.length > 0 ? optionID(at) : undefined}
				placeholder="Go to a session, project, organization or page"
				autocomplete="off"
				autocapitalize="off"
				autocorrect="off"
				spellcheck="false"
				enterkeyhint="go"
			/>
			<button type="button" class="palette-close" bind:this={closeButton} aria-label="Close" onclick={() => onclose(true)}>
				<svg viewBox="0 0 24 24" width="22" height="22" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true" focusable="false"><path d="M6 6l12 12M18 6L6 18" /></svg>
			</button>
		</div>
		<!-- Mouse down must not take focus from the input, or the highlight and the keyboard would part. -->
		<!-- svelte-ignore a11y_click_events_have_key_events -->
		<ul class="palette-list" id="{uid}-list" role="listbox" aria-label="Places" bind:this={listbox} onmousedown={(e) => e.preventDefault()}>
			{#each shown as e, i (e.key)}
				<li
					id={optionID(i)}
					class="palette-row"
					class:active={i === at}
					role="option"
					aria-selected={i === at}
					data-kind={e.kind}
					onclick={() => choose(e)}
					onpointermove={() => (active = i)}
				>
					{#if e.state}
						<span class="palette-glyph" data-state={e.state} aria-hidden="true">{stateGlyph(e.state)}</span>
					{/if}
					<span class="palette-main">
						<span class="palette-label">{e.label}</span>
						{#if e.detail}<span class="palette-detail">{e.detail}</span>{/if}
					</span>
					<span class="palette-kind">
						{#if e.recent}Most recent{:else if e.state}{SESSION_STATE_LABELS[e.state]}{:else}{KIND_LABELS[e.kind]}{/if}
					</span>
				</li>
			{/each}
		</ul>
		<p class="palette-status" role="status">
			{status}{#if projectsLoading}. Loading projects.{:else if projectsFailed}. Projects could not be loaded.{/if}
		</p>
	</div>
</div>

<style>
	/* A modal sheet in the top layer, the menu sheet's way: the dimmed area closes it. On a phone the panel is the width
	   of the screen under the status bar; wider, a centered column near the top. */
	.palette {
		position: fixed;
		inset: 0;
		width: 100%;
		height: 100%;
		max-width: none;
		max-height: none;
		margin: 0;
		padding: 0;
		border: 0;
		background: var(--scrim);
		color: inherit;
	}
	.palette-panel {
		display: flex;
		flex-direction: column;
		width: min(36rem, 100%);
		max-height: 100%;
		margin: 0 auto;
		padding: 0.5rem 0.5rem calc(0.5rem + env(safe-area-inset-bottom, 0px));
		background: var(--surface-raised);
		border: 1px solid var(--border);
		box-shadow: 0 6px 20px var(--shadow);
		box-sizing: border-box;
	}
	@media (min-width: 761px) {
		.palette-panel {
			max-height: min(32rem, 80dvh);
			margin-top: 12dvh;
			border-radius: var(--radius-xs);
		}
	}
	.palette-bar {
		display: flex;
		gap: 0.5rem;
	}
	.palette-input {
		flex: 1;
		min-width: 0;
		min-height: var(--touch, 44px);
		padding: 0 0.75rem;
		border: 1px solid var(--border);
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
	}
	.palette-close {
		display: flex;
		flex: none;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
	.palette-list {
		flex: 1;
		min-height: 0;
		margin: 0.5rem 0 0;
		padding: 0;
		list-style: none;
		overflow-y: auto;
		overscroll-behavior: contain;
	}
	.palette-row {
		display: flex;
		align-items: center;
		gap: 0.6rem;
		min-height: var(--touch, 44px);
		padding: 0.25rem 0.5rem;
		border-radius: var(--radius-xs);
		cursor: pointer;
	}
	.palette-row.active {
		outline: 2px solid var(--focus, currentColor);
		outline-offset: -2px;
		background: var(--surface);
	}
	.palette-glyph {
		flex: none;
		width: 1.25rem;
		text-align: center;
	}
	.palette-main {
		display: flex;
		flex: 1;
		min-width: 0;
		flex-direction: column;
	}
	.palette-label,
	.palette-detail {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.palette-detail {
		font-size: 0.8rem;
		opacity: 0.75;
	}
	.palette-kind {
		flex: none;
		font-size: 0.75rem;
		opacity: 0.75;
	}
	.palette-status {
		margin: 0.5rem 0.25rem 0;
		font-size: 0.8rem;
		opacity: 0.75;
	}
</style>
