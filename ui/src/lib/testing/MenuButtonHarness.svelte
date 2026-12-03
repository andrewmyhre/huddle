<script lang="ts">
	// A bare component around the shared menu button helper (IMM-2808), for its own tests.
	import { MenuButton, type MenuButtonOptions } from '$lib/menuButton.svelte';

	let {
		options = {},
		items = ['One', 'Two', 'Three'],
		radio = false,
		checked = -1,
		focus = 'first'
	}: {
		options?: MenuButtonOptions;
		items?: string[];
		/** Items are menuitemradio, the one at `checked` marked. */
		radio?: boolean;
		checked?: number;
		focus?: 'first' | 'last' | 'current' | null;
	} = $props();

	// The options are read once, at creation, by design.
	// svelte-ignore state_referenced_locally
	const mb = new MenuButton(options);
</script>

<button type="button" data-testid="outside">elsewhere</button>
<button type="button" data-testid="again" onclick={() => void mb.show('last')}>again</button>
<button type="button" data-testid="shut" onclick={() => mb.close(false)}>shut</button>
<!-- Closes with a refocus and records, in the same turn, whether focus is already back on the trigger. -->
<button
	type="button"
	data-testid="shut-probe"
	onclick={(e) => {
		mb.close(true);
		e.currentTarget.dataset.sync = String(document.activeElement === mb.trigger);
	}}>shut-probe</button
>
<button
	type="button"
	data-testid="trigger"
	aria-haspopup="menu"
	aria-expanded={mb.open}
	bind:this={mb.trigger}
	onclick={() => mb.toggle(focus)}
	onkeydown={mb.onTriggerKey}>menu</button
>
{#if mb.open}
	<div bind:this={mb.menu} role="menu" aria-label="Test menu" tabindex="-1" data-testid="menu" onkeydown={mb.onMenuKey}>
		{#each items as item, i (item)}
			{#if radio}
				<button type="button" role="menuitemradio" aria-checked={i === checked} tabindex="-1">{item}</button>
			{:else}
				<button type="button" role="menuitem" tabindex="-1">{item}</button>
			{/if}
		{/each}
	</div>
{/if}
