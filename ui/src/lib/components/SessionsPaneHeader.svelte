<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { CHIPS, STATE_LABELS, UPDATED_WINDOWS, type Chip } from '$lib/activity';
	import type { Tuple, TupleField } from '$lib/activityTuples';
	import { rowReason, type BulkPermissions, type RowOutcome } from '$lib/bulkActions';
	import { MenuButton } from '$lib/menuButton.svelte';
	import { SESSION_SORTS, SESSION_SORT_LABELS, type SessionSort } from '$lib/sessionSort';
	import { sessionSort } from '$lib/sessionSortState.svelte';
	import { activeCount, changeOf, filterChoices, tuplesOf, withListFilters, type ListScope, type ListFilters, type OrgChoice } from '$lib/sessionFilters';
	import { ROW_FIELDS, ROW_FIELD_LABELS, sessionViewOptions } from '$lib/sessionViewOptions.svelte';
	import type { SessionSelection } from '$lib/sessionSelection.svelte';
	import { newSessionHref, type DashboardSession } from '$lib/sessions';
	import { newSessionAsk } from '$lib/sessionsStore.svelte';
	import type { ProjectWorkflow, WorkflowRunDetail } from '$lib/api/workflowRuns';
	import { projectWorkflowsHref } from '$lib/routing';
	import RunWorkflowDialog, { type RunnableProject } from '$lib/components/RunWorkflowDialog.svelte';
	import WorkflowRunForm from '$lib/components/WorkflowRunForm.svelte';
	import BulkActions from '$lib/components/BulkActions.svelte';
	import TupleFilter, { type ValueOption } from '$lib/components/TupleFilter.svelte';

	/**
	 * The header of the sessions pane (IMM-2943, step F of IMM-2937): `Search...`, the filter button with its panel, the
	 * view options menu, and the + New session button.
	 *
	 * - Search filters the list by name and details as you type. It is the URL's `q` (a replaced history entry per
	 *   keystroke, so Back does not step through letters).
	 * - The filter button shows a glyph and how many filters are in force, with an x that clears them. Clicking the
	 *   glyph or the count shows the panel (the old Sessions page's smart filter, TupleFilter: state, organization,
	 *   project, model, updated), and clicking again hides it. Each change is one history entry in the URL.
	 * - View options is a down-arrow menu: the sort (in the URL; the choice is also remembered per user as the default),
	 *   the details each row shows on its second line (remembered per user), and Select items, which puts a checkbox on
	 *   each row and shows the bar of bulk actions (BulkActions: Stop, Cancel turn and Delete, the per-session actions
	 *   that exist).
	 *
	 * It owns no filter state: the page parses the URL and hands `filters` and `sort` down.
	 */
	let {
		filters,
		sort,
		rows,
		shown,
		orgs,
		projects,
		multiOrg,
		counts,
		selection,
		perms,
		runnable = [],
		onbulkdone,
		onpanelchange
	}: {
		filters: ListFilters;
		/** The sort in force: the URL's, else the viewer's remembered one. */
		sort: SessionSort;
		/** Every listed session, before the search and filters (the panel's choices and counts come from it). */
		rows: readonly DashboardSession[];
		/** The sessions the search and filters let through (what select-all and the bulk actions act on). */
		shown: readonly DashboardSession[];
		orgs: readonly OrgChoice[];
		projects: readonly { id: string; name: string; slug: string; organization_id: string; organization_slug: string }[];
		/** Organization is a filter only where there are several. */
		multiOrg: boolean;
		/** The server's sessions per state under the other filters (IMM-2947), for the state menu; empty before they arrive. */
		counts?: Partial<Record<Chip, number>>;
		selection: SessionSelection;
		perms: BulkPermissions;
		/** The projects where the viewer holds Workflows: Run (IMM-3172). Any, and + is a menu with Run workflow; none, and it is the plain New session link. */
		runnable?: readonly RunnableProject[];
		/** After a bulk run, so the page reads the list again. */
		onbulkdone?: () => void;
		/** The filter panel opened or closed: the page reads the per-state counts only while it is open. */
		onpanelchange?: (open: boolean) => void;
	} = $props();

	const uid = $props.id();

	// ---- URL changes ----
	function go(change: Partial<ListFilters>, replace = false) {
		const to = withListFilters(page.url, filters, change);
		if (to === `${page.url.pathname}${page.url.search}`) return;
		void goto(to, { keepFocus: true, noScroll: true, replaceState: replace });
	}

	// ---- Search ----
	let text = $state(untrack(() => filters.search));
	let sent = untrack(() => filters.search);
	// The URL changed under the box (Back, a link): follow it, unless it is the change the box itself just made.
	$effect(() => {
		const s = filters.search;
		untrack(() => {
			if (s !== sent) {
				text = s;
				sent = s;
			}
		});
	});
	function onSearch(v: string) {
		text = v;
		sent = v;
		go({ search: v }, true);
	}

	// ---- Filters ----
	const choices = $derived(filterChoices(rows, orgs, projects));

	/** The id an organization or project value stands for: itself when it is an id, else the one thing called that slug. */
	function idOf<T extends { id: string; slug: string }>(value: string, list: readonly T[]): string {
		if (!value || list.some((x) => x.id === value)) return value;
		const hits = list.filter((x) => x.slug === value);
		return hits.length === 1 ? hits[0].id : value;
	}
	const orgID = $derived(idOf(filters.org, choices.orgs));
	const projectID = $derived(idOf(filters.project, choices.projects));
	// A slug a link carried shows as the thing it names: the panel's chips read names, and the choices are ids.
	const tuples = $derived(tuplesOf({ ...filters, org: orgID, project: projectID }));
	const count = $derived(activeCount(filters));
	let panelOpen = $state(false);
	const panelFields = $derived<TupleField[]>(multiOrg ? ['state', 'organization', 'project', 'model', 'updated'] : ['state', 'project', 'model', 'updated']);
	$effect(() => {
		const open = panelOpen;
		untrack(() => onpanelchange?.(open));
	});

	function chooseScope(scope: ListScope) {
		go({ scope });
	}

	function valuesFor(field: TupleField): ValueOption[] {
		switch (field) {
			case 'state':
				return [
					{ value: 'live', label: 'Live states' },
					{ value: 'all', label: 'Any state' },
					// The counts are the server's, over every session the scope reads (stopped history included), not the rows held.
					...CHIPS.map((c) => ({ value: c, label: STATE_LABELS[c], hint: counts?.[c] ? String(counts[c]) : undefined })),
					{ value: 'none', label: 'No state' }
				];
			case 'organization':
				return choices.orgs.map((o) => ({ value: o.id, label: o.name }));
			case 'project':
				return choices.projects.filter((p) => !multiOrg || !orgID || p.orgID === orgID).map((p) => ({ value: p.id, label: multiOrg ? `${p.orgName} / ${p.name}` : p.name }));
			case 'model':
				return choices.models.map((m) => ({ value: m, label: m }));
			default:
				return UPDATED_WINDOWS.filter((w) => w.value !== '').map((w) => ({ value: w.value, label: w.label }));
		}
	}

	/** The panel changed a tuple: the filters it now means, to the URL. A new organization clears a project of another one. */
	function changeTuples(next: Tuple[]) {
		const c = changeOf(next);
		const projectOrg = projectID ? choices.projects.find((p) => p.id === projectID)?.orgID : undefined;
		if (c.org && c.org !== orgID && projectOrg && projectOrg !== c.org) c.project = '';
		// A slug the link named stays as written while its tuple still stands for the id it resolved to.
		if (orgID && c.org === orgID) c.org = filters.org;
		if (projectID && c.project === projectID) c.project = filters.project;
		go(c);
	}

	function clearFilters() {
		go({ state: null, org: '', project: '', model: '', updated: '', scope: 'mine' });
		panelOpen = false;
	}

	// ---- View options ----
	const view = new MenuButton();
	function chooseSort(s: SessionSort) {
		sessionSort.choose(s);
		go({ sort: s });
	}
	function toggleSelect() {
		view.close(true);
		selection.toggle();
	}

	// ---- The + menu and Run workflow (IMM-3172) ----
	const add = new MenuButton();
	let picking = $state(false);
	let running = $state<{ project: RunnableProject; workflow: ProjectWorkflow } | null>(null);
	function newSession() {
		add.close(false);
		newSessionAsk.pending = true;
	}
	function runWorkflow() {
		add.close(false);
		picking = true;
	}
	/** The run form closed without a run: focus goes back to the + button, as the dialogs do. */
	async function backToPlus() {
		await tick();
		add.trigger?.focus();
	}
	function started(r: WorkflowRunDetail) {
		const p = running?.project;
		running = null;
		if (p) void goto(projectWorkflowsHref(p, { run: r.id }));
	}

	// ---- Select items ----
	const reasonFor = (s: DashboardSession) => rowReason(perms, s);
	const pickable = $derived(shown.filter((s) => !reasonFor(s)));
	const chosen = $derived(pickable.filter((s) => selection.picked[s.id]));
	const allPicked = $derived(pickable.length > 0 && chosen.length === pickable.length);
	// A pick the filters have since hidden is dropped: a bulk action never reaches a row the list does not show.
	$effect(() => {
		const ids = shown.map((s) => s.id);
		untrack(() => selection.prune(ids));
	});
	/** After a run: the rows it dealt with leave the selection; refused and failed ones stay, to try again. */
	function finished(outcomes: RowOutcome[]) {
		for (const o of outcomes) if (o.kind === 'ok' || o.kind === 'ended') selection.pick(o.id, false);
		onbulkdone?.();
	}
</script>

<div class="head" data-testid="sessions-pane-header">
	<div class="bar">
		<label class="search">
			<span class="visually-hidden">Search sessions</span>
			<svg viewBox="0 0 24 24" width="16" height="16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" aria-hidden="true" focusable="false"><circle cx="11" cy="11" r="7" /><path d="M20 20l-3.5-3.5" /></svg>
			<input type="search" placeholder="Search..." autocomplete="off" value={text} oninput={(e) => onSearch(e.currentTarget.value)} />
		</label>

		<div class="filter" class:active={count > 0}>
			<button
				type="button"
				class="toggle"
				aria-expanded={panelOpen}
				aria-controls="{uid}-panel"
				aria-label={count === 0 ? 'Filters' : `Filters, ${count} active`}
				title="Filters"
				onclick={() => (panelOpen = !panelOpen)}
			>
				<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M3 5h18l-7 8v6l-4 2v-8z" /></svg>
				{#if count > 0}<span class="n" data-testid="filter-count">{count}</span>{/if}
			</button>
			{#if count > 0}
				<button type="button" class="clear" aria-label="Clear filters" title="Clear filters" onclick={clearFilters}>
					<svg viewBox="0 0 10 10" width="10" height="10" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true"><path d="M2 2l6 6M8 2l-6 6" /></svg>
				</button>
			{/if}
		</div>

		<div class="viewwrap">
			<button
				type="button"
				class="icon"
				bind:this={view.trigger}
				aria-haspopup="menu"
				aria-expanded={view.open}
				aria-controls="{uid}-view"
				aria-label="View options"
				title="View options"
				onclick={(e) => view.toggle('first', e.currentTarget)}
				onkeydown={(e) => view.onTriggerKey(e)}
			>
				<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M6 9l6 6 6-6" /></svg>
			</button>
			{#if view.open}
				<div bind:this={view.menu} class="menu" id="{uid}-view" role="menu" tabindex="-1" aria-label="View options" onkeydown={view.onMenuKey}>
					<p class="mh" aria-hidden="true">Sort by</p>
					{#each SESSION_SORTS as s (s)}
						<button type="button" role="menuitemradio" aria-checked={s === sort} onclick={() => chooseSort(s)}><span class="tick" aria-hidden="true">{s === sort ? '✓' : ''}</span>{SESSION_SORT_LABELS[s]}</button>
					{/each}
					<hr />
					<p class="mh" aria-hidden="true">Show on each row</p>
					{#each ROW_FIELDS as f (f)}
						<button type="button" role="menuitemcheckbox" aria-checked={sessionViewOptions.has(f)} onclick={() => sessionViewOptions.toggle(f)}><span class="tick" aria-hidden="true">{sessionViewOptions.has(f) ? '✓' : ''}</span>{ROW_FIELD_LABELS[f]}</button>
					{/each}
					<hr />
					<button type="button" role="menuitemcheckbox" aria-checked={selection.on} onclick={toggleSelect}><span class="tick" aria-hidden="true">{selection.on ? '✓' : ''}</span>Select items</button>
				</div>
			{/if}
		</div>

		{#if runnable.length === 0}
			<a class="icon new" href={newSessionHref()} aria-label="New session" title="New session" onclick={() => void (newSessionAsk.pending = true)}>
				<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M12 5v14M5 12h14" /></svg>
			</a>
		{:else}
			<div class="viewwrap">
				<button
					type="button"
					class="icon new"
					bind:this={add.trigger}
					aria-haspopup="menu"
					aria-expanded={add.open}
					aria-controls="{uid}-add"
					aria-label="New"
					title="New"
					onclick={(e) => add.toggle('first', e.currentTarget)}
					onkeydown={(e) => add.onTriggerKey(e)}
				>
					<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false"><path d="M12 5v14M5 12h14" /></svg>
				</button>
				{#if add.open}
					<div bind:this={add.menu} class="menu" id="{uid}-add" role="menu" tabindex="-1" aria-label="New" onkeydown={add.onMenuKey}>
						<a role="menuitem" href={newSessionHref()} onclick={newSession}>New session</a>
						<button type="button" role="menuitem" onclick={runWorkflow}>Run workflow</button>
					</div>
				{/if}
			</div>
		{/if}
	</div>

	{#if panelOpen}
		<div class="panel" id="{uid}-panel" role="group" aria-label="Filters">
			<!-- Scope (IMM-2947): whose sessions the list reads. Mine is the default and is not in the URL. -->
			<div class="scope" role="radiogroup" aria-label="Whose sessions">
				<button type="button" role="radio" aria-checked={filters.scope === 'mine'} onclick={() => chooseScope('mine')}>Mine</button>
				<button type="button" role="radio" aria-checked={filters.scope === 'all'} onclick={() => chooseScope('all')}>Everyone I can see</button>
			</div>
			<TupleFilter {tuples} fields={panelFields} values={valuesFor} onchange={changeTuples} />
		</div>
	{/if}

	{#if selection.on}
		<div class="bulk" role="group" aria-label="Select sessions">
			<label class="all">
				<input
					type="checkbox"
					checked={allPicked}
					indeterminate={chosen.length > 0 && !allPicked}
					disabled={pickable.length === 0}
					aria-label="Select all {pickable.length} shown sessions"
					onchange={(e) => selection.pickAll(pickable.map((s) => s.id), e.currentTarget.checked)}
				/>
			</label>
			<span class="selected" aria-live="polite" data-testid="selected-count">{chosen.length === 0 ? 'None selected' : `${chosen.length} selected`}</span>
			<BulkActions rows={chosen} {perms} onfinished={finished} />
			<button type="button" class="done" onclick={() => selection.toggle()}>Done</button>
		</div>
	{/if}
</div>

{#if runnable.length > 0}
	<RunWorkflowDialog
		bind:open={picking}
		opener={add.trigger}
		projects={runnable}
		initialProject={projectID}
		onpick={(project, workflow) => {
			picking = false;
			running = { project, workflow };
		}}
	/>
{/if}
{#if running}
	<WorkflowRunForm projectID={running.project.id} workflow={running.workflow} canReadMode={running.project.canReadMode} canChooseMode={running.project.canChooseMode} onstarted={started} oncancel={() => ((running = null), void backToPlus())} />
{/if}

<style>
	.head {
		position: relative;
		padding: 0.5rem 0.75rem;
		border-bottom: 1px solid var(--divider);
	}

	.bar {
		display: flex;
		align-items: center;
		gap: 0.25rem;
	}

	.search {
		flex: 1 1 auto;
		min-width: 0;
		display: flex;
		align-items: center;
		gap: 0.4rem;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		color: var(--ink-dim);
	}

	.search input {
		flex: 1 1 auto;
		min-width: 0;
		min-height: var(--touch, 44px);
		font: inherit;
		color: var(--ink);
		background: transparent;
		border: 0;
		outline: none;
	}

	.search:focus-within {
		border-color: var(--accent);
	}

	.filter {
		flex: none;
		display: inline-flex;
		align-items: center;
		border-radius: 0.35rem;
	}

	.filter.active {
		background: var(--selected);
		box-shadow: inset 0 0 0 var(--edge-control) var(--accent);
	}

	.toggle,
	.clear,
	.icon {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.25rem;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0;
		font: inherit;
		color: var(--ink-dim);
		background: none;
		border: 0;
		border-radius: 0.35rem;
		cursor: pointer;
	}

	.toggle .n {
		font-size: 0.8rem;
		font-weight: 700;
		color: var(--ink);
	}

	.toggle:has(.n) {
		padding: 0 0 0 0.5rem;
		min-width: 0;
	}

	.clear {
		min-width: var(--touch, 44px);
	}

	.viewwrap {
		position: relative;
		flex: none;
	}

	.menu {
		position: absolute;
		top: calc(100% + 0.25rem);
		right: 0;
		z-index: 20;
		display: grid;
		min-width: 13rem;
		padding: 0.25rem;
		background: var(--page);
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		box-shadow: 0 6px 20px var(--shadow);
	}

	.menu button,
	.menu a {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		font: inherit;
		text-align: left;
		color: inherit;
		background: none;
		border: 0;
		border-radius: 0.35rem;
		cursor: pointer;
	}

	.menu button:hover,
	.menu button:focus-visible,
	.menu a:hover,
	.menu a:focus-visible {
		background: var(--selected);
	}

	.menu hr {
		width: 100%;
		margin: 0.25rem 0;
		border: 0;
		border-top: 1px solid var(--divider);
	}

	.mh {
		margin: 0.25rem 0.6rem;
		font-size: 0.75rem;
		letter-spacing: 0.05em;
		text-transform: uppercase;
		color: var(--ink-dim);
	}

	.tick {
		display: inline-block;
		width: 1rem;
		color: var(--accent-text, var(--accent));
	}

	.new {
		color: var(--ink-dim);
		text-decoration: none;
	}

	.menu a {
		text-decoration: none;
	}

	.panel {
		position: relative;
		margin-top: 0.5rem;
	}

	/* The panel's chips and Add filter are 44px targets here, as everything in the pane is. */
	.panel :global(.tuple button),
	.panel :global(.add) {
		min-height: var(--touch, 44px);
	}

	.scope {
		display: flex;
		margin-bottom: 0.5rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		overflow: hidden;
	}

	.scope button {
		flex: 1 1 0;
		min-height: var(--touch, 44px);
		padding: 0 0.5rem;
		font: inherit;
		color: var(--ink-dim);
		background: none;
		border: 0;
		cursor: pointer;
	}

	.scope button[aria-checked='true'] {
		color: var(--ink);
		background: var(--selected);
		box-shadow: inset 0 0 0 var(--edge-control) var(--accent);
	}

	.bulk {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.5rem;
		margin-top: 0.5rem;
	}

	.all {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
	}

	.selected {
		font-size: var(--text-s, 0.85rem);
		color: var(--ink-dim);
	}

	.done {
		margin-left: auto;
		min-height: var(--touch, 44px);
		padding: 0 0.8rem;
		font: inherit;
		color: inherit;
		background: transparent;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		cursor: pointer;
	}
</style>
