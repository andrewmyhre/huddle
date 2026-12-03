<script lang="ts">
	import { tick } from 'svelte';
	import { shownTitle } from '$lib/sessions';

	/**
	 * The session's title (IMM-2610), editable in place for the person who started the session and a project manager.
	 * The title is itself the control (IMM-2646): a focusable button named "Rename session: <title>", with no permanent
	 * edit button. Focus shows a pencil over the title's end (in space the title always reserves, so nothing moves) and
	 * blur hides it; activating the title opens a field, Enter or leaving it saves, Escape cancels, and a refusal is
	 * said under the field with the field kept open. Everyone else gets the plain heading and no control (the server
	 * refuses them too).
	 */
	let {
		title,
		canRename = false,
		projectName = '',
		save,
		heading = $bindable()
	}: {
		title: string;
		canRename?: boolean;
		/** The project's name (IMM-2669): shown in place of a title the session does not have. Rename still starts from an empty field. */
		projectName?: string;
		/** Saves the new title (trimmed, not empty, changed); a refusal throws. */
		save: (title: string) => Promise<void>;
		/** The heading, for the thread's focus fallback. */
		heading?: HTMLElement | undefined;
	} = $props();

	const MAX = 200;
	let editing = $state(false);
	let draft = $state('');
	let error = $state('');
	let saving = $state(false);
	let input: HTMLInputElement | undefined = $state();
	let control: HTMLButtonElement | undefined = $state();
	// The title control has focus: the pencil overlay shows (and hides on blur).
	let focused = $state(false);
	// Escape ends the edit (editing is false at once), so the blur that removing the field causes saves nothing.

	// An untitled session shows its project's name (IMM-2669); the name is a stand-in, never the title itself.
	const untitled = $derived(title.trim() === '');
	const shown = $derived(shownTitle(title, projectName));
	const label = $derived(
		untitled ? (projectName.trim() === '' ? 'Rename untitled session' : `Rename untitled session (${projectName.trim()})`) : `Rename session: ${title}`
	);

	async function begin() {
		draft = untitled ? '' : title;
		error = '';
		editing = true;
		await tick();
		input?.focus();
		input?.select();
	}

	/** Leaves the field. Focus goes back to the title only when the keyboard ended the edit (Enter or Escape): leaving the field by clicking or tapping elsewhere must not pull focus back from where the person went. */
	async function end(refocus: boolean) {
		editing = false;
		error = '';
		await tick();
		if (refocus) control?.focus();
	}

	async function commit(refocus: boolean) {
		if (saving || !editing) return;
		const next = draft.trim();
		if (next === title.trim()) return void (await end(refocus));
		if (next === '') {
			error = 'A title is required.';
			return;
		}
		if ([...next].length > MAX || /\p{Cc}/u.test(next)) {
			error = `A title is at most ${MAX} characters, on one line.`;
			return;
		}
		saving = true;
		try {
			await save(next);
			saving = false;
			await end(refocus);
		} catch (e) {
			saving = false;
			error = e instanceof Error && e.message ? e.message : 'Could not rename the session.';
			await tick();
			input?.focus();
		}
	}

	function keydown(e: KeyboardEvent) {
		if (e.key === 'Enter') {
			e.preventDefault();
			void commit(true);
		} else if (e.key === 'Escape') {
			e.preventDefault();
			void end(true);
		}
	}
</script>

{#snippet pencil(shown: boolean)}
	{#if shown}
		<svg class="pencil" data-testid="title-pencil" viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 20h9" /><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z" /></svg>
	{/if}
{/snippet}

{#if editing}
	<div class="edit">
		<div class="field">
		<input
			bind:this={input}
			bind:value={draft}
			type="text"
			aria-label="Session title"
			aria-invalid={error ? 'true' : undefined}
			aria-describedby={error ? 'session-title-error' : undefined}
			maxlength={MAX}
			disabled={saving}
			onkeydown={keydown}
			onblur={() => void commit(false)} />
		{@render pencil(true)}
		</div>
		{#if error}<p id="session-title-error" class="error" role="alert">{error}</p>{/if}
	</div>
{:else}
	<div class="show">
		<h2 tabindex="-1" bind:this={heading}>
			{#if canRename}<button
				bind:this={control}
					type="button"
					class="title"
					aria-label={label}
					onfocus={() => (focused = true)}
					onblur={() => (focused = false)}
					onclick={() => void begin()}>
					{shown}{@render pencil(focused)}
				</button>{:else}{shown}{/if}
		</h2>
	</div>
{/if}

<style>
	.show {
		min-width: 0;
	}

	h2 {
		font-size: 1.2rem;
		overflow-wrap: anywhere;
		margin: 0;
	}

	h2:focus {
		outline: none;
	}

	/* The title is the control: it looks like the heading, with its end reserved for the pencil, which only focus shows
	   (an absolutely placed icon, so showing it moves nothing and cannot push the row under the menu). */
	.title {
		position: relative;
		display: block;
		max-width: 100%;
		min-height: var(--touch, 44px);
		box-sizing: border-box;
		padding: 0 1.75rem 0 0;
		background: none;
		border: none;
		color: inherit;
		font: inherit;
		text-align: start;
		cursor: text;
		overflow-wrap: anywhere;
	}

	.pencil {
		position: absolute;
		inset-inline-end: 0.25rem;
		top: 50%;
		transform: translateY(-50%);
		color: var(--accent-text);
		pointer-events: none;
	}

	.field {
		position: relative;
	}

	.field .pencil {
		inset-inline-end: 0.5rem;
	}

	.edit input {
		width: 100%;
		box-sizing: border-box;
		min-height: var(--touch, 44px);
		padding-inline-end: 2rem;
		font: inherit;
		font-size: 1.2rem;
		font-weight: 600;
	}

	.error {
		color: var(--red);
		margin: 0.25rem 0 0;
	}
</style>
