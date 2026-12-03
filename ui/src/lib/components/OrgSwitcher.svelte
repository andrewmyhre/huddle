<script lang="ts">
	import { tick } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { orgSelection, orgFromPath } from '$lib/orgSelection.svelte';
	import { organizationHref } from '$lib/routing';
	import { readLastSession } from '$lib/lastSession';
	import { sessionHref } from '$lib/sessions';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { isSharedPersonal, orgLabel, switcherGroups } from '$lib/orgLabel';

	// The first item of the main menu (IMM-2599): the organization the user works in, and a menu to switch it.
	// The button holds the organization's initial and its name: the rail shows the initial until it expands (IMM-2602, the
	// CSS), and the name is in the button either way, so it is the button's accessible name.
	const PROJECT_PAGE = /^\/projects\/[^/]+/;
	let { multiOrg = false }: { multiOrg?: boolean } = $props();

	const orgs = $derived(orgSelection.organizations);
	const selected = $derived(orgSelection.selected);
	const userID = $derived(orgSelection.userID);
	// IMM-2737: Personal for the caller's own personal organization, "<owner>'s projects" for one they are a project
	// member of, from the `personal` flag and the user directory, never the stored name.
	const ownerName = (subject: string) => userDirectory.label(subject);
	const nameOf = (o: (typeof orgs)[number]) => orgLabel(o, userID, ownerName);
	const groups = $derived(switcherGroups(orgs, userID, ownerName));
	const ordered = $derived(groups.flat());
	const label = $derived(selected ? nameOf(selected) : 'Choose organization');
	$effect(() => {
		userDirectory.want(orgs.filter((o) => isSharedPersonal(o, userID)).map((o) => o.created_by!));
	});

	let open = $state(false);
	let button = $state<HTMLButtonElement | undefined>();
	let list = $state<HTMLElement | undefined>();
	let pos = $state('');
	const uid = $props.id();

	// With several organizations and none chosen the switcher is open for the user to choose. Focus stays where it is.
	let askedOnce = false;
	$effect(() => {
		if (orgSelection.mustChoose && !askedOnce) {
			askedOnce = true;
			show(false);
		}
	});

	// The popup is in the top layer where the browser has popovers, so the bar's own overflow and fade never clip it.
	function show(focus: boolean) {
		const r = button?.getBoundingClientRect();
		pos = r ? `top:${Math.round(r.bottom) + 4}px;left:${Math.max(8, Math.round(r.left))}px;` : '';
		open = true;
		void tick().then(() => {
			if (list && typeof list.showPopover === 'function' && !list.matches(':popover-open')) list.showPopover();
			if (focus) items()[Math.max(0, ordered.findIndex((o) => o.id === selected?.id))]?.focus();
		});
	}

	function close(refocus: boolean) {
		if (!open) return;
		open = false;
		if (refocus) button?.focus();
	}

	const items = () => Array.from(list?.querySelectorAll<HTMLElement>('[role^="menuitem"]') ?? []);

	function choose(id: string) {
		const from = page.url.pathname;
		const scoped = orgFromPath(from, orgs, multiOrg);
		const before = selected?.id;
		orgSelection.select(id);
		const org = orgs.find((o) => o.id === id);
		close(true);
		// Where a switch lands is always defined (IMM-2796, nav review R6):
		// - a project's page (/projects/<slug>) names a project of the organization chosen before, which the new one may
		//   not have (and the page would flip the choice back): go to the project list, /projects;
		// - the open session (/?session=) belongs to the organization chosen before: the new one's remembered session, or its
		//   Sessions view, /, when it has none (IMM-2861);
		// - a path of another organization (/orgs/..., /{org}/{project}/...) goes to the chosen one's page or Sessions.
		const sessionOpen = from === '/' && page.url.searchParams.has('session');
		// IMM-2861: from the open session, from `/` and from the Sessions list the switch goes straight to where the new
		// organization was left (its remembered session), not through `/`. The New session form (`/?new=1`) is kept.
		const last = before !== id && userID && (sessionOpen || (from === '/' && !page.url.searchParams.has('new'))) ? readLastSession(userID, id) : null;
		if (before !== id && PROJECT_PAGE.test(from)) void goto('/projects');
		else if (last) void goto(sessionHref(last.session));
		else if (sessionOpen && before !== id) void goto('/');
		else if (org && scoped !== null && scoped !== org.slug) void goto(from.startsWith('/orgs/') ? organizationHref(org) : '/');
	}

	function onbuttonkey(e: KeyboardEvent) {
		if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && !open) {
			e.preventDefault();
			show(true);
		}
	}

	function onlistkey(e: KeyboardEvent) {
		const all = items();
		const at = all.indexOf(document.activeElement as HTMLElement);
		if (e.key === 'Escape') {
			e.preventDefault();
			close(true);
		} else if (e.key === 'Tab') {
			close(false);
		} else if (e.key === 'ArrowDown') {
			e.preventDefault();
			all[(at + 1) % all.length]?.focus();
		} else if (e.key === 'ArrowUp') {
			e.preventDefault();
			all[(at - 1 + all.length) % all.length]?.focus();
		} else if (e.key === 'Home') {
			e.preventDefault();
			all[0]?.focus();
		} else if (e.key === 'End') {
			e.preventDefault();
			all[all.length - 1]?.focus();
		}
	}

	function onwindowclick(e: MouseEvent) {
		const t = e.target as Node | null;
		if (open && t && !list?.contains(t) && !button?.contains(t)) close(false);
	}
</script>

<svelte:window onclick={onwindowclick} />

{#if orgSelection.loaded && orgs.length > 0}
	<div class="org-switcher">
		<button
			type="button"
			class="org-button"
			class:choose={orgSelection.mustChoose}
			bind:this={button}
			aria-haspopup="menu"
			aria-expanded={open}
			aria-controls="{uid}-menu"
			title={label}
			onclick={() => (open ? close(false) : show(true))}
			onkeydown={onbuttonkey}
		>
			<span class="org-mark" aria-hidden="true">{label.charAt(0).toUpperCase()}</span>
			<span class="org-name">{label}</span>
			<svg class="org-caret" viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true" focusable="false"><path d="M6 9l6 6 6-6" /></svg>
		</button>
		{#if open}
			<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
			<div id="{uid}-menu" class="org-list" popover="manual" role="menu" aria-label="Organizations" tabindex="-1" style={pos} bind:this={list} onkeydown={onlistkey}>
				{#each groups as group, g (g)}
					{#if g > 0}<hr class="org-divider" />{/if}
					{#each group as o (o.id)}
						<button type="button" role="menuitemradio" aria-checked={o.id === selected?.id} tabindex="-1" onclick={() => choose(o.id)}>{nameOf(o)}</button>
					{/each}
				{/each}
				<a role="menuitem" tabindex="-1" href="/orgs" onclick={() => close(false)}>Create organization</a>
			</div>
		{/if}
	</div>
{:else if orgSelection.loaded}
	<div class="org-switcher"><a class="org-create" href="/orgs">Create organization</a></div>
{/if}
