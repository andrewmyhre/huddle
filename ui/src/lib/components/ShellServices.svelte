<script lang="ts">
	import { onDestroy, onMount, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { getMe, listOrganizations, type Me } from '$lib/api';
	import { acquireSessions, releaseSessions, sessionsDrops } from '$lib/sessionsStore.svelte';
	import type { SessionsController } from '$lib/sessionsController.svelte';
	import { invitationsIn } from '$lib/invitations';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { goToPages } from '$lib/goToPages';
	import { orgSelection, orgFromPath } from '$lib/orgSelection.svelte';
	import { orgNotice } from '$lib/orgNotice.svelte';
	import { isMultiOrg } from '$lib/routing';
	import { openGoTo, registerGoTo } from '$lib/goTo';
	import { shell } from '$lib/shell.svelte';
	import { isPaletteShortcut } from '$lib/commandPalette';
	import CommandPalette from './CommandPalette.svelte';

	/**
	 * The app's non-visual services, which the old AppMenu carried alongside its entries (IMM-2938): the signed-in
	 * user (/me), the organizations and the selected one, the invitation toast, the organization notice and the Go to
	 * palette with its Ctrl/Cmd-K key. It draws nothing but the two toast regions and the palette sheet. The shell
	 * owns `me` and passes it on to the navigation and the footer; the palette registers itself with the go-to
	 * registry (goTo.ts), so step E replaces it without touching the shell.
	 */
	let { me = $bindable(null) }: { me?: Me | null } = $props();

	// A failed fetch keeps the stored choice (orgSelection.loadFailed) and is retried on the next navigation.
	async function loadOrganizations(userID: string) {
		try {
			orgSelection.load(userID, await listOrganizations());
		} catch {
			orgSelection.loadFailed(userID);
		}
	}

	$effect(() => {
		void page.url.pathname;
		if (me && untrack(() => orgSelection.failed)) void untrack(() => loadOrganizations(me!.id));
	});

	// The first-run ensure (IMM-2737) binds the user as Owner of their new personal organization, so the roles read
	// before it are stale: read /me again when the page says it happened.
	let seenEnsured = orgSelection.ensured;
	$effect(() => {
		const n = orgSelection.ensured;
		if (n === seenEnsured) return;
		seenEnsured = n;
		void getMe()
			.then((m) => {
				if (m) me = m;
			})
			.catch(() => {});
	});

	onMount(() => {
		// The user's organizations come with /me: the selected one (orgSelection) gates Sessions and Projects.
		getMe()
			.then(async (m) => {
				me = m;
				if (!m) {
					orgSelection.clear();
					orgSelection.markSignedOut();
					return;
				}
				await loadOrganizations(m.id);
			})
			.catch(() => {
				me = null;
				orgSelection.clear();
				orgSelection.markMeFailed();
			});
	});

	// ---- The shared sessions list: the invitation toast and the palette read it ----
	let sessions = $state<SessionsController | null>(null);
	// A sign-out drops the shared controller under this holder. Its reference is then a destroyed controller of the
	// user who left, so it is let go (nothing to release: the drop zeroed the holders), and not taken again, since
	// this component's `me` is that user's until the page reloads.
	let seenDrops = sessionsDrops.count;
	let dropped = $state(false);
	$effect(() => {
		if (sessionsDrops.count !== seenDrops) {
			seenDrops = sessionsDrops.count;
			untrack(() => {
				sessions = null;
				dropped = true;
			});
		}
	});
	$effect(() => {
		const want = !!me && orgSelection.hasSelection && !dropped;
		untrack(() => {
			if (want && !sessions) {
				sessions = acquireSessions();
				sessions.start();
			} else if (!want && sessions) {
				releaseSessions();
				sessions = null;
			}
		});
	});
	onDestroy(() => {
		if (sessions) releaseSessions();
	});

	// The Sessions entry's badge counts the open invitations of the selected organization.
	const invites = $derived(sessions ? invitationsIn(sessions.invitations, orgSelection.selectedID) : []);
	$effect(() => {
		shell.invitations = invites.length;
	});

	// What the toast says: the newest arrival of the selected organization that has not been shown away. It is a
	// polite status, so a screen reader reads it without taking focus, and it goes by itself after a while.
	const arrival = $derived(sessions ? invitationsIn(sessions.arrived, orgSelection.selectedID)[0] : undefined);
	const TOAST_MS = 10_000;
	$effect(() => {
		if (!arrival) return;
		userDirectory.want([arrival.invited_by]);
		const t = setTimeout(() => sessions?.clearArrived(), TOAST_MS);
		return () => clearTimeout(t);
	});
	// The toast's View shows the list, where the invitations sit at the top: on the home page it only brings the list
	// forward (a phone shows one pane; a desktop already has it), so the open session stays selected. From any other
	// page it goes home.
	function viewArrival() {
		sessions?.clearArrived();
		if (page.url.pathname === '/') shell.showPane('left');
		else void goto('/');
	}

	// A path of another organization switches the selection to it (IMM-2599), when the path changes or the list arrives.
	$effect(() => {
		const slug = orgFromPath(page.url.pathname, orgSelection.organizations, isMultiOrg(me));
		if (slug) untrack(() => orgSelection.selectBySlug(slug));
	});

	// ---- The Go to palette (IMM-2800): the footer's magnifier or Cmd/Ctrl-K ----
	let paletteOpen = $state(false);
	let paletteOpener: HTMLElement | null = null;
	function openPalette() {
		if (!me) return;
		paletteOpener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
		paletteOpen = true;
	}
	function closePalette(refocus: boolean) {
		paletteOpen = false;
		if (refocus && paletteOpener?.isConnected) paletteOpener.focus();
		paletteOpener = null;
	}
	$effect(() => registerGoTo(openPalette));
	function onWindowKey(e: KeyboardEvent) {
		// Signed out: the key is left to the browser. Signed in it is taken everywhere, text fields included.
		if (!me || !isPaletteShortcut(e)) return;
		e.preventDefault();
		// Through the registry, so whatever hosts the switcher now (step E) gets the key. The palette closes itself
		// on its own Ctrl/Cmd-K; anything else registered handles its own toggling.
		if (paletteOpen) closePalette(true);
		else openGoTo();
	}
	const items = $derived(goToPages(me, orgSelection.hasSelection));
</script>

<svelte:window onkeydown={onWindowKey} />

<!-- Always in the page, so a screen reader that is already watching it reads what arrives. -->
<div class="toast-region" role="status" data-testid="invitation-toast">
	{#if arrival}
		<div class="toast">
			<span class="toast-text">{userDirectory.author(arrival.invited_by)} invited you to {arrival.title || 'Untitled'}</span>
			<button type="button" class="toast-view" onclick={viewArrival}>View</button>
			<button type="button" class="toast-close" aria-label="Close the notice" onclick={() => sessions?.clearArrived()}>×</button>
		</div>
	{/if}
</div>
{#if paletteOpen && me}
	<CommandPalette sessions={sessions?.rows ?? []} pages={items} {me} onclose={closePalette} />
{/if}
<!-- The organization changed without the person choosing it (IMM-2796). Its own region: the invitation toast's stays about invitations. -->
<div class="toast-region org-notice" role="status">
	{#if orgNotice.message}
		<div class="toast" data-testid="org-toast">
			<span class="toast-text">{orgNotice.message}</span>
			<button type="button" class="toast-close" aria-label="Close the notice" onclick={() => orgNotice.clear()}>×</button>
		</div>
	{/if}
</div>
