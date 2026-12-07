<script lang="ts">
	import type { ParticipantsController } from './participants.svelte';
	import { sessionChrome } from './sessionChrome.svelte';
	import { userDirectory } from '$lib/userDirectory.svelte';

	/**
	 * One participants control for a phone's top row (IMM-3104): the people in the session and the agents running, as
	 * "1 · 2", opening one list with the humans and the agents in separate groups. It replaces the Participants tab
	 * (the people count) and the status row's agents count. The list links to the Participants tab, where people are
	 * invited and removed, and opens the agent tree.
	 */
	let {
		people,
		meID,
		href,
		current = false
	}: {
		/** The Participants tab is showing: the control reads as the selected tab. */
		current?: boolean;
		people?: ParticipantsController;
		meID?: string;
		/** The Participants tab's address. */
		href: string;
	} = $props();

	const chrome = $derived(sessionChrome.current);
	const humans = $derived(people?.loaded ? people.count : undefined);
	const agents = $derived(chrome?.liveAgents ?? 0);
	const joined = $derived((people?.participants ?? []).filter((p) => p.state === 'joined'));
	let open = $state(false);
	let button: HTMLButtonElement | undefined = $state();
	let root: HTMLElement | undefined = $state();
	let panel: HTMLElement | undefined = $state();

	$effect(() => {
		if (open) panel?.querySelector<HTMLElement>('a, button')?.focus();
	});
	function outside(e: Event) {
		if (open && root && !root.contains(e.target as Node)) open = false;
	}
	function onfocusout(e: FocusEvent) {
		const to = e.relatedTarget as Node | null;
		if (open && to && root && !root.contains(to)) open = false;
	}

	$effect(() => {
		if (people) userDirectory.want(people.participants.map((p) => p.user_id));
	});
	function close() {
		open = false;
		button?.focus();
	}
	function onkeydown(e: KeyboardEvent) {
		if (e.key === 'Escape' && open) {
			e.stopPropagation();
			close();
		}
	}
</script>

<svelte:window onpointerdown={outside} />
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div class="people" data-testid="people-menu" bind:this={root} {onkeydown} {onfocusout}>
	<button
		type="button"
		bind:this={button}
		class="trigger"
		data-testid="people-menu-button"
		class:current
		aria-current={current ? 'page' : undefined}
		aria-expanded={open}
		aria-controls="people-menu-panel"
		aria-label="Participants: {humans ?? 0} {humans === 1 ? 'person' : 'people'}, {agents} {agents === 1 ? 'agent' : 'agents'} running"
		title="People and agents"
		onclick={() => (open = !open)}
	>
		<svg viewBox="0 0 24 24" width="18" height="18" aria-hidden="true" focusable="false"
			><circle cx="9" cy="8" r="3.2" /><path d="M3 20c0-3.3 2.7-6 6-6s6 2.7 6 6" /><path d="M16 5.2a3 3 0 0 1 0 5.6M18 14.4c1.8.9 3 2.9 3 5.6" /></svg
		>
		<span class="counts" data-testid="people-counts" aria-hidden="true">{humans ?? '-'} · {agents}</span>
	</button>
	{#if open}
		<div class="panel" id="people-menu-panel" bind:this={panel} data-testid="people-menu-panel">
			<section aria-label="People">
				<h3>People</h3>
				<ul>
					{#each joined as p (p.user_id)}
						<li>{userDirectory.author(p.user_id, meID)}</li>
					{:else}
						<li class="dim">No one else yet</li>
					{/each}
				</ul>
				<a {href} data-sveltekit-noscroll="" onclick={() => (open = false)}>Manage people</a>
			</section>
			<section aria-label="Agents">
				<h3>Agents</h3>
				<ul>
					<li>Main</li>
					{#each chrome?.agents ?? [] as a (a.id)}
						<li>{a.label}<span class="dim">{` · ${a.status}`}</span></li>
					{/each}
				</ul>
				<button type="button" class="link" onclick={(e) => { open = false; chrome?.showAgents(e.currentTarget); }}>Show agent tree</button>
			</section>
		</div>
	{/if}
</div>

<style>
	.people {
		position: relative;
		flex: none;
	}

	.trigger {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0 0.4rem;
		font: inherit;
		border: none;
		background: none;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.trigger.current {
		color: var(--accent);
		box-shadow: inset 0 -2px 0 var(--accent);
	}

	svg {
		fill: none;
		stroke: currentColor;
		stroke-width: 1.8;
		stroke-linecap: round;
		stroke-linejoin: round;
	}

	.counts {
		font-variant-numeric: tabular-nums;
		font-size: var(--text-s, 0.85rem);
	}

	.panel {
		position: absolute;
		top: 100%;
		right: 0;
		z-index: 20;
		display: grid;
		gap: 0.75rem;
		min-width: 13rem;
		max-width: 80vw;
		padding: 0.6rem 0.75rem;
		background: var(--surface, var(--page));
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		box-shadow: 0 4px 16px var(--shadow);
	}

	h3 {
		margin: 0 0 0.25rem;
		font-size: var(--text-s, 0.85rem);
		color: var(--ink-dim);
	}

	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}

	li {
		padding: 0.2rem 0;
	}

	.dim {
		color: var(--ink-dim);
	}

	a,
	.link {
		display: inline-flex;
		align-items: center;
		min-height: var(--touch, 44px);
		font: inherit;
		color: var(--accent);
		background: none;
		border: none;
		padding: 0;
		cursor: pointer;
		text-decoration: underline;
	}
</style>
