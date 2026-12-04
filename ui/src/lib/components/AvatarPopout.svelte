<script lang="ts">
	import { tick } from 'svelte';
	import { Avatar } from '@andrewmyhre/web-base-ui';
	import { signOut, type Me } from '$lib/api';
	import { themeStore } from '$lib/theme.svelte';
	import { onGoToOpening } from '$lib/goTo';
	import type { Theme } from '$lib/theme';
	import PalettePicker from './PalettePicker.svelte';

	/**
	 * The footer's avatar and its popout (IMM-2940, step C of IMM-2937): the signed-in user's name and email, the theme
	 * choice (the server-backed themeStore; Auto is the `system` theme), a Theme item that opens the palette picker (IMM-3063; the one avatar menu, the top-right one is gone), a link to Account and Log out. The popout
	 * closes on Escape and on a pointer down outside it (the avatar is inside, so its own tap toggles), and when the
	 * go-to switcher opens, so the two never fight over Escape. Focus moves into the panel on open and returns to the
	 * avatar on Escape or a close from inside. Log out ends the session on the API, then loads `/` in full, which shows
	 * the "not signed in" page with its Sign in button (as routes/+page.svelte does). Loading `/auth/google` directly
	 * would sign straight back in through the server's account chooser.
	 */
	let {
		me,
		afterLogout = (href: string) => window.location.assign(href)
	}: { me: Me; afterLogout?: (href: string) => void } = $props();

	/** Where a signed-out browser lands: the app's root, which shows the sign-in button. */
	const SIGNED_OUT_HREF = '/';

	const CHOICES: { value: Theme; label: string }[] = [
		{ value: 'light', label: 'Light' },
		{ value: 'dark', label: 'Dark' },
		{ value: 'system', label: 'Auto' }
	];

	let open = $state(false);
	let saveError = $state('');
	let logoutError = $state('');
	let loggingOut = $state(false);
	let wrap: HTMLDivElement | undefined = $state();
	let trigger: HTMLButtonElement | undefined = $state();
	let panel: HTMLDivElement | undefined = $state();
	let paletteOpen = $state(false);

	async function show() {
		open = true;
		await tick();
		panel?.querySelector<HTMLElement>('.theme-choice[aria-pressed="true"]')?.focus();
	}

	/** Closes the panel. Only a close from inside (Escape) puts focus back on the avatar; an outside tap keeps the tap's own focus. */
	function close(restoreFocus: boolean) {
		if (!open) return;
		open = false;
		if (restoreFocus) trigger?.focus();
	}

	/** Closes the popout without taking focus back (the picker is a modal that takes it), then opens the picker. */
	function openPalette() {
		close(false);
		paletteOpen = true;
	}

	/** The picker's Close and Escape put focus back on the avatar, where the popout was opened from. */
	function closePalette() {
		paletteOpen = false;
		trigger?.focus();
	}

	function toggle() {
		if (open) close(true);
		else void show();
	}

	$effect(() => onGoToOpening(() => close(false)));

	$effect(() => {
		if (!open) return;
		// Capture phase on the window: Escape must reach this before the left pane's own Escape (phone) does.
		const onKey = (e: KeyboardEvent) => {
			if (e.key !== 'Escape') return;
			e.preventDefault();
			e.stopPropagation();
			close(true);
		};
		const onPointer = (e: PointerEvent) => {
			const target = e.target as Node | null;
			if (target && wrap?.contains(target)) return;
			close(false);
		};
		window.addEventListener('keydown', onKey, true);
		window.addEventListener('pointerdown', onPointer, true);
		return () => {
			window.removeEventListener('keydown', onKey, true);
			window.removeEventListener('pointerdown', onPointer, true);
		};
	});

	function choose(theme: Theme) {
		saveError = '';
		themeStore.set(theme).catch(() => {
			saveError = 'The theme could not be saved. It is back to your last saved choice.';
		});
	}

	async function logOut() {
		loggingOut = true;
		logoutError = '';
		try {
			await signOut();
		} catch {
			loggingOut = false;
			logoutError = 'Could not log out. Try again.';
			return;
		}
		afterLogout(SIGNED_OUT_HREF);
	}
</script>

<div class="avatar-popout" bind:this={wrap}>
	<button
		bind:this={trigger}
		type="button"
		class="trigger"
		aria-label="Account menu"
		aria-haspopup="dialog"
		aria-expanded={open}
		aria-controls={open ? 'avatar-panel' : undefined}
		title="Account"
		data-testid="avatar-trigger"
		onclick={toggle}
	>
		<Avatar name={me.name || me.email || '?'} avatar={me.avatar} size={32} />
	</button>
	{#if open}
		<div bind:this={panel} id="avatar-panel" class="panel" role="dialog" aria-label="Account" data-testid="avatar-panel">
			<div class="who">
				<p class="name">{me.name}</p>
				{#if me.email}<p class="email">{me.email}</p>{/if}
			</div>
			<div class="themes" role="group" aria-label="Theme">
				{#each CHOICES as choice (choice.value)}
					<button
						type="button"
						class="theme-choice"
						aria-pressed={themeStore.current === choice.value}
						onclick={() => choose(choice.value)}
					>{choice.label}</button>
				{/each}
			</div>
			{#if saveError}<p class="error" role="alert">{saveError}</p>{/if}
			<button type="button" class="item" onclick={openPalette}>Theme</button>
			<a class="item" href="/account" onclick={() => close(false)}>Account</a>
			<button type="button" class="item logout" disabled={loggingOut} onclick={logOut}>Log out</button>
			{#if logoutError}<p class="error" role="alert">{logoutError}</p>{/if}
		</div>
	{/if}
	<PalettePicker open={paletteOpen} onclose={closePalette} />
</div>

<style>
	.avatar-popout {
		position: relative;
		display: inline-flex;
	}

	.trigger {
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0;
		border: 0;
		border-radius: var(--radius-xs);
		background: transparent;
		color: inherit;
		font: inherit;
		cursor: pointer;
	}

	.trigger:hover {
		background: var(--hover);
	}

	.panel {
		position: absolute;
		bottom: calc(100% + 0.5rem);
		left: 0;
		z-index: 20;
		display: flex;
		flex-direction: column;
		gap: 0.5rem;
		box-sizing: border-box;
		width: min(18rem, calc(100vw - 2rem));
		padding: 0.75rem;
		border: 1px solid var(--divider);
		border-radius: var(--radius-m);
		background: var(--surface-raised);
		color: var(--ink);
	}

	.who {
		min-width: 0;
		padding: 0 0.25rem 0.25rem;
	}

	.name,
	.email {
		margin: 0;
		overflow-wrap: anywhere;
	}

	.name {
		font-weight: 600;
	}

	.email {
		color: var(--ink-dim);
		font-size: 0.9em;
	}

	.themes {
		display: flex;
		gap: 0.375rem;
	}

	.theme-choice {
		flex: 1 1 0;
		min-height: var(--touch, 44px);
		padding: 0 0.5rem;
		border: 1px solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		font: inherit;
		cursor: pointer;
	}

	.theme-choice[aria-pressed='true'] {
		border-color: var(--accent);
		background: var(--accent);
		color: var(--text-on-accent);
	}

	.item {
		display: flex;
		align-items: center;
		box-sizing: border-box;
		width: 100%;
		min-height: var(--touch, 44px);
		padding: 0 0.5rem;
		border: 1px solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		font: inherit;
		text-decoration: none;
		cursor: pointer;
	}

	.item:hover {
		background: var(--hover);
	}

	.item:disabled {
		cursor: progress;
		opacity: 0.6;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
		font-size: 0.9em;
	}
</style>
