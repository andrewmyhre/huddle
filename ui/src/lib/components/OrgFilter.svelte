<script lang="ts">
	import { tick } from 'svelte';
	import { ALL_ORGANIZATIONS } from '$lib/orgFilter.svelte';

	/**
	 * The organization filter (IMM-2715, epic IMM-2598): a link-styled button naming the selected scope ("Acme" or
	 * "All Organizations"). Activating it swaps it, in place, for a combobox: a text input that filters a listbox of
	 * "All Organizations" (first) and the user's organizations, by name, case-insensitive. Choosing an option (click,
	 * tap or Enter) returns to the link with that scope; Escape returns to it keeping the old one. ARIA combobox
	 * pattern, with focus staying in the input and `aria-activedescendant` naming the highlighted option.
	 */
	let {
		organizations,
		value,
		onchange,
		allowAll = true
	}: {
		/** The organizations the user belongs to. */
		organizations: readonly { id: string; name: string }[];
		/** An organization id, or ALL_ORGANIZATIONS. */
		value: string;
		onchange: (value: string) => void;
		/** Whether "All Organizations" is offered (the Projects page's view filter); the New session page picks one organization (IMM-2756). */
		allowAll?: boolean;
	} = $props();

	const uid = $props.id();
	const ALL_LABEL = 'All Organizations';
	const options = $derived(allowAll ? [{ id: ALL_ORGANIZATIONS, name: ALL_LABEL }, ...organizations] : [...organizations]);
	const nameOf = (id: string) => (id === ALL_ORGANIZATIONS ? ALL_LABEL : (organizations.find((o) => o.id === id)?.name ?? (allowAll ? ALL_LABEL : '')));

	let open = $state(false);
	let query = $state('');
	let active = $state(0);
	let link: HTMLButtonElement | undefined = $state();
	let input: HTMLInputElement | undefined = $state();

	const shown = $derived.by(() => {
		const q = query.trim().toLowerCase();
		return q ? options.filter((o) => o.name.toLowerCase().includes(q)) : options;
	});
	const activeOption = $derived(shown[active]);

	async function show() {
		query = '';
		active = Math.max(0, options.findIndex((o) => o.id === value));
		open = true;
		await tick();
		input?.focus();
	}

	async function close(refocus: boolean) {
		open = false;
		if (!refocus) return;
		await tick();
		link?.focus();
	}

	function choose(id: string) {
		if (id !== value) onchange(id);
		void close(true);
	}

	function onKey(e: KeyboardEvent) {
		switch (e.key) {
			case 'ArrowDown':
				e.preventDefault();
				if (shown.length) active = Math.min(active + 1, shown.length - 1);
				break;
			case 'ArrowUp':
				e.preventDefault();
				if (shown.length) active = Math.max(active - 1, 0);
				break;
			case 'Enter':
				e.preventDefault();
				if (activeOption) choose(activeOption.id);
				break;
			case 'Escape':
				// Escape closes the combobox only.
				e.preventDefault();
				e.stopPropagation();
				void close(true);
				break;
		}
	}

	function onFocusOut(e: FocusEvent) {
		// Only the input leaving counts: a browser also reports the link's own removal, as focus leaves it to open.
		if (e.target !== input) return;
		const to = e.relatedTarget as Node | null;
		if (!to || !(e.currentTarget as HTMLElement).contains(to)) open = false;
	}

	// Typing narrows the list: the highlight goes back to its top.
	function onInput() {
		active = 0;
	}
</script>

<div class="org-filter" onfocusout={open ? onFocusOut : undefined}>
	{#if !open}
		<button type="button" class="link" bind:this={link} aria-haspopup="listbox" aria-label="{allowAll ? 'Showing' : 'Organization'}: {nameOf(value)}" onclick={show}>{nameOf(value)}</button>
	{:else}
		<input
			bind:this={input}
			bind:value={query}
			class="filter"
			type="text"
			role="combobox"
			aria-label="Filter organizations"
			aria-autocomplete="list"
			aria-expanded="true"
			aria-controls="{uid}-list"
			aria-activedescendant={activeOption ? `${uid}-opt-${activeOption.id}` : undefined}
			autocomplete="off"
			autocapitalize="off"
			spellcheck="false"
			placeholder="Filter organizations"
			onkeydown={onKey}
			oninput={onInput}
		/>
		<ul id="{uid}-list" class="list" role="listbox" aria-label="Organizations">
			{#each shown as o, i (o.id)}
				<!-- Focus stays in the input; the option is chosen by pointer here and by Enter there. -->
				<!-- svelte-ignore a11y_click_events_have_key_events -->
				<li
					id="{uid}-opt-{o.id}"
					role="option"
					aria-selected={o.id === value}
					class:active={i === active}
					data-all={o.id === ALL_ORGANIZATIONS ? '' : undefined}
					onmousedown={(e) => e.preventDefault()}
					onmousemove={() => (active = i)}
					onclick={() => choose(o.id)}
				>{o.name}</li>
			{/each}
		</ul>
		{#if shown.length === 0}<p class="none" role="status">No organization matches.</p>{/if}
	{/if}
</div>

<style>
	.org-filter {
		display: grid;
		gap: 0.25rem;
		min-width: 0;
	}

	.link {
		display: inline-flex;
		align-items: center;
		justify-self: start;
		max-width: 100%;
		min-height: var(--touch, 44px);
		padding: 0;
		border: 0;
		background: none;
		font: inherit;
		font-weight: 600;
		color: var(--accent-text);
		text-decoration: underline;
		cursor: pointer;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.filter {
		font: inherit;
		width: 100%;
		min-width: 0;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		border: 1px solid var(--accent-text);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		box-sizing: border-box;
	}

	.list {
		list-style: none;
		margin: 0;
		padding: 0;
		max-height: 14rem;
		overflow-y: auto;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: var(--page);
	}

	li {
		display: flex;
		align-items: center;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		overflow-wrap: anywhere;
		cursor: pointer;
	}

	li[aria-selected='true'] {
		font-weight: 600;
	}

	li[aria-selected='true']::after {
		content: '✓';
		margin-left: auto;
		padding-left: 0.5rem;
	}

	li.active {
		background: color-mix(in srgb, var(--accent) 18%, transparent);
	}

	.none {
		margin: 0;
		color: var(--ink-dim);
	}
</style>
