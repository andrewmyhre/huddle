<script lang="ts">
	import { onDestroy, onMount } from 'svelte';
	import { createApiClient, markSessionRead, organizationAccess, type Me } from '$lib/api';
	import { SessionController } from '$lib/components/sessions/sessionController.svelte';
	import type { SessionTab } from '$lib/sessions';
	import { ParticipantsController } from '$lib/components/sessions/participants.svelte';
	import { orgSelection } from '$lib/orgSelection.svelte';
	import SessionThread from '$lib/components/sessions/SessionThread.svelte';
	import SessionStoragePanel from '$lib/components/sessions/SessionStoragePanel.svelte';

	/**
	 * The Sessions dashboard's main area (IMM-2496): the selected session, shown with the session page's own
	 * components (the thread, whose status row opens the agents, context and filter dialogs, and its Cancel link), not a
	 * copy. One controller per selection: the page remounts this per session (a {#key}), as the project route
	 * remounts the session screen per project. The controller is handed back so the panel can ask whether the
	 * open session is live (an idle row offers Stop only then).
	 */
	let {
		id,
		projectID,
		projectName = '',
		projectSlug,
		me = null,
		organization,
		meID,
		onrenamed,
		tab,
		ctrl = $bindable(null),
		participants = $bindable(null)
	}: {
		/** The session to show. */
		id: string;
		projectID: string;
		/** The project's name, for an untitled session's bar and heading (IMM-2669). */
		projectName?: string;
		/** The project's slug, for the links to its files (IMM-2779). */
		projectSlug: string;
		/** The signed-in user, to decide whether the Participants tab may add a newcomer to the project. */
		me?: Me | null;
		/** The slug of the project's organization: the Huddle-Organization header of every request. */
		organization: string;
		meID?: string;
		/** A rename went through: the page reads the sessions list again for the new title. */
		onrenamed?: () => void;
		/** The open tab (IMM-2557): Participants shows the session's people in place of the stream. */
		tab?: SessionTab;
		ctrl?: SessionController | null;
		/** The session's people (IMM-2607), handed back so the page's phone bar can show the count on the tab. */
		participants?: ParticipantsController | null;
	} = $props();

	// svelte-ignore state_referenced_locally
	const c = new SessionController(projectID, organization, meID);
	// svelte-ignore state_referenced_locally
	ctrl = c;
	$effect(() => {
		c.onRenamed = onrenamed;
	});

	// ---- Read marker (IMM-2538) ----
	// The idle-with-unread state clears only when the caller's marker reaches the last event shown, so the marker
	// follows the thread's cursor: set once the history has loaded, and moved again as events arrive, but only while
	// the tab is visible (an event that arrives in a hidden tab has not been seen). The calls are debounced, so a
	// burst of events is one request. A failed call is retried by the next event, and never shown: an unread mark
	// that stays is the whole of its harm.
	const MARK_DELAY_MS = 500;
	let visible = $state(typeof document === 'undefined' || document.visibilityState !== 'hidden');
	let marked = 0;
	// svelte-ignore state_referenced_locally
	const client = createApiClient({ organization });
	$effect(() => {
		const s = c.session;
		if (!s || !s.loaded || !visible) return;
		const seq = s.afterSeq;
		if (seq <= marked) return;
		const timer = setTimeout(() => {
			const before = marked;
			marked = seq;
			markSessionRead(client, projectID, s.id, seq).catch(() => {
				if (marked === seq) marked = before;
			});
		}, MARK_DELAY_MS);
		return () => clearTimeout(timer);
	});

	// ---- Participants (IMM-2607) ----
	// Read once the session opens, so the tab shows its count, and again each time the tab is opened: people join and
	// leave between visits and nothing pushes it.
	// svelte-ignore state_referenced_locally
	const people = new ParticipantsController(projectID, id, client);
	// svelte-ignore state_referenced_locally
	participants = people;
	// A personal organization's project takes new members from the session's invite (IMM-2739), but only from someone who
	// may bind there (RoleBindings: Create, held by the organization's Admin and Owner): anyone else would only meet a 403.
	$effect(() => {
		const org = orgSelection.organizations.find((o) => o.slug === organization);
		people.addToProjectIn = org?.personal && organizationAccess(me).canManageBindings(org.id) ? organization : '';
	});
	// A message that mentioned someone may have invited them (IMM-2608): read the people again.
	c.onMentioned = () => void people.load();
	$effect(() => {
		if (tab === 'participants') void people.load();
	});

	onMount(() => {
		// The providers and images the status row and the follow-up box read; the project's saved list comes with them.
		void c.load();
		void c.sync(id);
		void people.load();
	});
	onDestroy(() => {
		c.destroy();
		people.destroy();
		ctrl = null;
		participants = null;
	});
</script>

<svelte:window onpagehide={c.flushDrafts} />
<svelte:document onvisibilitychange={() => (visible = document.visibilityState !== 'hidden')} />

<div class="view">
	{#if c.openError}
		<p class="error" role="alert">{c.openError.message}</p>
	{:else if c.session === null}
		<p role="status">Loading the session…</p>
	{:else}
		<SessionThread ctrl={c} s={c.session} {meID} projectFiles={{ projectID, organization, slug: projectSlug, sessionID: id }} {tab} participants={people} {projectName} childCtrl={() => new SessionController(projectID, organization, meID)} />
		<SessionStoragePanel {projectID} sessionID={id} {organization} />
	{/if}
</div>

<style>
	.view {
		min-width: 0;
	}

	.error {
		color: var(--red);
	}
</style>
