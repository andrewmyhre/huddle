<script lang="ts">
	import { onDestroy, onMount, untrack } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import {
		canCreateSession,
		ApiError,
		canDeleteSession,
		canStopSession,
		ensurePersonalOrganization,
		getMe,
		isGlobalAdmin,
		listOrganizations,
		listProjects,
		projectAccess,
		SIGN_IN_PATH,
		type Me,
		type Organization,
		type Project
	} from '$lib/api';
	import { narrow } from '$lib/narrow.svelte';
	import type { ParticipantsController } from '$lib/components/sessions/participants.svelte';
	import NewSessionForm from '$lib/components/NewSessionForm.svelte';
	import OrganizationForm from '$lib/components/OrganizationForm.svelte';
	import ProjectTabs from '$lib/components/ProjectTabs.svelte';
	import BarTitle from '$lib/components/BarTitle.svelte';
	import AgentSwitcher from '$lib/components/sessions/AgentSwitcher.svelte';
	import PeopleMenu from '$lib/components/sessions/PeopleMenu.svelte';
	import SessionTitle from '$lib/components/sessions/SessionTitle.svelte';
	import Breadcrumb, { type Crumb } from '$lib/components/Breadcrumb.svelte';
	import type { SessionController } from '$lib/components/sessions/sessionController.svelte';
	import SessionView from '$lib/components/SessionView.svelte';
	import { acquireSessions, newSessionAsk, releaseSessions } from '$lib/sessionsStore.svelte';
	import { tabActivity, tabTitle } from '$lib/tabTitle';
	import { invitationsIn } from '$lib/invitations';
	import { isMultiOrg, organizationHref, projectEditHref, projectFilesHref, projectPageHref, type ProjectPage } from '$lib/routing';
	import { forgetLastSession, readLastSession, writeLastSession } from '$lib/lastSession';
	import { legacyFilesLink, newSessionHref, NEW_PARAM, PROJECT_PARAM, selectedSessionID, selectedTab, sessionHref, sessionTabHref } from '$lib/sessions';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import { orgSelection } from '$lib/orgSelection.svelte';
	import { takeSignInReturn } from '$lib/signInReturn';
	import { isOwnPersonal, orgLabel } from '$lib/orgLabel';
	import NewSessionPane from '$lib/components/NewSessionPane.svelte';
	import LeftPane from '$lib/components/LeftPane.svelte';
	import SessionsList from '$lib/components/SessionsList.svelte';
	import SessionsPaneHeader from '$lib/components/SessionsPaneHeader.svelte';
	import { orderSessions } from '$lib/sessionSort';
	import { SessionsPaneList, type PaneSpec } from '$lib/sessionsPaneList.svelte';
	import { sessionSort } from '$lib/sessionSortState.svelte';
	import { filterRows, parseListFilters, resolveListRefs, withFilterParams, withListFilters } from '$lib/sessionFilters';
	import { SessionSelection } from '$lib/sessionSelection.svelte';
	import { sessionViewOptions } from '$lib/sessionViewOptions.svelte';
	import { shell } from '$lib/shell.svelte';
	import { rowReason } from '$lib/bulkActions';

	/**
	 * IMM-2939 (step B of IMM-2937): the Sessions page and the Session page are this one page. The sessions list is the
	 * left pane (`<LeftPane>` below); the selected session fills the main pane, with no close button. The selection is in
	 * the URL (`/?session=<id>`), so a reload or a pasted link opens it; `/sessions` and `/activity` redirect here.
	 *
	 * A bare `/` selects the first session of the list on a desktop (a replaceState, so Back does not trap), so a session
	 * is always open; on a phone it stays bare and the shell shows the list, and a tap opens a session full screen
	 * (docs/app-shell.md). With no session at all the New session form is the main pane's empty state (`/?new=1` is
	 * that form at any time).
	 *
	 * The session pane (IMM-2496, epic IMM-2494) uses the session page's own components. This page also keeps what the old home page
	 * did: the sign-in link for a signed-out visitor, the retry on an error, and the first-run form for a user who is
	 * in no organization yet (the avatar menu is in the side menu footer).
	 */

	type State =
		| { kind: 'loading' }
		| { kind: 'signed-out' }
		| { kind: 'signed-in'; user: Me; organizations: Organization[] | null }
		| { kind: 'error' };

	let view = $state<State>({ kind: 'loading' });
	// What New Session offers; null until read (the button waits). A failed read is `projectsFailed`.
	let projects = $state<Project[] | null>(null);
	let projectsFailed = $state(false);
	// The list the menu's accordion shows too (sessionsStore.svelte.ts): read once for both.
	const sessions = acquireSessions();
	// The pane's own list (IMM-2947): what its scope, state and updated filters ask the server for, with its own reads.
	// The shared list above stays the caller's own open sessions, for the badges, the palette and the tab title.
	const pane = new SessionsPaneList();
	// The search, filters and sort are in the URL (IMM-2943); the sort falls back to the viewer's remembered one.
	const filters = $derived(parseListFilters(page.url.searchParams));
	const sort = $derived(filters.sort ?? sessionSort.current());
	// Every session the list holds, in the viewer's order, and then what the search and filters let through: the first
	// of those is what a bare `/` opens.
	const allListed = $derived(orderSessions(pane.rows, sort));
	const listed = $derived(filterRows(allListed, filters));
	/** A session's address with the pane's search, filters and sort kept, so choosing one does not reset the list. */
	const hrefOf = (id: string) => withFilterParams(sessionHref(id), page.url.searchParams);
	const selection = new SessionSelection();
	/** Read both lists again: after a session was started, or a bulk action or a Delete queued ran. */
	function refreshLists() {
		sessions.refresh();
		pane.refresh();
	}
	const bulkPerms = {
		canStop: (projectID: string, organizationID: string) => canStopSession(me, projectID, organizationID),
		canDelete: (projectID: string, organizationID: string) => canDeleteSession(me, projectID, organizationID)
	};

	async function load() {
		view = { kind: 'loading' };
		try {
			let user = await getMe();
			if (!user) {
				view = { kind: 'signed-out' };
				return;
			}
			const meID = user.id;
			let organizations = await listOrganizations().catch(() => null);
			// First run (IMM-2737): a user with no personal organization of their own gets one, and with no choice made
			// yet it is the one selected, so the New session form for General is what they land on. A refusal
			// (invite-only with no binding, 403) leaves the list as it was: with no organization at all the create
			// form below is the way forward. Any other failure is an error to retry, not a reason to show that form.
			if (organizations !== null && !organizations.some((o) => isOwnPersonal(o, meID))) {
				try {
					const personal = await ensurePersonalOrganization();
					organizations = [personal, ...organizations.filter((o) => o.id !== personal.id)];
					// load() selects the personal organization when no choice is stored, and keeps one that is.
					orgSelection.load(meID, organizations);
					// The account was read before the personal organization existed, and ensure bound the user as its
					// Owner: read it again, or the roles are stale and the page cannot start a session there. The
					// shell's services (ShellServices) read it again on the same event.
					user = (await getMe().catch(() => null)) ?? user;
					orgSelection.markEnsured();
				} catch (e) {
					if (!(e instanceof ApiError && e.status === 403)) throw e;
				}
			}
			// Signed in from a page that sent the visitor to sign in (a shared project or file link): go back there. The
			// sign-in always lands on a bare `/`, so only that address follows it; any other visit just drops the entry.
			// After the first-run ensure, so the user's personal organization exists first. A user in no organization
			// stays for the create form: no project is theirs to see yet.
			const back = takeSignInReturn();
			const fromSignIn = page.url.pathname === '/' && page.url.search === '';
			if (back !== null && fromSignIn && (organizations === null || organizations.length > 0)) {
				await goto(back, { replaceState: true });
				return;
			}
			view = { kind: 'signed-in', user, organizations };
			if (organizations === null || organizations.length > 0) {
				sessions.start();
				pane.start();
				listProjects()
					.then((p) => (projects = p))
					.catch(() => (projectsFailed = true));
			}
		} catch {
			view = { kind: 'error' };
		}
	}

	onMount(() => {
		void load();
		return narrow.watch();
	});
	onDestroy(() => {
		pane.destroy();
		releaseSessions();
	});

	const me = $derived(view.kind === 'signed-in' ? view.user : null);
	const organizations = $derived(view.kind === 'signed-in' ? (view.organizations ?? []) : []);
	// An organization or project the address names by slug is looked up in the lists the page loads, since the listing
	// takes ids; until they are in, the pane holds rather than listing every project's sessions as the filtered ones.
	const refs = $derived(resolveListRefs(filters, organizations, projects ?? [], view.kind === 'signed-in' && view.organizations !== null && projects !== null));
	const spec = $derived<PaneSpec | null>(
		me && !refs.pending ? { mine: filters.scope === 'mine', chips: filters.state, orgID: refs.orgID, projectID: refs.projectID, model: filters.model, updated: filters.updated } : null
	);
	$effect(() => pane.configure(spec));
	// A filter the address names that cannot apply (a slug nothing is called) is dropped, with a note saying why. The note
	// shows only while the filters are those the drop left, so any later change of them clears it.
	// What the note is shown for: the filters in the address (the selected session, which a bare `/` fills in, is not one).
	const filterKey = (q: URLSearchParams) => withFilterParams('/', q);
	let dropped = $state<{ text: string; at: string } | null>(null);
	$effect(() => {
		const drop = refs.drop;
		if (!drop || !refs.notice) return;
		const notice = refs.notice;
		untrack(() => {
			const to = withListFilters(page.url, filters, drop);
			dropped = { text: notice, at: filterKey(new URLSearchParams(to.split('?')[1] ?? '')) };
			void goto(to, { replaceState: true, keepFocus: true, noScroll: true });
		});
	});
	const droppedNote = $derived(dropped && dropped.at === filterKey(page.url.searchParams) ? dropped.text : '');
	// Whether the caller manages the project's sessions (Project Manager or above): they may rename any (IMM-2610).
	const canRenameAnyIn = (projectID: string) => {
		const p = (projects ?? []).find((x) => x.id === projectID);
		return !!p && canDeleteSession(me, projectID, p.organization_id);
	};
	// IMM-2703: the bar's Edit project link shows only to a caller who may edit the open session's project.
	const canEditProject = (projectID: string) => {
		const p = (projects ?? []).find((x) => x.id === projectID);
		return !!p && projectAccess(me).canEdit(p.id, p.organization_id);
	};
	/** Projects where the caller holds Workflows: Run, for the + menu's Run workflow (IMM-3172). */
	// IMM-3236: with the rights the run form's Permission mode choice reads.
	// IMM-3242: projectAccess(me) is built once, not three times per project.
	const runnable = $derived.by(() => {
		const access = projectAccess(me);
		return (projects ?? [])
			.filter((p) => access.canRunWorkflows(p.id, p.organization_id))
			.map((p) => ({ ...p, canReadMode: access.canReadPermissionRules(p.id, p.organization_id), canChooseMode: access.canCreatePermissionRules(p.id, p.organization_id) }));
	});
	const eligible = $derived((projects ?? []).filter((p) => canCreateSession(me, p.id, p.organization_id)));

	// ---- Selection: the URL leads. ----
	const selectedID = $derived(selectedSessionID(page.url.searchParams));
	// The open session's tab (IMM-2557): in the URL too, so a reload or a shared link keeps it.
	const tab = $derived(selectedTab(page.url.searchParams));
	// A bare `/`: no session and no ask for the New session form. It only redirects (below), so it shows no form.
	// Only at `/` itself: this component outlives a navigation by a moment, and must not redirect from the page it is leaving.
	const bareHome = $derived(selectedID === '' && page.url.pathname === '/' && !page.url.searchParams.has(NEW_PARAM));
	// A session just started: its row is not in the list until the next poll, so its project is kept here.
	let started: { id: string; project: Project } | null = $state(null);
	type Target = { id: string; projectID: string; projectName: string; projectSlug: string; organization: string; organizationName: string };
	// The project of the selected session, kept once known so the view does not unmount when its row leaves the list.
	let target: Target | null = $state(null);

	const targetOf = (id: string): Target | null => (target?.id === id ? target : null);

	$effect(() => {
		const id = selectedID;
		const row = sessions.rowOf(id) ?? pane.rowOf(id);
		const fresh = started?.id === id ? started.project : null;
		untrack(() => {
			if (!id) {
				target = null;
				return;
			}
			if (row) target = { id, projectID: row.project.id, projectName: row.project.name, projectSlug: row.project.slug, organization: row.organization.slug, organizationName: row.organization.name };
			else if (fresh) target = { id, projectID: fresh.id, projectName: fresh.name, projectSlug: fresh.slug, organization: fresh.organization_slug, organizationName: orgSelection.organizations.find((o) => o.slug === fresh.organization_slug)?.name ?? '' };
		});
	});

	// An old session Files URL, /?session=<id>&tab=files[&path=][&file=] (IMM-2557), moves to the project's Files tab (IMM-2779):
	// file links never name a session. The folder and file go across; the project is known once the session's row is.
	$effect(() => {
		const link = legacyFilesLink(page.url.searchParams);
		const slug = targetOf(selectedID)?.projectSlug;
		if (link && slug) untrack(() => void goto(projectFilesHref({ slug, organization_slug: targetOf(selectedID)?.organization }, link), { replaceState: true }));
	});

	// A session of another organization switches the selected organization to it (IMM-2599).
	$effect(() => {
		const slug = target?.organization;
		if (slug) untrack(() => orgSelection.selectBySlug(slug));
	});

	// The last session (IMM-2792): the open one is remembered per user and organization, for the organization switcher
	// to reopen. It is written when it LOADS, so a session that never loads is never remembered.
	$effect(() => {
		const t = target;
		const uid = me?.id;
		if (!t || !uid || t.id !== selectedID) return;
		const orgID = orgSelection.organizations.find((o) => o.slug === t.organization)?.id;
		if (!orgID) return;
		untrack(() => writeLastSession(uid, orgID, { session: t.id, project: t.projectID }));
	});
	// A bare `/` (no session, and no ask for the New session form, `?new=1`) opens the first session of the list on a
	// desktop, so one is always selected. On a phone it stays bare: the list shows first and nothing opens by itself
	// (IMM-2939). The list may still be loading, and may be empty (then the form below is the page).
	$effect(() => {
		if (!me || !orgSelection.loaded || !bareHome || phone || !pane.loaded) return;
		const first = listed[0];
		if (first) untrack(() => void goto(hrefOf(first.id), { replaceState: true, noScroll: true }));
	});
	// A phone at the bare address shows the list: Back from a session, or a redirect from /sessions, is an address
	// change the shell would answer by showing this pane, and a page's own showPane wins over that.
	// This effect runs before the shell's own (a child's runs first), so the call waits a microtask: the shell reads
	// its call count when its effect runs and yields to a showPane that happened after that.
	$effect(() => {
		if (!bareHome || !phone) return;
		queueMicrotask(() => shell.showPane('left'));
	});
	// Escape on a phone returns from the session to the list, unless something in the session took the key.
	function onWindowKey(e: KeyboardEvent) {
		if (e.key !== 'Escape' || e.defaultPrevented || !phone || shell.pane !== 'main' || selectedID === '') return;
		const t = e.target;
		if (t instanceof Element && t.closest('input, textarea, select, [contenteditable=""], [contenteditable="true"], [role="dialog"], dialog')) return;
		e.preventDefault();
		shell.showPane('left');
	}
	// A remembered session reached directly (an org switch, IMM-2861) that 404s is forgotten, and the page goes to the
	// bare address, which opens the first session of the list.
	$effect(() => {
		const uid = me?.id;
		const orgID = orgSelection.selectedID;
		const remembered = uid && orgID ? untrack(() => readLastSession(uid, orgID)?.session) : undefined;
		if (!uid || selectedID === '' || selectedID !== remembered || !missing) return;
		// A lookup that failed with anything but a 404 (a 403, the network) keeps the page with its error.
		if (sessions.lookupFailed === selectedID) return;
		untrack(() => {
			forgetLastSession(uid, orgSelection.selectedID);
			void goto('/', { replaceState: true, noScroll: true });
		});
	});

	// A selection no row names, once the list has arrived: it may have ended, so ask for it by id (once).
	let asked = '';
	$effect(() => {
		const id = selectedID;
		// Both lists are waited for: the pane's holds the team's and the stopped sessions the shared one does not.
		if (!id || !sessions.loaded || !pane.loaded || sessions.rowOf(id) || targetOf(id) || asked === id) return;
		asked = id;
		void untrack(() => sessions.find(id));
	});
	const missing = $derived(selectedID !== '' && sessions.lookedUp === selectedID && !sessions.rowOf(selectedID) && !pane.rowOf(selectedID) && !targetOf(selectedID));

	// The session whose tabs the phone's bar shows: none until a session is open.
	let ctrl: SessionController | null = $state(null);
	// The open session's people (IMM-2607): the phone bar shows how many on the Participants tab.
	let participants: ParticipantsController | null = $state(null);
	const phone = $derived(narrow.current);
	// The open session's organization as the switcher names it (Personal, "<owner>'s projects"), the row's own name until the list of organizations is known.
	const orgNameOf = (t: Target) => {
		const o = orgSelection.organizations.find((x) => x.slug === t.organization);
		return o ? orgLabel(o, me?.id ?? null, (s) => userDirectory.label(s)) : t.organizationName;
	};
	// The trail to the open session: its organization when there are several, its project, and the session itself.
	const sessionTrail = (t: Target): Crumb[] => [
		...(isMultiOrg(me) ? [{ label: orgNameOf(t), href: organizationHref({ slug: t.organization }) }] : []),
		{ label: t.projectName, href: projectPageHref({ slug: t.projectSlug, organization_slug: t.organization }) },
		{ label: (ctrl?.session?.session.id === t.id ? ctrl.session.session.title : '')?.trim() || 'Session' }
	];
	const barTarget = $derived(selectedID ? targetOf(selectedID) : null);
	// A phone's one top row (IMM-3104): the shell's bar holds the menu button, the name with its agent switcher, and the
	// tabs, so the page draws no bar of its own once the session is open.
	const ctrlNow = (): SessionController | null => ctrl;
	const merged = $derived(phone && !!barTarget && ctrlNow()?.session?.id === selectedID);
	const tabHref = (t: ProjectPage) => (t === 'files' ? projectFilesHref({ slug: barTarget!.projectSlug, organization_slug: barTarget!.organization }) : withFilterParams(sessionTabHref(selectedID, t === 'participants' ? 'participants' : 'chat'), page.url.searchParams));

	// The tab title says whether the open session is working or waiting (IMM-2577), from its row in the list.
	const title = $derived(tabTitle(tabActivity(selectedID ? sessions.rowOf(selectedID) : null), undefined, invitationsIn(sessions.invitations, orgSelection.selectedID).length));

	// A hidden tab reads just this session, slowly, so its title keeps up (IMM-2577).
	$effect(() => {
		sessions.watch(selectedID);
	});

	// A stopped session resumed elsewhere while it is open here keeps its stopped copy otherwise, and
	// its composer stays disabled (IMM-2641): when its list row says it is no longer stopped, read it again.
	$effect(() => {
		const status = selectedID ? sessions.rowOf(selectedID)?.status : undefined;
		untrack(() => {
			const s = ctrl?.session;
			if (status && status !== 'stopped' && s && s.id === selectedID && s.session.status === 'stopped') ctrl?.reread();
		});
	});

	// ---- Sticky rows (IMM-2646) ----
	// On a phone the menu bar and this page's bar (title and tabs, IMM-2667) are stacked sticky rows, the page bar placed
	// below the menu bar. The CSS assumes a 44px bar (--menu-bar). Text scaling, a classic scrollbar or a wrapped label
	// make it taller, and the page bar would then slip under it, so the real height is measured and written as px, the
	// CSS calc staying only as the first paint's value.
	$effect(() => {
		const dash = dashEl;
		// The phone layout only (IMM-2667): the shell's bar exists only on a phone (components/AppShell.svelte), and the
		// left pane is `position: sticky` and 100dvh tall beside the page above it, so only the bar is a stacked row.
		const stacked = phone;
		void merged;
		if (!dash || typeof ResizeObserver !== 'function') return;
		const menu = document.querySelector<HTMLElement>('.phone-bar');
		// With the phone's merged top row there is no page bar: the shell's bar is the only sticky row (IMM-3104).
		const bar = document.querySelector<HTMLElement>('header.topbar');
		// The main pane holds the custom properties: it contains the bar, the page and (on a phone) the shell's bar.
		const shell = (bar ?? menu)?.closest<HTMLElement>('[data-testid="main-pane"]');
		if (!shell || (!bar && !menu)) return;
		// --stuck-h is everything sticky above the stream (the menu bar on a phone, then the page bar). The stream's
		// tabs and scroll targets stop below it (IMM-2866), so they are never left under the bar.
		const apply = () => {
			const barH = bar ? bar.getBoundingClientRect().height : 0;
			shell.style.setProperty('--page-bar', `${barH}px`);
			if (!stacked || !menu || getComputedStyle(menu).position !== 'sticky') {
				// Not the phone layout: the left pane is a side column and nothing is stacked.
				shell.style.removeProperty('--menu-bar');
				shell.style.setProperty('--stuck-h', `${barH}px`);
				return;
			}
			const menuH = menu.getBoundingClientRect().height;
			shell.style.setProperty('--menu-bar', `${menuH}px`);
			shell.style.setProperty('--stuck-h', `${menuH + barH}px`);
		};
		apply();
		const ro = new ResizeObserver(apply);
		if (menu) ro.observe(menu);
		if (bar) ro.observe(bar);
		return () => {
			ro.disconnect();
			shell.style.removeProperty('--menu-bar');
			shell.style.removeProperty('--page-bar');
			shell.style.removeProperty('--stuck-h');
		};
	});

	// ---- New Session ----
	// A New session ask (the page's link) always navigates to `/`, so it acts once no session is
	// selected and the projects are known: the New session form is the empty state there (IMM-2594), so the ask focuses
	// its message field. It does not act while a session is still selected (the navigation has not landed), so it
	// never opens the dialog over a page that is about to change.
	let stageEl: HTMLElement | undefined = $state();
	let dashEl: HTMLElement | undefined = $state();
	let focusForm = $state(0);
	$effect(() => {
		if (!newSessionAsk.pending) return;
		if (selectedID !== '') return;
		if (projects === null && !projectsFailed) return;
		const ok = eligible.length > 0;
		untrack(() => {
			newSessionAsk.pending = false;
			if (ok) focusForm++;
		});
	});
	// The form's message field appears once its project's controller has loaded, so look for it for a moment.
	$effect(() => {
		if (focusForm === 0) return;
		let tries = 0;
		const t = setInterval(() => {
			const field = stageEl?.querySelector<HTMLElement>('textarea, [role="textbox"]');
			if (field) {
				field.focus();
				clearInterval(t);
			} else if (++tries > 30) clearInterval(t);
		}, 100);
		return () => clearInterval(t);
	});
	function onstarted(id: string, project: Project) {
		started = { id, project };
		void goto(hrefOf(id), { noScroll: true });
		refreshLists();
	}
</script>

<svelte:head><title>{title}</title></svelte:head>
<svelte:window onkeydown={onWindowKey} />

{#snippet editLink(projectID: string)}
	<a class="bar-edit" href={projectEditHref({ id: projectID })} aria-label="Edit project" title="Edit project">
		<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 20h9M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z" /></svg>
	</a>
{/snippet}

{#if view.kind === 'signed-in' && merged && barTarget && ctrl?.session}
	<!-- The one row above a phone's stream (IMM-3104): menu button (the shell's), name with its agent switcher, Edit project,
	     New session, Chat and Files, and the people and agents control. The snippet is drawn by the shell and can outlive this branch by a tick, so it checks again. -->
	<BarTitle>
		{#if barTarget && ctrl?.session}
			<div class="bar-row" data-testid="session-bar">
				<div class="bar-title" data-testid="bar-title">
					<SessionTitle title={ctrl.session.session.title} projectName={barTarget.projectName} canRename={canRenameAnyIn(barTarget.projectID) || (!!me?.id && ctrl.session.session.created_by === me.id)} save={ctrl.rename} />
				</div>
				<AgentSwitcher />
				{#if canEditProject(barTarget.projectID)}
					{@render editLink(barTarget.projectID)}
				{/if}
				<a class="bar-edit" href={newSessionHref(barTarget.projectID)} aria-label="New session" title="New session" data-testid="bar-new-session">
					<svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 5v14M5 12h14" /></svg>
				</a>
				<div class="bar-tabs" data-testid="bar-tabs">
					<ProjectTabs glyphs tabs={['chat', 'files']} current={tab} hrefOf={tabHref} />
				</div>
				<PeopleMenu current={tab === 'participants'} people={participants ?? undefined} meID={me?.id} href={tabHref('participants')} />
			</div>
		{/if}
	</BarTitle>
{:else if view.kind === 'signed-in'}
	<header class="topbar">
		{#if barTarget}
			<!-- The open session's title on the left, then its Chat, Files and Participants tabs, then the avatar, at every width
			     (IMM-2551, IMM-2667, IMM-2668). A phone's tabs are glyphs; wider, a glyph and its label. -->
			{#if ctrl?.session && ctrl.session.id === selectedID}
				<div class="bar-title" data-testid="bar-title">
					<SessionTitle title={ctrl.session.session.title} projectName={barTarget.projectName} canRename={canRenameAnyIn(barTarget.projectID) || (!!me?.id && ctrl.session.session.created_by === me.id)} save={ctrl.rename} />
				</div>
			{:else}
				<span class="grow"></span>
			{/if}
			{#if canEditProject(barTarget.projectID)}
				{@render editLink(barTarget.projectID)}
			{/if}
			<div class="bar-tabs" data-testid="bar-tabs">
				<ProjectTabs glyphs={phone} tabs={['chat', 'files', 'participants']} current={tab} hrefOf={tabHref} counts={participants?.loaded ? { participants: participants.count } : {}} />
			</div>
		{:else}
			<span class="grow"></span>
		{/if}
	</header>
{/if}

{#if view.kind === 'loading'}
	<main>
		<h1>Sessions</h1>
		<p class="status">Loading your account...</p>
	</main>
{:else if view.kind === 'signed-out'}
	<main>
		<h1>Sessions</h1>
		<p class="status">You are not signed in.</p>
		<!-- A full page load: sign-in is a server redirect, not an app route. -->
		<a class="button" href={SIGN_IN_PATH} data-sveltekit-reload>Sign in with Google</a>
	</main>
{:else if view.kind === 'error'}
	<main>
		<h1>Sessions</h1>
		<p class="status" role="alert">Could not reach Huddle. Try again.</p>
		<button class="button" type="button" onclick={load}>Retry</button>
	</main>
{:else if view.organizations !== null && view.organizations.length === 0}
	<main>
		<h1>Sessions</h1>
		<!-- First run (IMM-2249, design 2.8): nobody has added this user to an organization, so the way forward is to
		     create one. -->
		<section class="first-run" aria-labelledby="first-run-title">
			<h2 id="first-run-title">You are not in an organization yet</h2>
			<p>Create one, or ask an organization owner to add you.</p>
			<OrganizationForm id="first-run" />
			<p class="email">
				{#if view.user.email}
					To be added by an owner, give them your email: <strong>{view.user.email}</strong>
				{:else}
					Your account has no verified email, so an owner cannot invite you by email.
				{/if}
			</p>
			{#if isGlobalAdmin(view.user)}
				<p class="admin-link"><a href="/settings">Open Settings</a></p>
			{/if}
		</section>
	</main>
{:else}
	<LeftPane label="Sessions">
		<SessionsPaneHeader {filters} {sort} rows={allListed} shown={listed} orgs={organizations} projects={projects ?? []} multiOrg={isMultiOrg(me)} counts={pane.counts ?? undefined} {selection} perms={bulkPerms} {runnable} onbulkdone={refreshLists} onpanelchange={(open) => pane.setWantCounts(open)} />
		<SessionsList
			controller={sessions}
			rows={listed}
			loaded={pane.loaded}
			error={pane.error ?? sessions.error}
			capped={pane.capped}
			more={pane.hasMore ? { loading: pane.loadingMore, onmore: () => pane.more() } : undefined}
			notice={droppedNote}
			canDelete={bulkPerms.canDelete}
			ondeleted={refreshLists}
			invites={invitationsIn(sessions.invitations, orgSelection.selectedID)}
			{selectedID}
			{hrefOf}
			fields={sessionViewOptions.fields()}
			{selection}
			reasonFor={(r) => rowReason(bulkPerms, r)}
			empty={allListed.length > 0 ? 'No sessions match the search and filters.' : filters.state || filters.scope === 'all' || filters.updated || filters.org || filters.project || filters.model ? 'No sessions match the filters.' : 'No active sessions.'}
			onjoined={(id) => void goto(hrefOf(id), { noScroll: true })}
		/>
	</LeftPane>
	<main class="dash" bind:this={dashEl}>
		<h1 class="visually-hidden">Sessions</h1>
		<section class="stage" aria-label="Selected session" bind:this={stageEl}>
			<!-- A new selection unmounts the old view first (targetOf is null until the effect above catches up), so each
			     session gets its own controller. -->
			{#if targetOf(selectedID)}
				{@const t = targetOf(selectedID)!}
				<!-- IMM-2791, IMM-2797: the first line of the page, above the session: its trail (organization, project, the session), the one breadcrumb. Not in the bar, which stays 44px. -->
				<Breadcrumb items={sessionTrail(t)} />
				<SessionView
					id={t.id}
					projectID={t.projectID}
					projectName={t.projectName}
					projectSlug={t.projectSlug}
					organization={t.organization}
					meID={me?.id}
					{me}
					onrenamed={refreshLists}
					{tab}
					bind:ctrl
					bind:participants
				/>
			{:else if missing}
				<p class="error" role="alert">This session was not found, or you do not have access to it.</p>
			{:else if selectedID}
				<p role="status">Loading the session…</p>
			{:else if projectsFailed}
				<p class="error" role="alert">Your projects could not be loaded, so the New session form is unavailable. Reload to try again.</p>
			{:else if projects === null || (bareHome && (!pane.loaded || (!phone && listed.length > 0)))}
				<p role="status">Loading…</p>
			{:else if bareHome && allListed.length > 0}
				<p class="hint">Choose a session from the list.</p>
			{:else}
				<!-- No session selected (IMM-2594): the New session form, inline, in place of the empty state. -->
				<section class="new-inline" aria-label="New session">
					<h2>New session</h2>
					<NewSessionPane projects={eligible} organizations={orgSelection.organizations} currentID={orgSelection.selectedID} meID={me?.id} preselect={page.url.searchParams.get(PROJECT_PARAM) ?? ''} defaultProject={me ? (readLastSession(me.id, orgSelection.selectedID)?.project ?? '') : ''} onpreselected={() => void goto(newSessionHref(), { replaceState: true, noScroll: true, keepFocus: true })} {onstarted} />
				</section>
			{/if}
		</section>
	</main>
{/if}

<style>
	/* The bar spans the whole content column (IMM-2668): .content pads the page, so the bar takes that padding back as
	   negative margins and gives it to its own contents as the gutter. It is opaque, since the stream scrolls under it, and
	   a shadow rather than a border marks its edge, so it stays 44px tall. Sticky at every width: below the phone's menu bar
	   (--menu-bar, unset on a desktop, where the rail is beside it). */
	.topbar {
		align-items: center;
		gap: var(--space-s, 0.5rem);
		margin: calc(-1 * var(--content-pad-y)) calc(-1 * var(--content-pad-x)) 1rem;
		padding: 0 var(--content-pad-x);
		position: sticky;
		top: var(--menu-bar, 0px);
		z-index: 8;
		background: var(--page);
		box-shadow: 0 1px 0 var(--divider);
		container: topbar / inline-size;
	}

	.grow {
		flex: 1 1 auto;
	}

	/* A 44px glyph target between the title and the tabs (IMM-2703). */
	.bar-edit {
		flex: none;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		color: var(--ink-dim);
	}

	/* The tabs are glyphs, as wide as they need; the title takes the rest of the row and is cut with an ellipsis, never
	   wrapped, so the bar stays one 44px row (IMM-2646, IMM-2667). */
	.bar-tabs {
		flex: 0 1 auto;
		min-width: 0;
		/* Without the title in this row (a phone's sits in the shell's bar, IMM-3065) the tabs still end at the right. */
		margin-left: auto;
	}

	/* Wider than a phone the tabs carry a label: when the row is short (large text, a long Participants count) they give up
	   their labels' ends before the title is squeezed out, which keeps room for at least a few words of it. */
	.bar-title {
		flex: 1 1 0;
		min-width: 0;
	}

	/* A phone's name and the Edit project button share the shell's bar row: the name takes the rest, the button keeps its 44px (IMM-3067). */
	.bar-row {
		display: flex;
		align-items: center;
		min-width: 0;
	}

	@media (min-width: 761px) {
		.bar-title {
			min-width: 6rem;
		}

		/* A tab's labelled width is its least width by default; let it shrink (its label is cut with an ellipsis). */
		.bar-tabs :global(.tabs a:not(.back)) {
			min-width: 0;
		}

		/* A bar narrower than 20rem (large text on a narrow desktop: the rem scales with the text, so this is "when the
		   labels no longer fit with room for the title") drops the labels, as a phone does, rather than cut each to a few
		   letters. A cut label ("Pa...") is unreadable; the glyph with the label as its name and tooltip is not. The label
		   is clipped, not removed, so the accessible name stays. */
		@container topbar (max-width: 20rem) {
			/* The glyphs are what must fit; the title takes what is left, as on a phone. */
			.bar-title {
				min-width: 0;
			}

			.bar-tabs :global(.tabs a:not(.back)) {
				flex: none;
				min-width: var(--touch, 44px);
				justify-content: center;
				padding: 0 var(--space-xs, 0.25rem);
			}

			.bar-tabs :global(.tabs a > span:not(.count)) {
				position: absolute;
				width: 1px;
				height: 1px;
				overflow: hidden;
				clip-path: inset(50%);
			}
		}
	}

	.bar-title :global(h2) {
		font-size: 1rem;
		line-height: 1.2;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
	}

	.bar-title :global(.title) {
		width: 100%;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
	}

	/* The bar is one row of 44px: the tab bar's own rule under it would make it 45. */
	.bar-tabs :global(.tabs) {
		border-bottom: none;
	}

	.first-run {
		display: grid;
		gap: var(--space-s);
		max-width: 26rem;
		min-width: 0;
		margin-top: var(--space-l);
	}

	.first-run h2,
	.first-run p {
		margin: 0;
	}

	.first-run p {
		color: var(--ink-dim);
		overflow-wrap: anywhere;
	}

	.first-run .email strong {
		color: var(--ink);
	}

	/* The dashboard is the selected session, full width (IMM-2600); the list is the menu's Sessions accordion. */
	.dash {
		display: grid;
		grid-template-columns: minmax(0, 1fr);
		align-items: start;
		justify-items: stretch;
	}

	.stage {
		min-width: 0;
	}

	.new-inline {
		display: grid;
		gap: var(--space-s, 0.5rem);
		max-width: 44rem;
		min-width: 0;
	}

	.new-inline h2 {
		margin: 0;
		font-size: 1.2rem;
	}

	.error {
		margin: 0;
		color: var(--red);
	}

	.hint {
		margin: 0;
		color: var(--ink-dim);
	}

	.button {
		font: inherit;
		padding: 0.4rem 0.8rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}
</style>
