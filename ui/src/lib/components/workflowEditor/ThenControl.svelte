<script lang="ts">
	import { getContext, tick } from 'svelte';
	import { thenTarget, thenValue, type Then, type ThenChoice } from './flow';
	import { thenKind } from './branches';
	import { BRANCHES, type BranchView } from './branchView.svelte';

	/**
	 * IMM-3238: where an outcome, an answer or a step's own (Any) route leads, as one compact control. While it goes to
	 * Next it is a dim "Then: Next" link, so an ordinary card stays clean; the link opens it. Opened, or with a target,
	 * it is a native select (keyboard and screen reader for free) drawn as a chip of the target: "→ Plan" forward,
	 * "↺ Plan" back, or End. Its options are Next, End, then "Go to step…" (later entries of the scope) and "Back to
	 * step…" (earlier ones, its own row included), as flow.ts thenChoices gives them. On a phone the chip is all that
	 * shows of a branch (FlowGraph draws no lanes there). Hovering or focusing it highlights the target card, and in run
	 * mode the route the latest execution took is marked (BranchView).
	 */
	let {
		label = 'Then',
		name,
		value,
		choices,
		readonly = false,
		showLabel = false,
		route,
		testid = 'outcome-then',
		onthen
	}: {
		/** What it is called: Then, or a step's "Any other answer". */
		label?: string;
		/** What it comes after (an outcome's name, a step's title), for its accessible name. */
		name: string;
		value?: Then;
		choices: ThenChoice[];
		readonly?: boolean;
		/** Show the label before the chip (a step's own route); an outcome row has its name there already. */
		showLabel?: boolean;
		/** Its route key (branches.ts routeKey): where FlowGraph starts its connector, and how run mode finds it. */
		route?: string;
		testid?: string;
		onthen?: (then: Then) => void;
	} = $props();

	const view = getContext<BranchView | undefined>(BRANCHES);
	const current = $derived(thenValue(value));
	const kind = $derived(thenKind(value));
	const taken = $derived(route !== undefined && !!view?.taken.has(route));
	/** Opened from the link: stays a select until the card goes, so Next can be changed straight back. */
	let open = $state(false);
	let select: HTMLSelectElement | undefined = $state();
	const shown = $derived(open || current !== 'next');
	const forward = $derived(choices.filter((c) => typeof c.then === 'object' && 'step' in c.then));
	const back = $derived(choices.filter((c) => typeof c.then === 'object' && 'loop' in c.then));
	const plain = $derived(choices.filter((c) => typeof c.then === 'string'));
	const aria = $derived(`${label}, after ${name}`);

	async function openSelect() {
		open = true;
		await tick();
		select?.focus();
	}

	function pick(v: string) {
		const c = choices.find((x) => x.value === v);
		if (!c || !onthen) return;
		// Picked here: the select stays, so Next does not fold it away under the pointer.
		open = true;
		onthen(c.then);
	}

	/** The target this control highlighted, so it clears that one even after a new pick while focused. */
	let lit: string | null = null;

	/** IMM-3238: highlight the target card while the chip is pointed at or focused. */
	function hover(on: boolean) {
		if (!view) return;
		const t = thenTarget(value);
		if (on && t !== null) {
			view.hover = t;
			lit = t;
		} else if (!on) {
			if (lit !== null && view.hover === lit) view.hover = null;
			lit = null;
		}
	}

	/**
	 * IMM-3238: the chip's tooltip names the route as well as its target ("Stop: End"). FlowGraph labels an End connector
	 * only for the last card of its row; for a step in the middle of a group that label is hidden, so the chip (on the
	 * outcome's row, with this tooltip and its accessible name) is what carries the outcome's name there.
	 */
	const title = $derived(`${name}: ${choices.find((c) => c.value === current)?.label ?? ''}`);
</script>

{#if shown}
	<label class="then" class:own={showLabel}>
		{#if showLabel}<span>{label}</span>{/if}
		<select
			bind:this={select}
			class="chip"
			aria-label={aria}
			data-testid={testid}
			data-route={route}
			data-then-kind={kind}
			data-taken={taken ? '' : undefined}
			{title}
			value={current}
			disabled={readonly || !onthen}
			onchange={(e) => pick(e.currentTarget.value)}
			onpointerenter={() => hover(true)}
			onpointerleave={() => hover(false)}
			onfocus={() => hover(true)}
			onblur={() => hover(false)}
		>
			{#each plain as c (c.value)}<option value={c.value}>{c.label}</option>{/each}
			{#if forward.length > 0}
				<optgroup label="Go to step…">
					{#each forward as c (c.value)}<option value={c.value}>→ {c.name ?? c.label}</option>{/each}
				</optgroup>
			{/if}
			{#if back.length > 0}
				<optgroup label="Back to step…">
					{#each back as c (c.value)}<option value={c.value}>↺ {c.name ?? c.label}</option>{/each}
				</optgroup>
			{/if}
		</select>
	</label>
{:else if !readonly && onthen}
	<button type="button" class="then open next-link" class:own={showLabel} data-testid="{testid}-open" data-route={route} data-taken={taken ? '' : undefined} aria-label="{aria}: Next. Change" onclick={openSelect}>{label}: Next</button>
{:else if taken}
	<!-- IMM-3238 (run mode): the route taken was Next; say so where its chip would be. -->
	<span class="then open" class:own={showLabel} data-testid="{testid}-next" data-route={route} data-taken="">{label}: Next</span>
{/if}

<style>
	.then {
		display: inline-flex;
		gap: 0.375rem;
		align-items: center;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	.then.own {
		display: flex;
		padding: 0.125rem 0.5rem 0;
	}

	/* The chip: the target in its kind's tone, forward the step colour, back the repeat colour, End dim. */
	.chip {
		--chip-tone: var(--ink-dim);
		max-width: 10rem;
		padding: 0.05rem 0.375rem;
		border: 1px solid color-mix(in srgb, var(--chip-tone) 45%, transparent);
		border-radius: 999px;
		background: color-mix(in srgb, var(--chip-tone) 10%, var(--page));
		color: var(--chip-tone);
		font: inherit;
		cursor: pointer;
	}

	.chip[data-then-kind='forward'] {
		--chip-tone: var(--tone-blue);
	}

	.chip[data-then-kind='back'] {
		--chip-tone: var(--tone-pink);
	}

	.chip:disabled {
		cursor: default;
		opacity: 1;
	}

	.chip:focus-visible {
		outline: 2px solid var(--chip-tone);
		outline-offset: 1px;
	}

	/* IMM-3238 (run mode): the route the latest execution took. */
	[data-taken] {
		font-weight: var(--font-semibold);
	}

	.chip[data-taken] {
		border-width: 2px;
		border-color: var(--tone-green);
	}

	span.open[data-taken] {
		color: var(--tone-green);
	}

	.open {
		justify-self: start;
		align-self: flex-start;
		border: none;
		background: transparent;
		font-family: inherit;
	}

	/* IMM-3238: `.next-link` is the hook FlowGraph's `quietNext` uses to show the link only on a hovered or focused card. */
	button.open {
		cursor: pointer;
		text-decoration: underline dotted;
		text-underline-offset: 0.2em;
	}

	button.open:hover,
	button.open:focus-visible {
		color: var(--ink);
	}
</style>
