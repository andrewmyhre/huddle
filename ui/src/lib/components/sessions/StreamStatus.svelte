<script lang="ts">
	import type { Conv } from './sessionState';
	import HuddleSpinner from './HuddleSpinner.svelte';
	import { streamStatus } from './statusLine';

	/**
	 * The stream status (IMM-2854): the last thing in the session stream, above the composer. While a turn runs,
	 * the turning H and what the agent is doing; after a failed turn, a still red H and "Turn failed <time>: <reason>. Send a message to resume." until the
	 * next turn (IMM-2867: it is the turn that failed, the session is idle). A status region, so a change of words is announced; the words change on events, not every second.
	 */
	let {
		s,
		agentID = null,
		readonly = false,
		href
	}: {
		s: Conv;
		/** A sub-agent's tab: its own compaction, not the main stream's. */
		agentID?: string | null;
		/** IMM-3214: a stream that cannot send: a failed turn says "Turn failed <time>." and points to Open in Sessions (`href`). */
		readonly?: boolean;
		/** The session's page, for a read-only failed turn. */
		href?: string;
	} = $props();

	const status = $derived(streamStatus(s, agentID, readonly));
</script>

{#if status}
	<div class="stream-status" role="status" data-testid="stream-status" data-kind={status.kind}>
		<span class="mark"><HuddleSpinner still={status.kind === 'lost' || status.kind === 'failed'} /></span>
		<span class="label">{status.label}{#if readonly && href && status.kind === 'failed'}{' '}<a {href} target="_blank" rel="noopener">Open in Sessions</a>{/if}</span>
	</div>
{/if}

<style>
	.stream-status {
		display: flex;
		align-items: center;
		gap: 0.45rem;
		min-width: 0;
		margin: 0.5rem 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	.mark {
		display: flex;
		color: var(--tone-blue);
	}

	[data-kind='lost'] .mark,
	[data-kind='failed'] .mark {
		color: var(--red);
	}

	[data-kind='failed'] .label {
		color: var(--red);
	}

	/* A failed turn's reason and its hint wrap: truncating them would cut the hint off on a phone. */
	[data-kind='failed'] .label {
		overflow: visible;
		text-overflow: clip;
		white-space: normal;
		overflow-wrap: anywhere;
	}

	.label a {
		color: var(--accent-text);
		text-decoration: underline;
	}

	.label {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
</style>
