<script lang="ts">
	import { getContext, tick } from 'svelte';
	import { thenTarget, thenValue, type Then, type ThenChoice } from './flow';
	import { thenKind } from './branches';
	import { BRANCHES, type BranchView } from './branchView.svelte';

	/**
	 * IMM-3250: one output of a step as a circular node, where its connector starts: a prompt step's output, a gate's or
	 * a Workflow step's answer, or a step's own (Any) route, unlabelled when it is the step's only output. It replaces
	 * IMM-3238's "Then" select and chips. Its accessible name says where it goes ("Output Approve, goes to Ship").
	 * Pressing it (click, Enter or Space) opens a small menu of targets, IMM-3237's choices: Next, End, then "Go to"
	 * later entries and "Back to" earlier ones; arrows move, Escape closes.
	 *
	 * IMM-3251: pressing it with a mouse or pen and moving a few pixels drags a connector to a target instead (FlowGraph,
	 * through BranchView `connect`); a press that does not move is a click, which opens the menu. On a touch screen the menu
	 * opened by a tap starts with "Choose on the graph", which lets the next tap on a card or End pick the target.
	 *
	 * The node's shape says its kind as well as its colour: a filled dot for the next step, a ring with an arrow for a
	 * jump or a loop, a bar for End. Where no lanes are drawn (a phone, or lanes that do not fit) the target is shown as
	 * text beside it. Hovering or focusing it highlights the target card, and in run mode the route the latest execution
	 * took is marked (BranchView).
	 *
	 * On a Repeat's last step the Repeat owns the routing (`repeat`): the until answer leaves the Repeat and every other
	 * output (the implicit one, other answers) goes back to its first step. The node says so, in words and shape (a loop
	 * ring, or an exit arrow), and has no menu.
	 */
	let {
		name,
		value,
		choices,
		readonly = false,
		route,
		subtle = false,
		description,
		repeat,
		onthen
	}: {
		/** What it is, for its accessible name: "Output Approve", "Output of Plan", "Other output of Review". */
		name: string;
		/** Its target; unset is Next. */
		value?: Then;
		/** IMM-3237's choices; empty when it always goes on (no menu), unset when its target is unknown (none said). */
		choices?: ThenChoice[];
		readonly?: boolean;
		/** Its route key (branches.ts routeKey): where FlowGraph starts its connector, and how run mode finds it. */
		route?: string;
		/** The step's own route beside named outputs, drawn quieter. */
		subtle?: boolean;
		/** IMM-3273: what it is for, as an accessible description. */
		description?: string;
		/** IMM-3250: on a Repeat's last step, the route the Repeat gives it: back to its first step (id and words), or out. */
		repeat?: { back: string; name: string } | 'leave';
		onthen?: (then: Then) => void;
	} = $props();

	const view = getContext<BranchView | undefined>(BRANCHES);
	const current = $derived(thenValue(value));
	const kind = $derived(repeat === 'leave' ? 'exit' : repeat ? 'back' : thenKind(value));
	const taken = $derived(route !== undefined && !!view?.taken.has(route));
	const editable = $derived(!repeat && !readonly && !!onthen && !!choices && choices.length > 1);
	const choice = $derived(choices?.find((c) => c.value === current));
	/** Where it goes, in words: the target's name, "the next step", or End. */
	const target = $derived(repeat === 'leave' ? 'leaves the Repeat' : repeat ? repeat.name : kind === 'next' ? 'the next step' : kind === 'end' ? (choice?.body ? 'Item done' : 'End') : (choice?.name ?? choice?.label ?? ''));
	const goes = $derived(repeat === 'leave' ? 'leaves the Repeat' : repeat ? `goes back to ${repeat.name}` : choices === undefined ? '' : kind === 'next' ? 'goes to the next step' : kind === 'end' ? (choice?.body ? 'finishes the item' : 'ends the run') : kind === 'back' ? `goes back to ${target}` : `goes to ${target}`);
	const aria = $derived((goes ? `${name}, ${goes}` : name) + (taken ? ', taken in the last run' : ''));
	/** The target as text beside the node where no lanes say it: a jump, a loop or End (Next is the connector below). */
	const textTarget = $derived(!!view?.textTargets && (choices !== undefined || !!repeat) && kind !== 'next');
	const uid = $props.id();

	let open = $state(false);
	/** IMM-3251: the menu was opened by a touch, so it offers choosing on the graph. */
	let touch = $state(false);
	const pickable = $derived(touch && !!view?.connect && route !== undefined);
	let root: HTMLElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	let menu: HTMLElement | undefined = $state();

	async function toggle() {
		if (!editable) return;
		open = !open;
		if (!open) return;
		await tick();
		const items = menuItems();
		(items.find((el) => el.getAttribute('aria-checked') === 'true') ?? items[0])?.focus();
	}

	const menuItems = () => [...(menu?.querySelectorAll<HTMLElement>('[role="menuitemradio"], [role="menuitem"]') ?? [])];

	const source = () => ({ route: route!, name, value, onthen: (t: Then) => onthen?.(t), el: button! });

	/** IMM-3251: a mouse or pen press may become a drag to a target (FlowGraph decides); a touch only opens the menu. */
	function down(e: PointerEvent) {
		touch = e.pointerType === 'touch';
		if (!editable || touch || e.button !== 0 || route === undefined || !view?.connect || !button) return;
		view.connect.press(e, source());
	}

	/** IMM-3251: choose the target by tapping it on the graph. */
	function pickOnGraph() {
		close(false);
		if (route !== undefined && button) view?.connect?.pick(source());
	}

	function close(refocus: boolean) {
		open = false;
		if (refocus) button?.focus();
	}

	function pick(c: ThenChoice) {
		close(true);
		if (c.value !== current) onthen?.(c.then);
	}

	function menuKey(e: KeyboardEvent) {
		const items = menuItems();
		const at = items.indexOf(document.activeElement as HTMLElement);
		const move = (to: number) => {
			e.preventDefault();
			items[(to + items.length) % items.length]?.focus();
		};
		if (e.key === 'ArrowDown') move(at + 1);
		else if (e.key === 'ArrowUp') move(at - 1);
		else if (e.key === 'Home') move(0);
		else if (e.key === 'End') move(items.length - 1);
		else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			close(true);
		} else if (e.key === 'Tab') close(false);
	}

	function outside(e: PointerEvent) {
		if (open && root && e.target instanceof Node && !root.contains(e.target)) close(false);
	}

	/** The target this node highlighted, so it clears that one even after a new pick while focused. */
	let lit: string | null = null;

	/** Highlight the target card while the node is pointed at or focused. */
	function hover(on: boolean) {
		if (!view) return;
		const t = repeat === 'leave' ? null : repeat ? repeat.back : thenTarget(value);
		if (on && t !== null) {
			view.hover = t;
			lit = t;
		} else if (!on) {
			if (lit !== null && view.hover === lit) view.hover = null;
			lit = null;
		}
	}

	const forward = $derived((choices ?? []).filter((c) => typeof c.then === 'object' && 'step' in c.then));
	const back = $derived((choices ?? []).filter((c) => typeof c.then === 'object' && 'loop' in c.then));
	const plain = $derived((choices ?? []).filter((c) => typeof c.then === 'string'));
</script>

<svelte:window onpointerdown={outside} />

<span class="port" class:subtle bind:this={root}>
	{#if description}<span id="{uid}-desc" hidden>{description}</span>{/if}
	<button
		bind:this={button}
		type="button"
		class="node"
		data-testid="output-node"
		data-route={route}
		data-then-kind={kind}
		data-taken={taken ? '' : undefined}
		data-connecting={route !== undefined && view?.connecting === route ? '' : undefined}
		aria-label={aria}
		aria-describedby={description ? `${uid}-desc` : undefined}
		aria-haspopup={editable ? 'menu' : undefined}
		aria-expanded={editable ? open : undefined}
		aria-controls={editable && open ? `${uid}-menu` : undefined}
		aria-disabled={editable ? undefined : 'true'}
		title={aria}
		onclick={toggle}
		onpointerdown={down}
		onpointerenter={() => hover(true)}
		onpointerleave={() => hover(false)}
		onfocus={() => hover(true)}
		onblur={() => hover(false)}
	>
		<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true">
			{#if kind === 'next'}
				<circle cx="8" cy="8" r="5" class="dot" />
			{:else if kind === 'end'}
				<circle cx="8" cy="8" r="6" class="ring" /><path d="M5.5 8h5" class="mark" />
			{:else if kind === 'exit'}
				<circle cx="8" cy="8" r="6" class="ring" /><path d="M5 8h6M9 6l2 2-2 2" class="mark" />
			{:else if kind === 'back'}
				<circle cx="8" cy="8" r="6" class="ring" /><path d="M10 5.5L7 8l3 2.5" class="mark" />
			{:else}
				<circle cx="8" cy="8" r="6" class="ring" /><path d="M6 5.5L9 8l-3 2.5" class="mark" />
			{/if}
		</svg>
	</button>
	{#if textTarget}
		<!-- IMM-3250: no lanes drawn here, so the target is said beside the node. -->
		<span class="target" data-testid="output-target" aria-hidden="true">{kind === 'back' ? '↺ ' : kind === 'forward' ? '→ ' : ''}{target}</span>
	{/if}
	{#if open}
		<!-- svelte-ignore a11y_interactive_supports_focus -->
		<div bind:this={menu} id="{uid}-menu" class="menu" role="menu" aria-label="Where {name} goes" tabindex="-1" onkeydown={menuKey}>
			{#if pickable}
				<!-- IMM-3251: on a touch screen, pick the target by tapping it on the graph. -->
				<button type="button" class="item pick" role="menuitem" tabindex="-1" onclick={pickOnGraph}>Choose on the graph</button>
			{/if}
			{#each plain as c (c.value)}
				<button type="button" class="item" role="menuitemradio" aria-checked={c.value === current} tabindex="-1" onclick={() => pick(c)}>{c.label}</button>
			{/each}
			{#each forward as c (c.value)}
				<button type="button" class="item" role="menuitemradio" aria-checked={c.value === current} tabindex="-1" onclick={() => pick(c)}>{c.label}</button>
			{/each}
			{#each back as c (c.value)}
				<button type="button" class="item" role="menuitemradio" aria-checked={c.value === current} tabindex="-1" onclick={() => pick(c)}>{c.label}</button>
			{/each}
		</div>
	{/if}
</span>

<style>
	.port {
		position: relative;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		gap: 0.1875rem;
	}

	/* The node: a circle in the output colour; a jump in the step colour, a loop in the repeat colour, End dim. */
	.node {
		--node-tone: var(--wf-output, var(--tone-amber));
		display: grid;
		position: relative;
		place-items: center;
		width: 1.25rem;
		height: 1.25rem;
		padding: 0;
		border: 0;
		border-radius: 999px;
		background: transparent;
		color: var(--node-tone);
		cursor: pointer;
	}

	/* IMM-3250: a 44px hit area round the 20px node, so a pointer need not land on the dot itself. */
	.node::before {
		position: absolute;
		top: 50%;
		left: 50%;
		width: var(--touch, 44px);
		height: var(--touch, 44px);
		border-radius: 999px;
		content: '';
		transform: translate(-50%, -50%);
	}

	.node[data-then-kind='forward'] {
		--node-tone: var(--tone-blue);
	}

	.node[data-then-kind='back'] {
		--node-tone: var(--tone-pink);
	}

	.node[data-then-kind='exit'] {
		--node-tone: var(--tone-pink);
	}

	.node[data-then-kind='end'] {
		--node-tone: var(--ink-dim);
	}

	.node[aria-disabled='true'] {
		cursor: default;
	}

	/* IMM-3251: an editable node can be dragged to a target; while it is, it is drawn pressed. Only with a fine pointer
	   does the node keep the browser from panning, so a swipe over one on a touch screen still scrolls. */
	.node[aria-haspopup='menu'] {
		cursor: grab;
	}

	@media (pointer: fine) {
		.node[aria-haspopup='menu'] {
			touch-action: none;
		}
	}

	.node[data-connecting] {
		outline: 2px solid var(--node-tone);
		outline-offset: 2px;
	}

	.item.pick {
		border-bottom: 1px solid var(--divider);
		border-radius: var(--radius-xs) var(--radius-xs) 0 0;
		color: var(--tone-blue);
	}

	.node svg {
		overflow: visible;
	}

	.dot {
		fill: var(--node-tone);
		stroke: var(--surface-raised);
		stroke-width: 1.5;
	}

	.ring {
		fill: var(--surface-raised);
		stroke: var(--node-tone);
		stroke-width: 2;
	}

	.mark {
		fill: none;
		stroke: var(--node-tone);
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.node:hover .dot,
	.node:focus-visible .dot {
		stroke: var(--node-tone);
		stroke-width: 3;
	}

	.node:focus-visible {
		outline: 2px solid var(--node-tone);
		outline-offset: 1px;
	}

	.subtle .node {
		opacity: 0.75;
	}

	/* IMM-3250 (run mode): the route the latest execution took: green, and a thicker ring so colour is not the only cue. */
	.node[data-taken] {
		--node-tone: var(--tone-green);
		outline: 2px solid var(--tone-green);
		outline-offset: 2px;
	}

	.target {
		color: var(--ink-dim);
		font-size: var(--text-s);
		white-space: nowrap;
	}

	.menu {
		position: absolute;
		top: calc(100% + 0.25rem);
		left: 50%;
		z-index: 5;
		display: grid;
		min-width: 9rem;
		padding: 0.1875rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--surface-raised);
		box-shadow: 0 2px 8px var(--shadow);
		transform: translateX(-50%);
	}

	.item {
		padding: 0.1875rem 0.375rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--ink);
		font: inherit;
		font-size: var(--text-s);
		text-align: left;
		white-space: nowrap;
		cursor: pointer;
	}

	.item:hover,
	.item:focus-visible {
		background: var(--hover);
		outline: none;
	}

	.item[aria-checked='true'] {
		font-weight: var(--font-semibold);
	}

	.item[aria-checked='true']::before {
		content: '✓ ';
	}

	@media (pointer: coarse) {
		.node,
		.item {
			min-width: var(--touch, 44px);
			min-height: var(--touch, 44px);
		}
	}
</style>
