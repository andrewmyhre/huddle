<script lang="ts">
	import { tick, untrack } from 'svelte';
	import { MAX_SECTION_NAME, SECTION_COLORS, type SectionDraft } from './sections';

	/**
	 * IMM-3259: a section's name at the top-left of its band, in the section's own colour. Editing: a click turns the name
	 * into a field (Enter or leaving keeps it, Escape puts it back, a blank name is not taken), and the swatch beside it
	 * opens the palette: one button per colour, named, moved between with the arrow keys, Enter or Space picks, Escape
	 * closes. The palette's last button deletes the section (its steps join the one above). Read-only shows the name only.
	 */
	let {
		section,
		editable,
		autofocus = false,
		onrename,
		onrecolor,
		onremove
	}: {
		section: SectionDraft;
		editable: boolean;
		/** Opens the name for editing when it first shows (a section just added). */
		autofocus?: boolean;
		onrename: (name: string) => void;
		onrecolor: (color: string) => void;
		onremove: () => void;
	} = $props();

	let editing = $state(false);
	let draft = $state('');
	let open = $state(false);
	let root: HTMLElement | undefined = $state();
	let field: HTMLInputElement | undefined = $state();
	let swatchButton: HTMLButtonElement | undefined = $state();

	const label = (c: string) => c.charAt(0).toUpperCase() + c.slice(1);

	async function edit() {
		if (!editable) return;
		draft = section.name;
		editing = true;
		await tick();
		field?.focus();
		field?.select();
	}

	function commit() {
		if (!editing) return;
		editing = false;
		const name = draft.trim();
		if (name !== '' && name !== section.name) onrename(name);
	}

	// Once, when the section first shows as just added (not again when its name changes).
	let opened = false;
	$effect(() => {
		if (autofocus && editable && !opened) {
			opened = true;
			untrack(() => void edit());
		}
	});

	async function toggle() {
		open = !open;
		if (open) {
			await tick();
			(root?.querySelector<HTMLElement>('[role="radio"][aria-checked="true"]') ?? root?.querySelector<HTMLElement>('[role="radio"]'))?.focus();
		}
	}

	function close(refocus: boolean) {
		open = false;
		if (refocus) swatchButton?.focus();
	}

	/** Arrow keys, Home and End move between the swatches; Escape closes the palette. */
	function swatchKey(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			close(true);
			return;
		}
		const buttons = [...(root?.querySelectorAll<HTMLElement>('[role="radio"]') ?? [])];
		const at = buttons.indexOf(e.target as HTMLElement);
		if (at < 0) return;
		const to = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? at + 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? at - 1 : e.key === 'Home' ? 0 : e.key === 'End' ? buttons.length - 1 : null;
		if (to === null) return;
		e.preventDefault();
		buttons[(to + buttons.length) % buttons.length].focus();
	}

	function pick(color: string) {
		if (color !== section.color) onrecolor(color);
		close(true);
	}

	/** A press outside the label closes the palette. */
	function away(e: PointerEvent) {
		if (open && root && !root.contains(e.target as Node)) open = false;
	}
</script>

<svelte:window onpointerdown={away} />

<div class="label" bind:this={root} style:--tone="var(--tone-{section.color})" data-testid="section-label" data-section={section.key}>
	{#if editable}
		<button type="button" class="swatch" bind:this={swatchButton} aria-label="Colour of section {section.name}: {label(section.color)}" aria-haspopup="true" aria-expanded={open} onclick={toggle}></button>
		{#if editing}
			<input class="name-field" bind:this={field} bind:value={draft} maxlength={MAX_SECTION_NAME} aria-label="Section name" onblur={commit} onkeydown={(e) => {
				if (e.key === 'Enter') {
					e.preventDefault();
					commit();
				} else if (e.key === 'Escape') {
					e.preventDefault();
					e.stopPropagation();
					editing = false;
				}
			}} />
		{:else}
			<button type="button" class="name editable" title="Rename this section" onclick={edit}>{section.name}</button>
		{/if}
	{:else}
		<span class="name">{section.name}</span>
	{/if}
	{#if open}
		<div class="palette" role="radiogroup" aria-label="Colour of section {section.name}" tabindex="-1" onkeydown={swatchKey}>
			{#each SECTION_COLORS as color (color)}
				<button type="button" class="chip" role="radio" aria-checked={section.color === color} aria-label={label(color)} title={label(color)} style:--tone="var(--tone-{color})" onclick={() => pick(color)}></button>
			{/each}
			<button type="button" class="remove" onclick={() => { close(false); onremove(); }}>Delete section</button>
		</div>
	{/if}
</div>

<style>
	.label {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 0.35rem;
		max-width: 100%;
		min-width: 0;
		color: var(--tone);
		font-size: var(--text-s);
		font-variant: small-caps;
		font-weight: var(--font-semibold);
		letter-spacing: 0.04em;
		line-height: 1.2;
	}

	.name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.name.editable {
		padding: 0;
		border: 0;
		background: none;
		color: inherit;
		font: inherit;
		letter-spacing: inherit;
		cursor: text;
	}

	.name.editable:hover,
	.name.editable:focus-visible {
		text-decoration: underline dotted;
	}

	.name-field {
		min-width: 6rem;
		max-width: 100%;
		padding: 0 0.25rem;
		border: 1px solid var(--tone);
		border-radius: 4px;
		background: var(--page);
		color: var(--tone);
		font: inherit;
		letter-spacing: inherit;
	}

	.swatch,
	.chip {
		flex: none;
		width: 0.8rem;
		height: 0.8rem;
		padding: 0;
		border: 1.5px solid var(--tone);
		border-radius: 50%;
		background: color-mix(in srgb, var(--tone) 35%, transparent);
		cursor: pointer;
	}

	.palette {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 5;
		display: flex;
		flex-wrap: wrap;
		gap: 0.5rem;
		width: max-content;
		max-width: min(16rem, 80vw);
		margin-top: 0.25rem;
		padding: 0.5rem;
		border: 1px solid var(--border);
		border-radius: 8px;
		background: var(--page);
		box-shadow: 0 4px 16px color-mix(in srgb, var(--ink) 18%, transparent);
		font-variant: normal;
	}

	.chip {
		width: 1.5rem;
		height: 1.5rem;
		background: var(--tone);
	}

	.chip[aria-checked='true'] {
		outline: 2px solid var(--ink);
		outline-offset: 2px;
	}

	.remove {
		flex-basis: 100%;
		padding: 0.25rem 0.5rem;
		border: 1px solid var(--border);
		border-radius: 6px;
		background: none;
		color: var(--red);
		font: inherit;
		font-size: var(--text-s);
		cursor: pointer;
	}

	@media (pointer: coarse) {
		.swatch,
		.chip {
			min-width: 1.5rem;
			min-height: 1.5rem;
		}
	}
</style>
