<script lang="ts">
	import AgentTree from '$lib/components/AgentTree.svelte';
	import { dismissable, live, shownAgents, type Conv } from './sessionState';
	import type { SessionController } from './sessionController.svelte';
	import ModalDialog from './ModalDialog.svelte';
	import RestartSession from './RestartSession.svelte';

	/**
	 * The session's agent tree in a modal (IMM-2491), opened by the
	 * agents-running count in the status row under the composer. It holds what
	 * the page's Agents section held: the live tree (each agent's name, state,
	 * model, activity and errors, sub-agents nested under their parent), or why
	 * there is none. It follows the live view while open.
	 *
	 * A stopped sub-agent is not listed (IMM-2625) and a running one under it
	 * attaches to the nearest agent that is; a failed one stays with a Dismiss
	 * button that retires it on the server for good. The "N agents running"
	 * count (runningAgents) counts the running agents of the same tree.
	 */
	let {
		open = $bindable(false),
		s,
		ctrl,
		opener,
		onopen
	}: {
		open: boolean;
		s: Conv;
		ctrl: Pick<SessionController, 'dismissAgent' | 'dismissError'> & Partial<Pick<SessionController, 'restart' | 'restarting' | 'restartError'>>;
		/** The count that opened it, which gets focus back on close. */
		opener?: HTMLElement | null;
		/** Open an agent's session as a tab in the stream (IMM-2637); the dialog closes. */
		onopen?: (agentID: string) => void;
	} = $props();
</script>

<ModalDialog bind:open {opener} title="Agents" titleID="agents-dialog-title" testid="agents-backdrop">
	{#if ctrl.restart}
		<!-- Restart (IMM-2641): the same action as the settings notice, so it is reachable from the agents. -->
		<div class="head" data-testid="agents-head">
			{#if ctrl.restart}
				<RestartSession ctrl={{ restart: ctrl.restart, restarting: ctrl.restarting ?? false, restartError: ctrl.restartError ?? null }} {s} />
			{/if}
		</div>
	{/if}
	{#if s.view && s.view.roots.length > 0}
		<div class="tree">
			<AgentTree roots={shownAgents(s.view.roots)} ondismiss={(id) => ctrl.dismissAgent(id)} canDismiss={dismissable} onopen={onopen && ((id) => { onopen(id); open = false; })} />
		</div>
		{#if ctrl.dismissError}<p class="error" role="alert">{ctrl.dismissError}</p>{/if}
	{:else if live(s)}
		<p class="dim">Waiting for the harness…</p>
	{:else}
		<p class="dim">No live view: the session has finished.</p>
	{/if}
</ModalDialog>

<style>
	/* A phone-wide dialog: a card wraps rather than push its state past the edge, and a long name breaks (IMM-2491).
	   Only here: the Activity panel's narrow cards keep their one line. */
	.tree :global(.card) {
		flex-wrap: wrap;
	}

	.tree :global(.name) {
		flex: 0 1 auto;
		min-width: 0;
		overflow-wrap: anywhere;
	}

	.head {
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
		margin: 0 0 0.75rem;
	}

	.error {
		margin: 0.5rem 0 0;
		color: var(--tone-red);
		font-size: var(--text-s, 0.85rem);
	}

	.dim {
		margin: 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}
</style>
