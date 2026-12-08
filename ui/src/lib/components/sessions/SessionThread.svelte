<script lang="ts">
	import { onDestroy, tick, untrack, type ComponentProps } from 'svelte';
	import type { StreamEntry } from '$lib/agentEvent';
	import { getSession, type SessionMessage } from '$lib/api';
	import { dispatchedChildOf, sessionIDOfTab } from '$lib/dispatched';
	import { sessionStream, heldPermissions, heldQuestions } from '$lib/agentEvent';
	import { visibleEntries, withToolSummary } from '$lib/displayFilter';
	import { foldToolCalls } from '$lib/foldToolCalls';
	import { staleRequests, staleToolCalls } from '$lib/staleRequests';
	import AgentsDialog from './AgentsDialog.svelte';
	import AgentTabBar from './AgentTabBar.svelte';
	import BackgroundAgents from './BackgroundAgents.svelte';
	import { agentEvents, agentLabel, closeTab, MAIN_TABS, openTab } from './agentTabs';
	import { sessionChrome } from './sessionChrome.svelte';
	import { narrow } from '$lib/narrow.svelte';
	import SessionStream from '$lib/components/SessionStream.svelte';
	import ParticipantsPanel from './ParticipantsPanel.svelte';
	import type { ParticipantsController } from './participants.svelte';
	import { sessionHref, shownTitle, type SessionTab } from '$lib/sessions';
	import type { SessionController } from './sessionController.svelte';
	import { HISTORY_AUTO_PAGES, isOlderHistory, live, runningAgents, shownMessages, waitingFor, type Conv } from './sessionState';
	import ContextDialog from './ContextDialog.svelte';
	import FollowUpBox from './FollowUpBox.svelte';
	import GoalPanel from './GoalPanel.svelte';
	import { goalCanManage } from '$lib/api/goal';
	import LiveRegion from './LiveRegion.svelte';
	import { Announcer } from './liveAnnouncements.svelte';
	import MessageActions from './MessageActions.svelte';
	import StreamFilterDialog from './StreamFilterDialog.svelte';
	import StreamStatus from './StreamStatus.svelte';
	import { nextTyping, reducedMotion } from '$lib/typewriter';
	import { pageScroller, prependedCount, scrollContainerOf, scrollContainerTo, StickToBottom } from './stickToBottom.svelte';

	/**
	 * The open session (IMM-2399): its title and status, the stream and the follow-up. Since IMM-2491 the agent tree
	 * and Compact are in dialogs the status row opens, Cancel sits above the composer and Stop is on History.
	 */
	let {
		ctrl,
		s,
		meID,
		projectFiles,
		tab,
		participants,
		projectName = '',
		childCtrl
	}: {
		/**
		 * Makes the controller of a session a sub-agent tab reads (IMM-2899): a sub-agent the session dispatched runs as a
		 * session of its own, so its tab follows that session's event stream, not this one's. Left out, such a tab shows
		 * what this stream holds for it, which is nothing.
		 */
		childCtrl?: (sessionID: string) => SessionController;
		ctrl: SessionController;
		/** The open session (ctrl.session, non-null). */
		s: Conv;
		/** The signed-in user's id, so their own answers read "you" (IMM-2202). */
		meID?: string;
		/** The project's files, so attachments get their menu (IMM-2434); absent: attachments are only counted. */
		projectFiles?: NonNullable<ComponentProps<typeof SessionStream>['projectFiles']>;
		/**
		 * Opt-in (IMM-2557): the open tab, when the page switches tabs in place. Participants then shows the people here
		 * instead of the stream. Files is no tab of a session (IMM-2779): it links the project's page. Left out, there are no tabs.
		 */
		tab?: SessionTab;
		/** The session's people (IMM-2607): the Participants tab, and the count on it. Left out, there is no such tab. */
		participants?: ParticipantsController;
		/** The project's name, which the hidden heading shows for an untitled session (IMM-2669). */
		projectName?: string;
	} = $props();
	const inPlace = $derived(tab !== undefined && projectFiles !== undefined);
	const onParticipants = $derived(inPlace && tab === 'participants' && participants !== undefined);
	// The stream stays mounted (hidden) under Participants, so its composer draft and filters survive; the page's scroll is
	// put back when Chat returns.
	let chatScroll = 0;
	let wasAway = false;
	$effect(() => {
		const away = onParticipants;
		untrack(() => {
			if (away && !wasAway) chatScroll = window.scrollY;
			else if (!away && wasAway) void tick().then(() => window.scrollTo({ top: chatScroll }));
			wasAway = away;
		});
	});

	// Scroll, jump button and live region (IMM-2402). The page scrolls and the composer is sticky in it.
	const stick = new StickToBottom(pageScroller());
	// The same behaviour for an agent's tab (IMM-2637). The page is the one scroller, so only the showing tab's
	// instance hears its scrolling; Main's keeps its pinned state and unseen count while a tab shows.
	const stickA = new StickToBottom(pageScroller());
	const announcer = new Announcer();
	const all = $derived(sessionStream(shownMessages(s.messages, s.events, s.hasOlder), s.events, live(s)));
	// What the filters show, before folding: the thread follows and counts this list, since a poll that folds a call
	// and brings a reply leaves the folded list no longer (IMM-2590).
	// A prompt still held in the live view shows whatever the filters say (IMM-2592); a settled or stale one goes with its tool call.
	const held = $derived(new Set(heldPermissions(s.view).keys()));
	const shown = $derived(visibleEntries(all, ctrl.display, held));
	// Requests and tool calls nobody holds any more (IMM-2588): one line each, never Allow. From the whole read events, not the filtered ones.
	const stale = $derived.by(() => {
		const ctx = { view: s.view, live: live(s), loaded: s.loaded, gone: s.gone, windowStart: s.windowStart };
		return { requests: staleRequests(s.events, ctx), calls: staleToolCalls(s.events, ctx) };
	});
	const summarize = (all: StreamEntry[]) => withToolSummary(all, visibleEntries(all, ctrl.display, held), ctrl.display);
	const entries = $derived(foldToolCalls(withToolSummary(all, shown, ctrl.display), stale));
	// Agent tabs in the stream window (IMM-2637): the same renderer over the event stream filtered by agent id.
	let tabs = $state(MAIN_TABS);
	let agentOpenedID: string | null = null;
	const showing = $derived(tabs.active === null ? stick : stickA);
	// Main's page scroll, kept while an agent's tab shows and put back when Main returns.
	let mainScroll = 0;
	function switchTabs(next: typeof tabs) {
		const was = tabs.active;
		if (was === null && next.active !== null) mainScroll = window.scrollY;
		tabs = next;
		if (was !== null && next.active === null) void tick().then(() => window.scrollTo({ top: mainScroll, behavior: 'instant' }));
	}
	// A tab of a dispatched sub-agent (IMM-2899) is backed by that session: its own controller reads and streams it.
	let childCtrls = $state<Record<string, SessionController>>({});
	// The sub-agents the session dispatched, from the read: they outlive the live view an ended parent has none of.
	const kids = $derived(s.session.dispatched_children ?? []);
	$effect(() => {
		const want = new Set(tabs.ids.flatMap((id) => (childCtrl && sessionIDOfTab(s.view, id, kids) ? [id] : [])));
		untrack(() => {
			for (const id of Object.keys(childCtrls)) {
				if (!want.has(id)) {
					childCtrls[id].destroy();
					delete childCtrls[id];
				}
			}
			for (const id of want) {
				if (!childCtrls[id] && childCtrl) {
					const c = childCtrl(id);
					childCtrls[id] = c;
					// sync reports a failed read as the controller's openError, which the tab shows.
					void c.sync(id).catch(() => {});
				}
			}
		});
	});
	// On a phone the agent tabs row is the switcher on the page's top row (IMM-3104): hand it what it shows.
	const phone = $derived(narrow.current);
	const agentList = $derived([
		...kids.map((k) => ({ id: k.id, label: k.name || agentLabel(s.view, s.events, k.id), status: k.status as string, endedAt: k.ended_at })),
		...tabs.ids.filter((id) => !kids.some((k) => k.id === id)).map((id) => ({ id, label: agentLabel(s.view, s.events, id), status: '' }))
	]);
	$effect(() => {
		const active = tabs.active;
		const agents = agentList;
		const activeLabel = active === null ? 'Main' : (agents.find((a) => a.id === active)?.label ?? active);
		const running = kids.filter((k) => k.status === 'running' || k.status === 'queued').length;
		const liveAgents = runningAgents(s.view);
		return untrack(() =>
			sessionChrome.register({
				active,
				activeLabel,
				agents,
				running,
				liveAgents,
				select: (id) => switchTabs(id === null ? { ...tabs, active: null } : openTab(tabs, id, s.view)),
				showAgents: openAgents
			})
		);
	});
	onDestroy(() => {
		for (const c of Object.values(childCtrls)) c.destroy();
	});
	/** The controller behind the showing tab, when the tab is a dispatched sub-agent's session. */
	const tabCtrl = $derived(tabs.active === null ? undefined : childCtrls[tabs.active]);
	const tabConv = $derived(tabCtrl?.session ?? null);
	const tabStale = $derived.by(() => {
		const c = tabConv;
		if (!c) return stale;
		const ctx = { view: c.view, live: live(c), loaded: c.loaded, gone: c.gone, windowStart: c.windowStart };
		return { requests: staleRequests(c.events, ctx), calls: staleToolCalls(c.events, ctx) };
	});
	const agentEntries = $derived(
		tabs.active === null
			? []
			: tabCtrl
				? tabConv
					? foldToolCalls(summarize(sessionStream([], tabConv.events, live(tabConv))), tabStale)
					: []
				: foldToolCalls(summarize(sessionStream([], agentEvents(s.events, tabs.active), live(s))), stale)
	);
	// Which session this one is a sub-agent of (IMM-2899), by title, for the line that links back.
	const parentID = $derived(s.session.parent_session_id ?? '');
	let parentTitle = $state('');
	$effect(() => {
		const id = parentID;
		const pf = projectFiles;
		parentTitle = '';
		if (!id || !pf) return;
		let live = true;
		getSession(ctrl.apiClient, pf.projectID, id)
			.then((d) => {
				if (live) parentTitle = d.session.title;
			})
			.catch(() => {});
		return () => (live = false);
	});
	$effect.pre(() => {
		void s.id;
		tabs = MAIN_TABS;
		agentOpenedID = null;
	});
	// The sticky follow-up area's measured height (IMM-2491 review): the jump button floats just above it, whatever it holds.
	let followHeight = $state(0);
	// Context detail and Compact (IMM-2455), in a dialog the status row's context indicator opens (IMM-2491).
	let contextOpen = $state(false);
	let contextOpener: HTMLElement | null = $state(null);
	function openContext(opener: HTMLElement) {
		contextOpener = opener;
		contextOpen = true;
	}
	// The stream's filters, in a dialog the status row's glyph opens (IMM-2490).
	let filtersOpen = $state(false);
	let filtersOpener: HTMLElement | null = $state(null);
	let filtersFailed = $state(false);
	function openFilters(opener: HTMLElement) {
		filtersOpener = opener;
		filtersOpen = true;
	}
	// The agent tree, in a dialog the status row's agents count opens (IMM-2491).
	let agentsOpen = $state(false);
	let agentsOpener: HTMLElement | null = $state(null);
	function openAgents(opener: HTMLElement) {
		agentsOpener = opener;
		agentsOpen = true;
	}
	// The comms area growing (a waiting bar, an error) must not cover the newest entry (IMM-2590).
	$effect(() => {
		const h = followHeight;
		untrack(() => stick.followResized(h));
	});
	let heading: HTMLElement | undefined = $state();
	let openedID: string | undefined;
	// The stream's box, watched so that an entry growing in place is followed too (IMM-2569).
	let streamBox: HTMLElement | undefined = $state();

	$effect(() => {
		const box = streamBox;
		if (!box || typeof ResizeObserver === 'undefined') return;
		// Hidden under an agent's tab its box measures 0: that is not the stream shrinking, so it is not looked at.
		const ro = new ResizeObserver(() => {
			if (tabs.active === null) stick.resized(box.getBoundingClientRect().height);
		});
		ro.observe(box);
		// A click (or Enter on a button) inside the stream opens or closes a card: that growth is the reader's own.
		const tapped = () => stick.tapped();
		box.addEventListener('click', tapped, true);
		return () => {
			ro.disconnect();
			box.removeEventListener('click', tapped, true);
		};
	});

	// An agent's tab: the same follow, from its own entries. Opening or switching to a tab starts at its bottom.
	let agentBox: HTMLElement | undefined = $state();
	$effect(() => {
		const id = tabs.active;
		const count = agentEntries.length;
		void tick().then(() => {
			if (id === null) {
				agentOpenedID = null;
			} else if (agentOpenedID !== id) {
				agentOpenedID = id;
				stickA.reset(count);
			} else {
				stickA.entries(count);
			}
		});
	});
	$effect(() => {
		const box = agentBox;
		if (!box || typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver(() => stickA.resized(box.getBoundingClientRect().height));
		ro.observe(box);
		return () => ro.disconnect();
	});

	// The reply typing itself out (IMM-2863): the latest assistant message that arrived live while the reader was at
	// the bottom. Any change here ends the one before, since SessionStream finishes what it is no longer asked to type.
	let seenKeys: string[] | null = null;
	let seenID: string | undefined;
	let seenFirstSeq: number | undefined;
	const typedKeys = new Set<string>();
	let typing = $state<string | null>(null);
	$effect.pre(() => {
		const list = entries;
		const id = s.id;
		const liveNow = live(s);
		const loaded = s.loaded;
		const firstSeq = s.events[0]?.seq;
		untrack(() => {
			if (seenID !== id) {
				seenID = id;
				seenKeys = null;
				seenFirstSeq = undefined;
				typedKeys.clear();
			}
			// An older stretch read in (the stream's first event moved back) is history, even into a list that had nothing to show.
			const prepended = firstSeq !== undefined && seenFirstSeq !== undefined && firstSeq < seenFirstSeq;
			seenFirstSeq = firstSeq;
			let next = tabs.active !== null ? null : nextTyping(typing, seenKeys, list, { live: liveNow, pinned: stick.pinned, reduced: reducedMotion(), prepended });
			// A reply that has typed once never does again: a filter shown again brings its row back as an arrival.
			if (next !== null && next !== typing && typedKeys.has(next)) next = null;
			if (next !== null) typedKeys.add(next);
			typing = next;
			// What was there when the session finished loading is history, never typed: until then there is no baseline.
			seenKeys = loaded ? list.map((x) => x.key) : null;
		});
	});
	// The reader scrolling up ends it as well.
	$effect(() => {
		if (!stick.pinned) typing = null;
	});

	let firstKey: string | undefined;
	// Older history loads only once the thread has been put at its bottom (IMM-2585): before that the top is
	// what is on screen, and the sentinel there would pull in every stretch.
	let armed = $state(false);
	// A stretch that showed nothing new (the filters hide it) stops the automatic loading (IMM-2590): the sentinel
	// stays in view and would otherwise chain stretch after stretch to the start of history. The reader asks for more.
	let stalled = $state(false);
	// Held from the first read to after `stalled` is decided, so the sentinel is not observed again in between.
	let paging = $state(false);
	$effect(() => {
		// Other filters may show what was hidden: the automatic loading starts again.
		void JSON.stringify(ctrl.display);
		stalled = false;
	});
	$effect(() => {
		const count = shown.length;
		const id = s.id;
		const first = shown[0]?.key;
		// Under an agent's tab Main neither follows nor counts: the page's scroll is the tab's. It catches up on return.
		const away = tabs.active !== null;
		void tick().then(() => {
			if (away && openedID === id) return;
			if (openedID !== id) {
				openedID = id;
				firstKey = first;
				armed = false;
				stalled = false;
				stick.reset(count);
				armed = true;
			} else {
				stick.entries(count, prependedCount(firstKey, shown));
				firstKey = first;
			}
		});
	});

	// The oldest events are dropped as a long session streams (IMM-2823, trimHeld), and the page's own scroll
	// anchoring is off for the stream, so a reader up the thread would be carried down by what left above them. The
	// first entry on screen that stays is measured before the change and put back after it. Only a shrink above is
	// undone: growth above (an older stretch) is keepingPlace's.
	let preFirst: string | undefined;
	$effect.pre(() => {
		const first = shown[0]?.key;
		if (first === preFirst) return;
		preFirst = first;
		untrack(() => {
			if (stick.pinned || tabs.active !== null || !streamBox) return;
			const stays = new Set(entries.map((x) => x.key));
			const anchor = [...streamBox.querySelectorAll<HTMLElement>('li.entry')].find(
				(el) => el.getBoundingClientRect().bottom > 0 && stays.has(el.dataset.key ?? '')
			);
			if (!anchor) return;
			const before = anchor.getBoundingClientRect().top;
			const box = scrollContainerOf(streamBox);
			void tick().then(() => {
				if (!anchor.isConnected) return;
				const moved = anchor.getBoundingClientRect().top - before;
				if (moved < 0) scrollContainerTo(box, box.scrollTop + moved);
			});
		});
	});

	// The sentinel above the stream (IMM-2585): reaching it loads the previous stretch, and the reader keeps their
	// place. A stretch that does not fill the screen leaves the sentinel in view, so it is observed again after each.
	let sentinel: HTMLElement | undefined = $state();
	async function loadOlderKeepingPlace() {
		const id = s.id;
		stalled = false;
		paging = true;
		try {
			await keepingPlace(id);
		} finally {
			paging = false;
		}
	}
	async function keepingPlace(id: string) {
		const box = scrollContainerOf(streamBox ?? null);
		// The first entry on screen is the anchor: how far it moved is the growth above the reader, which a
		// measure of the whole height cannot tell from an arrival below them.
		const anchor = streamBox?.querySelector('li.entry') ?? null;
		const place = () => (anchor && anchor.isConnected ? anchor.getBoundingClientRect().top + box.scrollTop : null);
		const heightBefore = box.scrollHeight;
		const anchorBefore = place();
		const shownBefore = shown.length;
		// A stretch can hold nothing the thread displays (state changes, usage, turn markers; the reader's filters):
		// reading on until a row appears, the history ends or a failure stops it keeps the thread from opening empty
		// with history behind it (IMM-2830). The cap keeps a session of only hidden kinds from walking its whole past.
		for (let pages = 1; ; pages++) {
			await ctrl.loadOlder();
			await tick();
			// Another session was opened meanwhile: it starts at its own bottom, and this load is not its.
			if (s.id !== id) return;
			if (shown.length > shownBefore || s.olderError !== null || !s.hasOlder || pages >= HISTORY_AUTO_PAGES) break;
		}
		const anchorAfter = place();
		const grown = anchorBefore !== null && anchorAfter !== null ? anchorAfter - anchorBefore : box.scrollHeight - heightBefore;
		if (grown > 0) scrollContainerTo(box, box.scrollTop + grown);
		if (shown.length <= shownBefore && s.olderError === null && s.hasOlder) stalled = true;
	}
	$effect(() => {
		const el = sentinel;
		const ready = armed && !stalled && !paging && !s.loadingOlder && s.olderError === null;
		if (!el || !ready || typeof IntersectionObserver === 'undefined') return;
		const io = new IntersectionObserver((hits) => {
			if (hits.some((h) => h.isIntersecting)) void loadOlderKeepingPlace();
		});
		io.observe(el);
		return () => io.disconnect();
	});

	$effect(() => {
		const agent = s.view?.roots[0]?.name || s.session.provider_name || 'the agent';
		const stream = all;
		// History is not news: nothing is observed until the first read has settled.
		if (!s.loaded) return;
		const start = s.windowStart;
		// Entries older than the stretch the session opened on were loaded by scrolling: history, not news.
		const older = (x: StreamEntry) => isOlderHistory(x, start);
		untrack(() => announcer.observe(stream, agent, older));
	});

	// A prompt or question waiting for the owner is said once (IMM-2576), after the first read.
	$effect(() => {
		const w = waitingFor(s.view);
		if (!s.loaded) return;
		untrack(() => announcer.observeWaiting(w));
	});

	// A new session in the same component starts silent.
	$effect.pre(() => {
		void s.id;
		announcer.reset();
	});

	/** Where focus goes when the control that had it is gone: the thread's own heading. */
	function focusFallback() {
		heading?.focus({ preventScroll: true });
	}
</script>

<svelte:window onscroll={() => showing.scrolled()} onwheel={() => showing.interrupted()} ontouchstart={() => showing.interrupted()} onkeydown={(e) => (e.key === 'ArrowUp' || e.key === 'PageUp' || e.key === 'Home') && showing.interrupted()} />

{#snippet messageActions(x: StreamEntry)}
	{@const item = x.source === 'message' && x.turn === 'queued' ? ctrl.requestOf(s.id, (x.json as SessionMessage).n) : undefined}
	{#if item}<MessageActions {item} client={ctrl.apiClient} changed={ctrl.reloadRequests} announce={(t) => announcer.say(t)} {focusFallback} />{/if}
{/snippet}

<section class="session" aria-label="Session">
	<!-- The title is in the page bar with the tabs (IMM-2667, IMM-2668), so the thread keeps a visually hidden heading for
	     focusFallback to land on. It is named "Thread: <title>", not the bare title, so heading navigation does not hear
	     the same heading twice; the bar's own heading stays the one visible title. -->
	<h2 class="visually-hidden" tabindex="-1" bind:this={heading} data-testid="thread-heading">Thread: {shownTitle(s.session.title, projectName)}</h2>
	{#if s.view?.lost}
		<div class="session-head" data-testid="session-head">
			<p class="lost" role="alert">No heartbeat from the harness: it may have stalled or lost its connection.</p>
		</div>
	{/if}

	{#if s.error}<p class="error" role="alert">{s.error}</p>{/if}

	{#if parentID}
		<p class="subof" data-testid="sub-agent-of">Sub-agent of <a href={sessionHref(parentID)}>{shownTitle(parentTitle, projectName || 'its parent session')}</a></p>
	{/if}

	<!-- The repository workspace was released after a period of no use (IMM-3136): its unpushed work is gone and a resume clones afresh. -->
	{#if s.session.repos_released_at}
		<p class="subof" role="status" data-testid="repos-released">The repository workspace (/repos) was released on {new Date(s.session.repos_released_at).toLocaleString()} because nothing used it for a while. Work in it that was not pushed is lost; resuming the session starts from a fresh clone.</p>
	{/if}

	<!-- A heading for screen-reader navigation; the stream needs no visible label (IMM-2491). -->
	<h3 class="visually-hidden">Stream</h3>
	{#if onParticipants && participants}
		<ParticipantsPanel ctrl={participants} {meID} />
	{/if}
	<div class="chat" hidden={onParticipants} data-testid="session-chat">
	<!-- The stream's own box, so its growth can be watched (IMM-2569). -->
	{#if tabs.ids.length > 0 && !phone}
		<AgentTabBar
			tabs={tabs.ids}
			active={tabs.active}
			label={(id) => kids.find((k) => k.id === id)?.name || agentLabel(s.view, s.events, id)}
			onselect={(id) => switchTabs({ ...tabs, active: id })}
			onclose={(id) => switchTabs(closeTab(tabs, id))} />
	{/if}
	{#if tabs.active !== null}
		<div class="agentbox" role="tabpanel" data-testid="agent-panel" bind:this={agentBox}>
			{#if tabCtrl?.openError}
				<p class="error" role="alert" data-testid="sub-agent-error">{tabCtrl.openError.message}</p>
			{:else if agentEntries.length === 0}
				<p class="beginning">Nothing from this agent yet.</p>
			{/if}
			<SessionStream
				times={ctrl.display?.timestamps ?? false}
				entries={agentEntries}
				pending={heldPermissions(tabConv?.view ?? s.view)}
				stale={tabStale.requests}
				answer={(tabCtrl ?? ctrl).answerPrompt}
				alwaysAllow={(tabCtrl ?? ctrl).alwaysAllowPrompt}
				pendingQuestions={heldQuestions(tabConv?.view ?? s.view)}
				answerQuestion={(tabCtrl ?? ctrl).answerQuestion}
				{meID}
				{projectFiles} />
			<!-- The stream status: what the stream is doing, at the bottom of it (IMM-2854). -->
			{#if tabCtrl}
				{#if tabConv}<StreamStatus s={tabConv} />{/if}
			{:else}
				<StreamStatus {s} agentID={tabs.active} />
			{/if}
		</div>
	{/if}
	<div bind:this={streamBox} class="streambox" hidden={tabs.active !== null}>
		{#if s.hasOlder}
			<!-- Reaching this loads the previous stretch (IMM-2585); a failed load offers a retry. -->
			<div class="older" bind:this={sentinel} data-testid="older-sentinel">
				{#if s.olderError}
					<span role="alert">{s.olderError}</span>
					<button type="button" onclick={() => void loadOlderKeepingPlace()}>Retry</button>
				{:else if s.loadingOlder}
					<span role="status">Loading earlier history…</span>
				{:else if stalled}
					<!-- The last stretch showed nothing under the filters: loading more is the reader's call. -->
					<button type="button" onclick={() => void loadOlderKeepingPlace()}>Load earlier history</button>
				{:else}
					<span class="dim">Earlier history</span>
				{/if}
			</div>
		{:else if s.historyLoaded && s.loaded}
			<p class="beginning" data-testid="session-beginning">Beginning of session</p>
		{/if}
		<SessionStream
			times={ctrl.display?.timestamps ?? false}
			{entries}
			pending={heldPermissions(s.view)}
			stale={stale.requests}
			answer={ctrl.answerPrompt}
			alwaysAllow={ctrl.alwaysAllowPrompt}
			pendingQuestions={heldQuestions(s.view)}
			answerQuestion={ctrl.answerQuestion}
			{meID}
			entryActions={messageActions}
			{projectFiles}
			childOfCall={(callID) => dispatchedChildOf(s.view, callID, kids)}
			onopenchild={(id) => switchTabs(openTab(tabs, id, s.view))}
			{typing}
			typingDone={(k) => (typing === k ? (typing = null) : undefined)}
		/>
		<!-- The stream status: what the stream is doing, at the bottom of it (IMM-2854). -->
		<StreamStatus {s} />
		{#if projectFiles}
			<BackgroundAgents {kids} events={s.events} clockOffset={s.clockOffset} projectID={projectFiles.projectID} client={ctrl.apiClient} onopenchild={(id) => switchTabs(openTab(tabs, id, s.view))} />
		{/if}
	</div>

	{#if tabs.active !== null && !stickA.pinned && stickA.unseen > 0}
		<button
			type="button"
			class="jump"
			data-testid="agent-jump"
			style:bottom={followHeight > 0 ? `calc(${followHeight}px + var(--space-s, 0.5rem))` : undefined}
			onclick={() => stickA.jump()}>
			Jump to latest ({stickA.unseen} new)
		</button>
	{/if}
	{#if tabs.active === null && !stick.pinned && stick.unseen > 0}
		<button
			type="button"
			class="jump"
			style:bottom={followHeight > 0 ? `calc(${followHeight}px + var(--space-s, 0.5rem))` : undefined}
			onclick={() => stick.jump()}>
			Jump to latest ({stick.unseen} new)
		</button>
	{/if}
	<!-- The box belongs to the session on show (IMM-3101): a dispatched sub-agent's tab writes to that session, never to the parent. A child still loading has no box. -->
	{#if tabs.active !== null && !tabConv && !tabCtrl?.openError && sessionIDOfTab(s.view, tabs.active, kids)}
		<p role="status" data-testid="sub-agent-loading">Loading the sub-agent…</p>
	{:else if tabs.active !== null && !tabConv && sessionIDOfTab(s.view, tabs.active, kids)}
		<!-- The child failed to load: its error is shown above, and no box could send to it. -->
	{:else}
	<FollowUpBox compact={phone} ctrl={tabCtrl ?? ctrl} s={tabConv ?? s} {filtersOpen} {filtersFailed} onfilters={openFilters} {agentsOpen} onagents={openAgents} {contextOpen} oncontext={openContext} bind:height={followHeight} people={participants} {meID} {goal} parentTitle={tabConv ? s.session.title : parentTitle} />
	{/if}
	</div>
	{#snippet goal()}
		{#if projectFiles}
			<!-- The session's goal (IMM-3059, IMM-3068): a button beside the permission mode button; read again on each goal_changed notice, its controls follow can_manage once the people are read. -->
			<GoalPanel client={ctrl.apiClient} projectID={projectFiles.projectID} sessionID={s.id} events={s.events} canManage={goalCanManage(participants)} />
		{/if}
	{/snippet}
	<StreamFilterDialog bind:open={filtersOpen} bind:display={ctrl.display} bind:loadFailed={filtersFailed} opener={filtersOpener} />
	<AgentsDialog bind:open={agentsOpen} {s} {ctrl} opener={agentsOpener} onopen={(id) => switchTabs(openTab(tabs, id, s.view))} />
	<ContextDialog bind:open={contextOpen} {ctrl} {s} opener={contextOpener} />
	<LiveRegion {announcer} />
</section>

<style>
	.subof {
		margin: 0;
		padding: 0.4rem 1rem;
		font-size: 0.85rem;
	}
	section {
		display: grid;
		gap: 0.75rem;
		border: var(--edge-width) solid var(--divider);
		box-shadow: var(--shadow-card);
		border-radius: 0.5rem;
		padding: 1rem;
	}

	/* Older history is put in above the reader (IMM-2585): the thread keeps their place itself (keepPlace), so the
	   browser's own scroll anchoring must not do it a second time. */
	.streambox {
		overflow-anchor: none;
	}

	/* An agent's tab (IMM-2637): shrinks to the page's width like the stream. */
	.agentbox {
		min-width: 0;
	}

	/* Whatever scrolls or focuses into view here stops below the sticky bars (IMM-2866), so the tabs and the first rows
	   of the stream are never hidden under the page's top menu or the sub-agent tabs. --stuck-h is measured by the page
	   (routes/+page.svelte); --tabs-h by AgentTabBar. Where the tabs unstick (short viewports) this leaves a little extra room. */
	h2,
	h3,
	.streambox,
	.agentbox {
		scroll-margin-top: calc(var(--stuck-h, 0px) + var(--tabs-h, 0px) + 0.5rem);
	}

	.older,
	.beginning {
		text-align: center;
		font-size: var(--text-s, 0.8rem);
		color: var(--ink-dim);
		padding: 0.5rem 0;
	}

	/* Wraps the stream and the composer without a box of its own; hidden under Participants (IMM-2557). */
	.chat {
		display: contents;
	}

	.chat[hidden] {
		display: none;
	}

	.error {
		color: var(--red);
	}

	h3 {
		font-size: 1rem;
		margin-top: 0.5rem;
	}

	/* Floats just above the sticky composer. */
	.jump {
		position: sticky;
		/* Until the follow-up area is measured (IMM-2491 review: then an inline bottom from its height wins). */
		bottom: 9rem;
		z-index: 2;
		justify-self: center;
		font: inherit;
		padding: 0.35rem 0.9rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 999px;
		background: var(--surface);
		color: inherit;
		cursor: pointer;
	}

	section {
		/* The sticky composer must not make the page scroll sideways on a phone. */
		min-width: 0;
	}

	.lost {
		color: var(--red);
	}

	.session-head {
		display: flex;
		align-items: flex-start;
		justify-content: space-between;
		gap: 1rem;
		flex-wrap: wrap;
	}

	/* A phone: the thread is the page, not a box on it (the border and padding would cost 2rem of a 320px line);
	   the head's buttons span the width, and the jump button is a touch target. */
	@media (max-width: 640px) {
		section {
			gap: var(--space-s, 0.5rem);
			border: none;
			border-radius: 0;
			padding: 0;
			/* IMM-2573: the page (app layout .content) gives 1rem of phone padding; the thread runs into it, edge to edge. */
			margin: 0 calc(-1 * var(--space-m, 1rem));
		}

		/* IMM-2590: only the stream runs to the screen's edge. The title, the tabs, an error line and the comms area keep
		   the page's own gutter, which the section's negative margin gave up. */
		.session-head,
		.error,
		.chat > :global(.follow) {
			padding-inline: var(--space-m, 1rem);
		}

		.session-head {
			flex-direction: column;
			align-items: stretch;
			gap: var(--space-s, 0.5rem);
		}

		.jump {
			min-height: var(--touch, 44px);
			padding: 0 var(--space-m, 1rem);
			/* The unmeasured fallback on a phone; the measured height wins once known. */
			bottom: 10.5rem;
		}

	}
</style>
