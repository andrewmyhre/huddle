<script lang="ts">
	import { tick } from 'svelte';
	import { CARD_KINDS, type CardKind } from './flow';

	/**
	 * IMM-3252: a step card's type selector, at its top left: the kind's glyph and short label as a button that opens a
	 * menu of Regular step, Approval gate and Workflow step, the current one checked. Picking another switches the step
	 * (one undo entry, no dialog). Keyboard: Enter, Space or the down arrow opens it on the checked item; the arrows,
	 * Home and End move; Escape or Tab closes it; focus goes back to the button, on the card the switch draws (a
	 * Workflow step is another card). The caller leaves it out in run mode and read-only.
	 */
	let { kind, name, stepId, onpick }: { kind: CardKind; name: string; stepId: string; onpick: (kind: CardKind) => void } = $props();

	let open = $state(false);
	let wrap: HTMLDivElement | undefined = $state();
	let button: HTMLButtonElement | undefined = $state();
	const current = $derived(CARD_KINDS.find((k) => k.value === kind) ?? CARD_KINDS[0]);

	const items = () => [...(wrap?.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]') ?? [])];

	async function show() {
		open = true;
		await tick();
		const all = items();
		(all.find((b) => b.getAttribute('aria-checked') === 'true') ?? all[0])?.focus();
	}

	function close(refocus = true) {
		open = false;
		if (refocus) button?.focus();
	}

	async function pick(next: CardKind) {
		open = false;
		if (next !== kind) onpick(next);
		await tick();
		// A switch to or from a Workflow step draws another card: focus its selector.
		const back = button?.isConnected ? button : document.querySelector<HTMLButtonElement>(`[data-kind-trigger="${CSS.escape(stepId)}"]`);
		back?.focus();
	}

	function buttonKey(e: KeyboardEvent) {
		if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
			e.preventDefault();
			void show();
		}
	}

	function menuKey(e: KeyboardEvent) {
		const all = items();
		const at = all.indexOf(document.activeElement as HTMLButtonElement);
		const go = (i: number) => {
			e.preventDefault();
			all[(i + all.length) % all.length]?.focus();
		};
		if (e.key === 'ArrowDown') go(at + 1);
		else if (e.key === 'ArrowUp') go(at - 1);
		else if (e.key === 'Home') go(0);
		else if (e.key === 'End') go(all.length - 1);
		else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			close();
		} else if (e.key === 'Tab') close(false);
	}

	function outside(e: PointerEvent) {
		if (open && wrap && e.target instanceof Node && !wrap.contains(e.target)) close(false);
	}
</script>

<svelte:window onpointerdown={outside} />

{#snippet glyph(k: CardKind)}
	{#if k === 'approval'}
		<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M2.5 14V3M13.5 14V3M2.5 5.5h11M2.5 10h11M6.2 5.5v4.5M9.8 5.5v4.5" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" /></svg>
	{:else if k === 'workflow'}
		<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><rect x="2" y="2.5" width="8" height="7" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.6" /><rect x="6" y="6.5" width="8" height="7" rx="1.5" fill="none" stroke="currentColor" stroke-width="1.6" /></svg>
	{:else}
		<svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><rect x="2" y="2.5" width="12" height="11" rx="2" fill="none" stroke="currentColor" stroke-width="1.6" /><path d="M5 6.5h6M5 9.5h4" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" /></svg>
	{/if}
{/snippet}

<div class="kind-menu" data-kind={kind} bind:this={wrap}>
	<button
		bind:this={button}
		type="button"
		class="trigger"
		data-kind-trigger={stepId}
		data-testid="kind-trigger"
		aria-label="Type of {name}: {current.menu}. Change type"
		aria-haspopup="menu"
		aria-expanded={open}
		onkeydown={buttonKey}
		onclick={() => (open ? close() : void show())}>
		{@render glyph(kind)}
		<span>{current.label}</span>
		<svg class="caret" viewBox="0 0 16 16" width="10" height="10" aria-hidden="true"><path d="M4 6l4 4 4-4" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" /></svg>
	</button>
	{#if open}
		<!-- svelte-ignore a11y_interactive_supports_focus -->
		<div class="menu" role="menu" aria-label="Step type" tabindex="-1" onkeydown={menuKey}>
			{#each CARD_KINDS as k (k.value)}
				<button type="button" class="menu-item" role="menuitemradio" aria-checked={k.value === kind} data-kind={k.value} onclick={() => void pick(k.value)}>
					{@render glyph(k.value)}
					<span>{k.menu}</span>
					{#if k.value === kind}<svg class="check" viewBox="0 0 16 16" width="12" height="12" aria-hidden="true"><path d="M3.5 8.5l3 3 6-7" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" /></svg>{/if}
				</button>
			{/each}
		</div>
	{/if}
</div>

<style>
	.kind-menu {
		position: relative;
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		justify-self: start;
	}

	.trigger {
		display: inline-flex;
		align-items: center;
		gap: var(--space-xxs);
		min-height: 1.75rem;
		padding: 0 var(--space-xxs);
		border: 1px solid transparent;
		border-radius: var(--radius-xs);
		background: transparent;
		color: var(--kind-colour, var(--wf-step));
		font: inherit;
		font-size: var(--text-s);
		font-weight: var(--font-semibold);
		letter-spacing: 0.02em;
		text-transform: uppercase;
		cursor: pointer;
	}

	.kind-menu[data-kind='approval'] {
		--kind-colour: var(--wf-gate, var(--tone-orange));
	}

	.kind-menu[data-kind='workflow'] {
		--kind-colour: var(--wf-workflow, var(--tone-blue));
	}

	.trigger:hover,
	.trigger:focus-visible,
	.trigger[aria-expanded='true'] {
		border-color: var(--divider);
		background: var(--hover);
	}

	.caret {
		opacity: 0.7;
	}

	.menu {
		position: absolute;
		top: calc(100% + 0.25rem);
		left: 0;
		z-index: 3;
		min-width: 11rem;
		padding: 0.1875rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-xs);
		background: var(--page);
		box-shadow: 0 4px 12px var(--shadow);
	}

	.menu-item {
		display: flex;
		align-items: center;
		gap: 0.375rem;
		width: 100%;
		padding: var(--space-xxs) 0.375rem;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		font-size: var(--text-s);
		text-align: left;
		white-space: nowrap;
		cursor: pointer;
	}

	.menu-item[data-kind='prompt'] svg:first-child {
		color: var(--wf-step);
	}

	.menu-item[data-kind='approval'] svg:first-child {
		color: var(--wf-gate, var(--tone-orange));
	}

	.menu-item[data-kind='workflow'] svg:first-child {
		color: var(--wf-workflow, var(--tone-blue));
	}

	.check {
		margin-left: auto;
	}

	.menu-item:hover,
	.menu-item:focus-visible {
		background: var(--hover);
	}

	@media (pointer: coarse) {
		.trigger,
		.menu-item {
			min-height: var(--touch, 44px);
		}
	}
</style>
