<script lang="ts">
	import { onDestroy, tick } from 'svelte';
	import ConfirmDialog from '$lib/components/ConfirmDialog.svelte';
	import { BULK_ACTIONS, runBulk, SUB_SESSIONS_UNKNOWN, sessions as plural, summarize, type BulkAction, type BulkPermissions, type BulkRow, type RowOutcome } from '$lib/bulkActions';

	/**
	 * The actions menu for the selected Activity rows (IMM-2451): a menu
	 * button (ARIA APG: arrows, Home and End, Escape and Tab close, focus
	 * returns to the button), a confirmation naming the count and the action,
	 * per-row progress while the bounded runner works, then the results per
	 * row and in a summary. The menu items are BULK_ACTIONS; a row the caller
	 * may not act on is left out of the count and said to be skipped.
	 */
	let {
		rows,
		perms,
		onfinished
	}: {
		rows: BulkRow[];
		perms: BulkPermissions;
		/** After a run, with each row's outcome: the page clears the rows that were done and reads the listing again. */
		onfinished?: (outcomes: RowOutcome[]) => void;
	} = $props();

	const uid = $props.id();
	let isOpen = $state(false);
	let button: HTMLButtonElement | undefined = $state();
	let menu: HTMLElement | undefined = $state();

	// What the confirmation is about: the action and a snapshot of the rows it will touch.
	let asking: { action: BulkAction; todo: BulkRow[]; skipped: number; note: string | null; checking: boolean } | null = $state(null);
	// Which confirmation a late note belongs to.
	let askToken = 0;
	let running: { action: BulkAction; total: number; done: number; outcomes: RowOutcome[] } | null = $state(null);
	let finished: { action: BulkAction; outcomes: RowOutcome[] } | null = $state(null);
	let gone = false;
	// Navigating away stops new calls; the ones in flight finish.
	const aborter = new AbortController();
	onDestroy(() => {
		gone = true;
		aborter.abort();
	});

	const items = () => [...(menu?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])];
	const busy = $derived(running !== null);

	async function show(focus: 'first' | 'last' | null) {
		if (busy || rows.length === 0) return;
		isOpen = true;
		await tick();
		const all = items();
		if (focus === 'last') all[all.length - 1]?.focus();
		else all[0]?.focus();
	}

	function close(refocus: boolean) {
		isOpen = false;
		if (refocus) button?.focus();
	}

	function onButtonKey(e: KeyboardEvent) {
		if (e.key === 'ArrowDown') {
			e.preventDefault();
			void show('first');
		} else if (e.key === 'ArrowUp') {
			e.preventDefault();
			void show('last');
		}
	}

	function onMenuKey(e: KeyboardEvent) {
		const all = items();
		const i = all.indexOf(document.activeElement as HTMLElement);
		const go = (n: number) => {
			e.preventDefault();
			all[(n + all.length) % all.length]?.focus();
		};
		if (e.key === 'ArrowDown') go(i + 1);
		else if (e.key === 'ArrowUp') go(i - 1);
		else if (e.key === 'Home') go(0);
		else if (e.key === 'End') go(all.length - 1);
		else if (e.key === 'Escape') {
			e.preventDefault();
			close(true);
		} else if (e.key === 'Tab') close(false);
	}

	function outside(e: PointerEvent) {
		const t = e.target as Node | null;
		if (isOpen && t && !menu?.contains(t) && !button?.contains(t)) close(false);
	}

	async function choose(action: BulkAction) {
		close(false);
		const todo = rows.filter((r) => action.allowed(perms, r));
		finished = null;
		const token = ++askToken;
		const checking = !!action.note && todo.length > 0;
		asking = { action, todo, skipped: rows.length - todo.length, note: null, checking };
		// The note (sub-sessions a delete takes too) arrives after the dialog is up, and Confirm waits for it;
		// an answer for a dialog since cancelled or replaced is dropped.
		if (checking) {
			void action.note!(todo, aborter.signal).then(
				(n) => {
					if (!gone && asking && token === askToken) {
						asking.note = n;
						asking.checking = false;
					}
				},
				() => {
					if (!gone && asking && token === askToken) {
						asking.note = SUB_SESSIONS_UNKNOWN;
						asking.checking = false;
					}
				}
			);
		}
	}

	function cancel() {
		asking = null;
	}

	async function confirm() {
		if (!asking) return;
		const { action, todo } = asking;
		asking = null;
		running = { action, total: todo.length, done: 0, outcomes: [] };
		const outcomes = await runBulk(action, todo, perms, {
			signal: aborter.signal,
			onoutcome: (o, done) => {
				if (gone || !running) return;
				running.done = done;
				running.outcomes = [...running.outcomes, o];
			}
		});
		if (gone) return;
		running = null;
		finished = { action, outcomes };
		onfinished?.(outcomes);
		await tick();
		button?.focus();
	}

</script>

<svelte:document onpointerdown={outside} />

<span class="bulk-actions">
	<span class="menu-wrap">
		<button
			bind:this={button}
			type="button"
			class="button"
			id="bulk-btn-{uid}"
			aria-haspopup="menu"
			aria-expanded={isOpen}
			aria-controls={isOpen ? `bulk-menu-${uid}` : undefined}
			disabled={rows.length === 0 || busy}
			onclick={() => (isOpen ? close(false) : show('first'))}
			onkeydown={onButtonKey}>Actions</button
		>
		{#if isOpen}
			<div bind:this={menu} class="bulk-menu" id="bulk-menu-{uid}" role="menu" aria-labelledby="bulk-btn-{uid}" tabindex="-1" onkeydown={onMenuKey}>
				{#each BULK_ACTIONS as a (a.id)}
					<button type="button" role="menuitem" class="item" class:danger={a.destructive} tabindex="-1" onclick={() => choose(a)}>{a.label}</button>
				{/each}
			</div>
		{/if}
	</span>

	{#if asking}
		<ConfirmDialog
			title={asking.action.question(asking.todo.length)}
			confirmLabel={asking.action.confirm(asking.todo.length)}
			busyLabel={asking.action.confirm(asking.todo.length)}
			danger={asking.action.destructive}
			confirmDisabled={asking.checking}
			hideConfirm={asking.todo.length === 0}
			restoreFocus={() => button}
			oncancel={cancel}
			onconfirm={confirm}
		>
			{#if asking.todo.length === 0}
				<p class="q">{asking.action.refusal}</p>
			{:else}
				{#if asking.action.warning}<p class="warn">{asking.action.warning}</p>{/if}
				{#if asking.checking}<p class="warn" data-testid="bulk-note">Checking for sub-sessions...</p>{:else if asking.note}<p class="warn" data-testid="bulk-note">{asking.note}</p>{/if}
			{/if}
			{#if asking.skipped > 0}
				<p class="warn">{asking.action.skipped ? asking.action.skipped(asking.skipped) : `${plural(asking.skipped)} you cannot ${asking.action.label.toLowerCase()} will be skipped.`}</p>
			{/if}
		</ConfirmDialog>
	{/if}

	{#if running}
		<div class="results" role="status">
			<p>{running.action.doing} {running.done} of {running.total}...</p>
			<ul>
				{#each running.outcomes as o (o.id)}
					<li data-kind={o.kind}><b>{o.label}</b> {o.text}</li>
				{/each}
			</ul>
		</div>
	{:else if finished}
		<div class="results">
			<p role="status">{summarize(finished.action, finished.outcomes)}</p>
			<ul aria-label="Results">
				{#each finished.outcomes as o (o.id)}
					<li data-kind={o.kind}><b>{o.label}</b> {o.text}</li>
				{/each}
			</ul>
			<button type="button" class="button" onclick={() => (finished = null)}>Dismiss</button>
		</div>
	{/if}
</span>

<style>
	.bulk-actions {
		display: inline-flex;
		flex-wrap: wrap;
		align-items: flex-start;
		gap: var(--space-s);
	}

	.menu-wrap {
		position: relative;
	}

	.button {
		min-height: var(--touch, 44px);
	}

	/* Named bulk-menu, not menu: a global .menu rule once styled the app sidebar (height: 100dvh, removed with it in IMM-2938;
	   position: sticky), and a bare .menu here picked up its height and stretched the items (IMM-2832). */
	.bulk-menu {
		position: absolute;
		z-index: 6;
		top: 100%;
		left: 0;
		min-width: 10rem;
		display: grid;
		background: var(--surface);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s, 8px);
	}

	.item {
		min-height: var(--touch, 44px);
		padding: 0 var(--space-m);
		border: 0;
		background: none;
		color: inherit;
		font: inherit;
		text-align: left;
		cursor: pointer;
	}

	.item:hover,
	.item:focus-visible {
		background: color-mix(in srgb, currentColor 10%, transparent);
	}

	.results {
		flex-basis: 100%;
		padding: var(--space-s);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-s, 8px);
		background: var(--surface);
	}

	.results p {
		margin: 0 0 var(--space-xs);
	}

	.warn {
		color: var(--ink-dim);
	}

	.results ul {
		list-style: none;
		margin: 0 0 var(--space-xs);
		padding: 0;
		max-height: 12rem;
		overflow-y: auto;
		font-size: var(--text-s);
	}

	.results li[data-kind='failed'],
	.results li[data-kind='refused'] {
		color: var(--tone-red);
	}

	.results li[data-kind='ended'] {
		color: var(--ink-dim);
	}
</style>
