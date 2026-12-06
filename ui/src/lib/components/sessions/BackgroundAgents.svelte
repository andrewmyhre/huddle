<script lang="ts">
	import { onDestroy } from 'svelte';
	import { agentEventOf } from '$lib/agentEvent';
	import { stopSession, type ApiClient, type DispatchedChild, type LabEvent } from '$lib/api';
	import StopConfirm from './StopConfirm.svelte';

	/**
	 * The background agents status line (IMM-3098): "N background agents running..." above the composer, near the
	 * stream status, only while N > 0. It expands to a row per running child with its state, a ticking elapsed time,
	 * a button that opens its agent tab and Stop (with the usual confirm). The children are the session's
	 * `dispatched_children`, which the session poll keeps current; a child that finished, failed or was stopped drops off.
	 */
	let {
		kids,
		events = [],
		projectID,
		client,
		onopenchild
	}: {
		kids: readonly DispatchedChild[];
		/** The session's events: a child's start is its dispatch tool call's tool_started time. */
		events?: readonly LabEvent[];
		projectID: string;
		client?: ApiClient;
		onopenchild?: (id: string) => void;
	} = $props();

	const running = $derived(kids.filter((k) => k.status === 'running' || k.status === 'queued'));
	let open = $state(false);
	let now = $state(Date.now());
	// First sight of a child, for one whose dispatch call is not in the loaded events.
	const seen = new Map<string, number>();
	let busy = $state<Record<string, boolean>>({});
	let failure = $state('');

	const timer = setInterval(() => (now = Date.now()), 1000);
	onDestroy(() => clearInterval(timer));

	const startedAt = $derived.by(() => {
		const byCall = new Map<string, number>();
		for (const e of events) {
			const id = agentEventOf(e)?.tool_started?.tool_call_id;
			if (id) byCall.set(id, Date.parse(e.received_at));
		}
		return byCall;
	});

	function start(k: DispatchedChild): number {
		const t = k.parent_tool_call_id ? startedAt.get(k.parent_tool_call_id) : undefined;
		if (t !== undefined && !Number.isNaN(t)) return t;
		if (!seen.has(k.id)) seen.set(k.id, Date.now());
		return seen.get(k.id)!;
	}

	/** 45s, 3m 05s, 1h 02m. */
	function elapsed(ms: number): string {
		const s = Math.max(0, Math.floor(ms / 1000));
		if (s < 60) return `${s}s`;
		const m = Math.floor(s / 60);
		if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`;
		return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`;
	}

	async function stop(id: string) {
		busy[id] = true;
		failure = '';
		try {
			await stopSession(client, projectID, id);
		} catch {
			failure = 'Could not stop the sub-agent.';
		} finally {
			busy[id] = false;
		}
	}
</script>

{#if running.length > 0}
	<div class="bg" data-testid="background-agents">
		<button type="button" class="toggle" aria-expanded={open} aria-controls="bg-agents-list" onclick={() => (open = !open)}>
			<span aria-hidden="true">{open ? '▾' : '▸'}</span>
			<span role="status">{running.length === 1 ? '1 background agent running...' : `${running.length} background agents running...`}</span>
		</button>
		{#if open}
			<ul id="bg-agents-list" class="rows">
				{#each running as k (k.id)}
					<li class="row" data-testid="background-agent">
						<span class="name" title={k.name}>{k.name}</span>
						<span class="state">{k.status === 'queued' ? 'starting' : 'running'}</span>
						<span class="time" data-testid="background-agent-time">{elapsed(now - start(k))}</span>
						{#if onopenchild}
							<button type="button" class="open" aria-label={`Open ${k.name}`} onclick={() => onopenchild(k.id)}>Open</button>
						{/if}
						<StopConfirm title={k.name} busy={busy[k.id] === true} onstop={() => stop(k.id)} />
					</li>
				{/each}
			</ul>
			{#if failure}<p class="failure" role="alert">{failure}</p>{/if}
		{/if}
	</div>
{/if}

<style>
	.bg {
		margin: 0.5rem 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}
	.toggle,
	.open {
		font: inherit;
		color: inherit;
		background: none;
		border: 0;
		padding: 0.2rem 0;
		cursor: pointer;
		display: inline-flex;
		gap: 0.4rem;
	}
	.open {
		color: var(--tone-blue);
		text-decoration: underline;
	}
	.rows {
		list-style: none;
		margin: 0.25rem 0 0;
		padding: 0;
	}
	.row {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.6rem;
		padding: 0.2rem 0;
	}
	.name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		max-width: 16rem;
	}
	.time {
		font-variant-numeric: tabular-nums;
	}
	.failure {
		color: var(--red);
		margin: 0.25rem 0 0;
	}
	@media (max-width: 640px) {
		.toggle,
		.open {
			min-height: var(--touch, 44px);
		}
	}
</style>
