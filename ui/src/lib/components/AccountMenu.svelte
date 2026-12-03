<script lang="ts">
	import { Avatar, AccountModal } from '@andrewmyhre/web-base-ui';
	import type { Me } from '$lib/api';
	import PalettePicker from './PalettePicker.svelte';

	/**
	 * The avatar menu: a copy of @andrewmyhre/web-base-ui 0.7.0's AccountMenu (dist/components/AccountMenu.svelte, the
	 * version pinned in package.json) with a Theme entry added (IMM-2802), which opens the palette picker. The
	 * library's menu has no slot for another item, so this is its markup and behaviour (focus the first item on open,
	 * Escape closes and returns focus to the avatar, focus returns after a dialog) plus the one button. Its styles are
	 * the global .account-menu rules in app.css, which both share. When the library is upgraded, diff its AccountMenu
	 * against this file; AccountMenu.test.ts pins the behaviour copied and a test fails if a page imports the library's
	 * menu instead, which would silently drop the Theme entry.
	 */
	let { user, onSignOut, showUserId = false }: { user: Me; onSignOut: () => void; showUserId?: boolean } = $props();

	let menuOpen = $state(false);
	let accountOpen = $state(false);
	let paletteOpen = $state(false);
	let trigger: HTMLButtonElement | undefined = $state();
	let firstItem: HTMLButtonElement | undefined = $state();

	async function toggleMenu() {
		menuOpen = !menuOpen;
		if (menuOpen) {
			// Wait for the menu to render before focusing its first item.
			await Promise.resolve();
			firstItem?.focus();
		}
	}

	function closeMenu() {
		menuOpen = false;
		trigger?.focus();
	}

	function openAccount() {
		menuOpen = false;
		accountOpen = true;
	}

	function closeAccount() {
		accountOpen = false;
		trigger?.focus();
	}

	function openPalette() {
		menuOpen = false;
		paletteOpen = true;
	}

	function closePalette() {
		paletteOpen = false;
		trigger?.focus();
	}

	function signOut() {
		menuOpen = false;
		onSignOut();
	}

	function onMenuKeydown(e: KeyboardEvent) {
		if (e.key === 'Escape') {
			e.preventDefault();
			closeMenu();
		}
	}
</script>

<div class="account-menu">
	<button
		bind:this={trigger}
		class="avatar-button"
		type="button"
		aria-label="Account menu for {user.name}"
		aria-haspopup="true"
		aria-expanded={menuOpen}
		aria-controls="account-menu-items"
		onclick={toggleMenu}
	>
		<Avatar name={user.name} avatar={user.avatar} size={36} />
	</button>
	{#if menuOpen}
		<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
		<ul id="account-menu-items" class="account-menu-items" onkeydown={onMenuKeydown}>
			<li><button bind:this={firstItem} type="button" onclick={openAccount}>Account</button></li>
			<li><button type="button" onclick={openPalette}>Theme</button></li>
			<li><button type="button" onclick={signOut}>Sign out</button></li>
		</ul>
	{/if}
</div>

<AccountModal {user} {showUserId} open={accountOpen} onclose={closeAccount} />
<PalettePicker open={paletteOpen} onclose={closePalette} />
