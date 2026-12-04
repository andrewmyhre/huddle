<script lang="ts">
	import { tick } from 'svelte';
	import type { Participant } from '$lib/api';
	import { userDirectory } from '$lib/userDirectory.svelte';
	import type { ParticipantsController } from './participants.svelte';

	/**
	 * The Participants tab of a session (IMM-2607): who is in it (the owner, the people who joined, and the people
	 * invited who have not yet), Invite, Cancel an invitation, Remove and Leave. The server decides every right and
	 * answers it as `you`; a control it does not allow is not drawn, and the server still refuses a stale one.
	 */
	let { ctrl, meID }: { ctrl: ParticipantsController; meID?: string } = $props();

	let inviting = $state(false);
	let filter = $state('');
	// The person whose Remove, or the caller's own Leave (id ''), waits for a second press.
	let confirming = $state<string | null>(null);
	let listEl: HTMLElement | undefined = $state();
	let root: HTMLElement | undefined = $state();
	let filterEl: HTMLInputElement | undefined = $state();

	$effect(() => userDirectory.want([...ctrl.participants.map((p) => p.user_id), ...ctrl.participants.map((p) => p.invited_by), ...ctrl.members]));

	const nameOf = (id: string) => userDirectory.author(id, meID);
	const plain = (id: string) => (meID && id === meID ? 'you' : userDirectory.author(id));
	const found = $derived(
		ctrl.candidates
			.map((id) => ({ id, name: nameOf(id) }))
			.filter((c) => c.name.toLowerCase().includes(filter.trim().toLowerCase()))
			.sort((a, b) => a.name.localeCompare(b.name))
	);

	async function openInvite() {
		inviting = !inviting;
		if (!inviting) return;
		filter = '';
		await ctrl.loadMembers();
		await tick();
		filterEl?.focus();
	}

	async function invite(id: string) {
		const name = plain(id);
		const ok = await ctrl.invite(id, name);
		await tick();
		if (ok) filterEl?.focus();
	}

	// Someone who is not in the project yet, in a personal organization's project (IMM-2739).
	let newcomer = $state('');
	let alsoAdd = $state(false);

	async function inviteNewcomer(e: SubmitEvent) {
		e.preventDefault();
		// Only members can join a session, so a newcomer is invited by adding them to the project first. The button is
		// disabled until the box is ticked; this guards a submit that gets past it.
		if (!alsoAdd) return;
		const ok = await ctrl.addAndInvite(newcomer);
		await tick();
		if (ok) {
			newcomer = '';
			filterEl?.focus();
		}
	}

	async function remove(p: Participant) {
		confirming = null;
		const ok = await ctrl.remove(p, plain(p.user_id));
		// The row is gone, so its button cannot keep focus: the list takes it.
		await tick();
		if (ok) listEl?.focus();
	}

	async function leave() {
		confirming = null;
		const ok = await ctrl.leave();
		await tick();
		if (ok) listEl?.focus();
	}

	// Remove and Leave swap in place for a confirm group, so the button that had focus goes away: focus the confirm
	// button, and put focus back on the trigger when the person keeps things as they are.
	const q = (kind: 'trigger' | 'confirm', key: string) => root?.querySelector<HTMLElement>(`[data-${kind}="${CSS.escape(key)}"]`);
	async function ask(key: string) {
		confirming = key;
		await tick();
		q('confirm', key)?.focus();
	}
	async function keep(key: string) {
		confirming = null;
		await tick();
		q('trigger', key)?.focus();
	}

	const label = (p: Participant) => (p.role === 'owner' ? 'Owner' : p.state === 'invited' ? 'Not joined yet' : 'Joined');
</script>

<section class="participants" aria-label="Participants" data-testid="participants-panel" bind:this={root}>
	<h3 class="visually-hidden">Participants</h3>
	<div class="live" role="status">{ctrl.notice}</div>
	{#if ctrl.loadError}<p class="error" role="alert">{ctrl.loadError}</p>{/if}
	{#if ctrl.actionError}<p class="error" role="alert">{ctrl.actionError}</p>{/if}

	{#if !ctrl.loaded}
		<p class="dim">Loading the participants…</p>
	{:else}
		<ul class="people" bind:this={listEl} tabindex="-1" aria-label="People in this session">
			{#each ctrl.participants as p (p.user_id)}
				{@const name = nameOf(p.user_id)}
				<li class="person" data-state={p.state}>
					<div class="who">
						<span class="name">{name}</span>
						<span class="meta">
							<span class="badge" class:owner={p.role === 'owner'} class:pending={p.state === 'invited'}>{label(p)}</span>
							{#if p.state === 'invited' && p.invited_by}<span class="by">Invited by {plain(p.invited_by)}</span>{/if}
						</span>
					</div>
					{#if ctrl.canRemove(p, meID)}
						{#if confirming === p.user_id}
							<div class="confirm" role="group" aria-label="Remove {plain(p.user_id)}?">
								<button type="button" class="button danger" data-confirm={p.user_id} disabled={ctrl.busy} onclick={() => remove(p)}>Remove {plain(p.user_id)}</button>
								<button type="button" class="button" onclick={() => keep(p.user_id)}>Keep</button>
							</div>
						{:else if p.state === 'invited'}
							<button type="button" class="button" disabled={ctrl.busy} aria-label="Cancel invitation to {plain(p.user_id)}" onclick={() => remove(p)}>Cancel invitation</button>
						{:else}
							<button type="button" class="button" disabled={ctrl.busy} aria-label="Remove {plain(p.user_id)}" data-trigger={p.user_id} onclick={() => ask(p.user_id)}>Remove</button>
						{/if}
					{/if}
				</li>
			{/each}
		</ul>

		{#if ctrl.canLeave(meID)}
			{#if confirming === ''}
				<div class="confirm" role="group" aria-label="Leave this session?">
					<button type="button" class="button danger" data-confirm="" disabled={ctrl.busy} onclick={leave}>Leave the session</button>
					<button type="button" class="button" onclick={() => keep('')}>Stay</button>
				</div>
			{:else}
				<button type="button" class="button leave" disabled={ctrl.busy} data-trigger="" onclick={() => ask('')}>Leave</button>
			{/if}
		{/if}

		{#if ctrl.you.can_invite}
			<div class="invite">
				<button
					type="button"
					class="button primary"
					aria-expanded={inviting}
					aria-controls="invite-picker"
					onclick={openInvite}>Invite</button>
				{#if inviting}
					<div id="invite-picker" class="picker">
						<label class="find">
							<span>Find a project member</span>
							<input type="search" bind:this={filterEl} bind:value={filter} autocomplete="off" />
						</label>
						{#if ctrl.membersError}
							<p class="error" role="alert">{ctrl.membersError}</p>
						{:else if !ctrl.membersLoaded}
							<p class="dim">Loading the project's members…</p>
						{:else if ctrl.candidates.length === 0}
							<p class="dim">Everyone in the project is already in this session.</p>
						{:else if found.length === 0}
							<p class="dim">No member matches “{filter.trim()}”.</p>
						{:else}
							<ul class="candidates" aria-label="Project members who are not in this session">
								{#each found as m (m.id)}
									<li>
										<span class="name">{m.name}</span>
										<button type="button" class="button" disabled={ctrl.busy} aria-label="Invite {m.name}" onclick={() => invite(m.id)}>Invite</button>
									</li>
								{/each}
							</ul>
						{/if}
						{#if ctrl.addToProjectIn}
							<form class="newcomer" aria-label="Invite someone who is not in the project" onsubmit={inviteNewcomer}>
								<label class="find">
									<span>Someone not in the project: their user id (on their Account page)</span>
									<input type="text" bind:value={newcomer} autocomplete="off" autocapitalize="off" spellcheck="false" disabled={ctrl.busy} />
								</label>
								<label class="also">
									<input type="checkbox" bind:checked={alsoAdd} disabled={ctrl.busy} />
									<span>Also add to the project as Contributor. They become a project member at once, can see the project, and can leave the project at any time.</span>
								</label>
								<p class="dim" id="newcomer-why">Only project members can join a session, so someone who is not a member can be invited only by adding them to the project. Tick the box to continue. Their sessions can spend the providers added to this personal organization.</p>
								<button type="submit" class="button" aria-describedby="newcomer-why" disabled={ctrl.busy || !alsoAdd || newcomer.trim() === ''}>Invite</button>
							</form>
						{/if}
					</div>
				{/if}
			</div>
		{/if}
	{/if}
</section>

<style>
	.participants {
		display: flex;
		flex-direction: column;
		gap: var(--space-m, 1rem);
		min-width: 0;
		padding: var(--space-m, 1rem) 0;
	}

	.live {
		min-height: 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.live:empty {
		display: none;
	}

	.error {
		margin: 0;
		color: var(--red);
	}

	.dim {
		margin: 0;
		color: var(--ink-dim);
	}

	ul {
		margin: 0;
		padding: 0;
		list-style: none;
	}

	.people:focus {
		outline: none;
	}

	.person,
	.candidates li {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s, 0.5rem);
		min-height: var(--touch, 44px);
		padding: var(--space-s, 0.5rem) 0;
		border-bottom: 1px solid var(--border);
	}

	.who {
		display: flex;
		flex-direction: column;
		gap: 2px;
		min-width: 0;
		flex: 1 1 10rem;
	}

	.name {
		overflow-wrap: anywhere;
		font-weight: var(--font-medium, 500);
	}

	.meta {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-xs, 0.4rem);
		align-items: center;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.badge {
		padding: 0 0.5em;
		border: var(--edge-control) solid var(--border);
		border-radius: 999px;
	}

	.badge.owner {
		color: var(--tone-blue);
		border-color: currentColor;
	}

	.badge.pending {
		color: var(--tone-amber);
		border-color: currentColor;
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
	}

	.button {
		min-height: var(--touch, 44px);
		padding: 0 var(--space-m, 1rem);
	}

	.button.leave {
		align-self: flex-start;
	}

	.button.danger {
		color: var(--red);
	}

	.invite {
		display: flex;
		flex-direction: column;
		gap: var(--space-s, 0.5rem);
		align-items: flex-start;
	}

	.picker {
		display: flex;
		flex-direction: column;
		gap: var(--space-s, 0.5rem);
		align-self: stretch;
		min-width: 0;
	}

	.find {
		display: flex;
		flex-direction: column;
		gap: var(--space-xxs, 0.25rem);
	}

	.newcomer {
		display: flex;
		flex-direction: column;
		gap: var(--space-s, 0.5rem);
		align-items: flex-start;
		padding-top: var(--space-s, 0.5rem);
	}

	.also {
		display: flex;
		gap: var(--space-s, 0.5rem);
		align-items: center;
		min-height: var(--touch, 44px);
	}

	.find input {
		min-height: var(--touch, 44px);
		box-sizing: border-box;
		width: 100%;
		font: inherit;
	}
</style>
