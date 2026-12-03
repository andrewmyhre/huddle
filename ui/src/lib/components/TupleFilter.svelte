<script lang="ts">
	import { tick } from 'svelte';
	import { MenuButton } from '$lib/menuButton.svelte';
	import {
		FIELD_LABELS,
		OP_LABELS,
		addTuple,
		addableFields,
		canRemove,
		opsFor,
		removeTuple,
		replaceTuple,
		type Tuple,
		type TupleField,
		type TupleOp
	} from '$lib/activityTuples';
	import { CHIPS, TONE_VAR, stateMarker, type Chip } from '$lib/activity';

	/**
	 * The smart filter panel (IMM-2785): each filter is a chip, a (field,
	 * operator, value) tuple. "Add filter" opens a menu that picks the field,
	 * then the operator (when the field has more than one), then a value from
	 * the known ones; a chip opens the same choices to edit it, and its x
	 * removes it. Nothing is typed. It owns no filter state: it asks for a
	 * change with onchange, and the page puts it in the URL.
	 *
	 * The menu follows the ARIA menu button pattern: arrows move, Home and End
	 * jump, Enter chooses, Escape closes and returns focus to what opened it,
	 * Tab and a click outside close. Left goes back a step. It is a bottom
	 * sheet at phone width.
	 */
	export type ValueOption = { value: string; label: string; hint?: string };

	let {
		tuples,
		fields,
		values,
		onchange
	}: {
		tuples: Tuple[];
		/** The fields this page offers (organization only on an instance with several). */
		fields: readonly TupleField[];
		/** The known values of a field, in the order to list them. */
		values: (field: TupleField) => ValueOption[];
		onchange: (next: Tuple[]) => void;
	} = $props();

	type Menu =
		| { kind: 'add'; step: 'field' }
		| { kind: 'add'; step: 'op'; field: TupleField }
		| { kind: 'add'; step: 'value'; field: TupleField; op: TupleOp }
		| { kind: 'edit'; index: number };

	let menu = $state<Menu | null>(null as Menu | null);
	// The menu button pattern is the shared helper's (IMM-2808); a step back (ArrowLeft) is this panel's own key.
	const mb = new MenuButton({
		deferRefocus: true,
		onClose: () => (menu = null),
		onMenuKey: (e) => {
			if (e.key !== 'ArrowLeft' || menu?.kind !== 'add' || menu.step === 'field') return false;
			e.preventDefault();
			back();
			return true;
		}
	});
	const uid = $props.id();

	async function open(m: Menu, from: HTMLElement | null, focus: 'first' | 'current' | 'last' = 'first') {
		menu = m;
		await mb.show(focus, from);
	}

	const close = (refocus: boolean) => mb.close(refocus);

	const label = (field: TupleField, value: string) => values(field).find((o) => o.value === value)?.label ?? value;
	/** The state a value names, when it names one (not the sets live, all, none): it gets the row's dot (IMM-2809). */
	const dotState = (field: TupleField, value: string): Chip | null =>
		field === 'state' && (CHIPS as readonly string[]).includes(value) ? (value as Chip) : null;
	const describe = (t: Tuple) => `${FIELD_LABELS[t.field]} ${OP_LABELS[t.op]} ${label(t.field, t.value)}`;

	function apply(next: Tuple[]) {
		close(true);
		onchange(next);
	}

	function pickField(field: TupleField) {
		void open(opsFor(field).length > 1 ? { kind: 'add', step: 'op', field } : { kind: 'add', step: 'value', field, op: '=' }, null);
	}

	function back() {
		if (!menu || menu.kind !== 'add') return;
		if (menu.step === 'value') {
			const field = menu.field;
			void open(opsFor(field).length > 1 ? { kind: 'add', step: 'op', field } : { kind: 'add', step: 'field' }, null);
		} else if (menu.step === 'op') void open({ kind: 'add', step: 'field' }, null);
	}

	function onTriggerKey(e: KeyboardEvent, m: Menu) {
		if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
			menu = m;
			mb.onTriggerKey(e, 'current', e.currentTarget as HTMLElement);
		}
	}

	const editing = $derived(menu?.kind === 'edit' ? (tuples[menu.index] ?? null) : null);
	const addFields = $derived(addableFields(tuples, fields));

	// Where focus goes once the tuples the page hands back have rendered: the
	// chip at this index (chips are keyed by position, so an edited chip is the
	// same element, but a removed one is gone), else the add button.
	let want: number | null = null;
	let root: HTMLElement | undefined = $state();
	$effect(() => {
		void tuples;
		if (want === null) return;
		const i = want;
		want = null;
		void tick().then(() => {
			const chips = root?.querySelectorAll<HTMLElement>('button.edit') ?? [];
			(chips[Math.min(i, chips.length - 1)] ?? root?.querySelector<HTMLElement>('button.add'))?.focus();
		});
	});

	function choose(field: TupleField, op: TupleOp, value: string) {
		if (!menu) return;
		const t: Tuple = { field, op, value };
		if (menu.kind === 'edit') {
			const i = menu.index;
			want = i;
			close(false);
			onchange(replaceTuple(tuples, i, t));
		} else apply(addTuple(tuples, t));
	}

	function remove(i: number) {
		want = i;
		close(false);
		onchange(removeTuple(tuples, i));
	}
</script>

{#snippet dotted(field: TupleField, value: string, text: string)}
	{@const st = dotState(field, value)}
	{#if st}<span class="dot" data-state={st} style:--tone={TONE_VAR[st]} data-marker={stateMarker(st)} aria-hidden="true"></span>{/if}<span>{text}</span>
{/snippet}

<div class="tuples" role="group" aria-label="Filter tuples" bind:this={root}>
	{#each tuples as t, i (i)}
		<span class="tuple" data-field={t.field}>
			<button
				type="button"
				class="edit"
				aria-haspopup="menu"
				aria-expanded={menu?.kind === 'edit' && menu.index === i}
				aria-label={`Edit filter: ${describe(t)}`}
				onclick={(e) => (menu?.kind === 'edit' && menu.index === i ? close(false) : open({ kind: 'edit', index: i }, e.currentTarget, 'current'))}
				onkeydown={(e) => onTriggerKey(e, { kind: 'edit', index: i })}
			>
				<span class="field">{FIELD_LABELS[t.field]}</span>
				<span class="op" aria-hidden="true">{t.op === '=' ? '=' : '≠'}</span>
				<span class="value">{@render dotted(t.field, t.value, label(t.field, t.value))}</span>
			</button>
			{#if canRemove(t)}
				<button type="button" class="remove" aria-label={`Remove filter: ${describe(t)}`} onclick={() => remove(i)}>
					<svg width="10" height="10" viewBox="0 0 10 10" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true"><path d="M2 2l6 6M8 2l-6 6" /></svg>
				</button>
			{/if}
		</span>
	{/each}
	{#if addFields.length > 0}
		<button
			type="button"
			class="add"
			aria-haspopup="menu"
			aria-expanded={menu?.kind === 'add'}
			onclick={(e) => (menu?.kind === 'add' ? close(false) : open({ kind: 'add', step: 'field' }, e.currentTarget))}
			onkeydown={(e) => onTriggerKey(e, { kind: 'add', step: 'field' })}
		>
			<span aria-hidden="true">+</span> Add filter
		</button>
	{/if}

	{#if menu}
		<div bind:this={mb.menu} class="tmenu" role="menu" id={`${uid}-menu`} tabindex="-1" aria-label={menu.kind === 'edit' ? 'Edit filter' : 'Add filter'} onkeydown={mb.onMenuKey}>
			{#if menu.kind === 'add' && menu.step === 'field'}
				<p class="head" aria-hidden="true">Filter by</p>
				{#each addFields as field (field)}
					<button type="button" role="menuitem" onclick={() => pickField(field)}>{FIELD_LABELS[field]}</button>
				{/each}
			{:else if menu.kind === 'add' && menu.step === 'op'}
				{@const field = menu.field}
				<p class="head" aria-hidden="true">{FIELD_LABELS[field]}</p>
				<button type="button" role="menuitem" class="back" onclick={back}>Back</button>
				{#each opsFor(field) as op (op)}
					<button type="button" role="menuitem" onclick={() => void open({ kind: 'add', step: 'value', field, op }, null)}>{OP_LABELS[op]}</button>
				{/each}
			{:else if menu.kind === 'add'}
				{@const m = menu}
				<p class="head" aria-hidden="true">{FIELD_LABELS[m.field]} {OP_LABELS[m.op]}</p>
				<button type="button" role="menuitem" class="back" onclick={back}>Back</button>
				{#each values(m.field) as o (o.value)}
					<button type="button" role="menuitem" onclick={() => choose(m.field, m.op, o.value)}>
						{@render dotted(m.field, o.value, o.label)}{#if o.hint}<span class="hint">{o.hint}</span>{/if}
					</button>
				{:else}
					<p class="none">Nothing to choose yet.</p>
				{/each}
			{:else if editing}
				{@const t = editing}
				{@const idx = menu.index}
				<p class="head" aria-hidden="true">{FIELD_LABELS[t.field]}</p>
				{#if opsFor(t.field).length > 1}
					{#each opsFor(t.field) as op (op)}
						<button type="button" role="menuitemradio" aria-checked={op === t.op} onclick={() => choose(t.field, op, t.value)}>{OP_LABELS[op]}</button>
					{/each}
					<hr />
				{/if}
				{#each values(t.field).some((o) => o.value === t.value) ? values(t.field) : [{ value: t.value, label: t.value }, ...values(t.field)] as o (o.value)}
					<button type="button" role="menuitemradio" aria-checked={o.value === t.value} onclick={() => choose(t.field, t.op, o.value)}>
						{@render dotted(t.field, o.value, o.label)}{#if o.hint}<span class="hint">{o.hint}</span>{/if}
					</button>
				{/each}
				{#if canRemove(t)}
					<hr />
					<button type="button" role="menuitem" class="danger" onclick={() => remove(idx)}>Remove filter</button>
				{/if}
			{/if}
		</div>
	{/if}
</div>

<style>
	.tuples {
		position: relative;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: var(--space-xs) var(--space-s);
		flex: 1 1 auto;
		min-width: 0;
	}

	.tuple {
		display: inline-flex;
		align-items: stretch;
		max-width: 100%;
		min-width: 0;
		border: var(--edge-control) solid var(--border);
		border-radius: 999px;
		overflow: hidden;
		background: color-mix(in srgb, var(--tone-blue) 8%, transparent);
	}

	.tuple button,
	.add {
		font: inherit;
		color: inherit;
		background: none;
		border: 0;
		cursor: pointer;
		min-height: 2rem;
	}

	.edit {
		display: inline-flex;
		gap: 0.35rem;
		align-items: baseline;
		padding: 0.2rem 0.5rem 0.2rem 0.8rem;
		min-width: 0;
		white-space: nowrap;
	}

	.field,
	.op {
		color: var(--ink-dim);
	}

	.dot {
		display: inline-block;
		flex: none;
		width: 0.55rem;
		height: 0.55rem;
		margin-right: 0.4rem;
		vertical-align: 0.05em;
		border-radius: 50%;
		background: var(--tone);
	}

	/* Not responding's diamond and Stopping's square, as on the rows (IMM-2157, IMM-2263). */
	.dot[data-marker='diamond'] {
		width: 0.45rem;
		height: 0.45rem;
		border-radius: 1px;
		transform: rotate(45deg);
	}

	.dot[data-marker='square'] {
		border-radius: 1px;
	}

	.value {
		overflow: hidden;
		text-overflow: ellipsis;
		min-width: 0;
		font-weight: 600;
	}

	.remove {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 2rem;
		color: var(--ink-dim);
	}

	.edit:not(:last-child) {
		padding-right: 0.3rem;
	}

	.add {
		display: inline-flex;
		gap: 0.3rem;
		align-items: center;
		padding: 0.2rem 0.8rem;
		border: 1px dashed var(--border);
		border-radius: 999px;
		color: var(--ink-dim);
	}

	.tuple button:hover,
	.add:hover {
		background: color-mix(in srgb, var(--tone-blue) 14%, transparent);
	}

	.tuple button:focus-visible,
	.add:focus-visible,
	.tmenu button:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: -2px;
	}

	.tmenu {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 6;
		margin-top: var(--space-xs);
		min-width: 12rem;
		max-width: min(22rem, 100%);
		max-height: 18rem;
		overflow-y: auto;
		padding: var(--space-xs);
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-s);
		background: var(--page);
		box-shadow: 0 6px 20px var(--shadow);
	}

	.tmenu button {
		display: flex;
		justify-content: space-between;
		gap: var(--space-m);
		width: 100%;
		min-height: 2.25rem;
		align-items: center;
		text-align: left;
		padding: 0.3rem 0.6rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: none;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.tmenu button:hover,
	.tmenu button:focus-visible {
		background: color-mix(in srgb, var(--tone-blue) 16%, transparent);
	}

	.tmenu button[aria-checked='true']::after {
		content: '\2713';
		color: var(--tone-blue);
	}

	.tmenu .back {
		color: var(--ink-dim);
	}

	.tmenu .danger {
		color: var(--tone-red);
	}

	.tmenu hr {
		border: 0;
		border-top: 1px solid var(--divider);
		margin: var(--space-xs) 0;
	}

	.head,
	.none {
		margin: 0;
		padding: 0.2rem 0.6rem;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	.hint {
		color: var(--ink-dim);
		font-variant-numeric: tabular-nums;
	}

	/* Phone: the menu is a sheet at the bottom of the screen, so it is never off the edge or under the keyboard's reach. */
	@media (max-width: 640px) {
		.tuple button,
		.add,
		.tmenu button {
			min-height: 2.75rem;
		}

		.remove {
			width: 2.75rem;
		}

		.tmenu {
			position: fixed;
			left: var(--space-s);
			right: var(--space-s);
			bottom: var(--space-s);
			top: auto;
			max-width: none;
			max-height: 60dvh;
		}
	}
</style>
