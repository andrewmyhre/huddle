<script lang="ts">
		import { agentEventOf } from '$lib/agentEvent';
	import { ApiError, problemText, stopSession, type ApiClient, type DispatchedChild, type LabEvent } from '$lib/api';
	import StopConfirm from './StopConfirm.svelte';

	/**
	 * The background agents status line (IMM-3098): "N background agents running..." above the composer, near the
	 * stream status, only while N > 0. It expands to a row per running child with its state, a ticking elapsed time,
	 * a button that opens its agent tab and Stop (with the usual confirm). The children are the session's
	 * `dispatched_children`, which the session poll keeps current; a child that finished, failed or was stopped drops off.
	 * A child whose blocking `dispatch_agent` call is still pending is not a background agent: it shows as "waiting on a
	 * sub-agent" with its own Open button, so it is left out here.
	 */
	let {
		kids,
		events = [],
		projectID,
		client,
		onopenchild,
		clockOffset = 0
	}: {
		kids: readonly DispatchedChild[];
		/** The session's events: a child's start is its dispatch tool call's tool_started time. */
		events?: readonly LabEvent[];
		projectID: string;
		client?: ApiClient;
		onopenchild?: (id: string) => void;
		/** The server's clock minus this device's, in ms (`s.clockOffset`): `received_at` is the server's time. */
		clockOffset?: number;
	} = $props();

	// A call that started and has no tool_finished yet is pending. A background dispatch settles at once, so its call is
	// finished; a call whose events are not loaded (paged out) is not in `started`, so its child is still counted.
	const pendingCalls = $derived.by(() => {
		const started = new Set<string>();
		const finished = new Set<string>();
		for (const e of events) {
			const ae = agentEventOf(e);
			if (ae?.tool_started?.tool_call_id) started.add(ae.tool_started.tool_call_id);
			if (ae?.tool_finished?.tool_call_id) finished.add(ae.tool_finished.tool_call_id);
		}
		return new Set([...started].filter((id) => !finished.has(id)));
	});
	const running = $derived(
		kids.filter((k) => (k.status === 'running' || k.status === 'queued') && !(k.parent_tool_call_id && pendingCalls.has(k.parent_tool_call_id)))
	);
	let open = $state(false);
	let toggleEl: HTMLButtonElement | undefined = $state();
	let now = $state(Date.now());
	// First sight of a child (on the server's clock), for one whose dispatch call is not in the loaded events.
	const seen = new Map<string, number>();
	let busy = $state<Record<string, boolean>>({});
	let stopping = $state<Record<string, boolean>>({});
	let failure = $state('');

	// The ticker runs only while rows are on screen.
	$effect(() => {
		if (!open || running.length === 0) return;
		now = Date.now();
		const timer = setInterval(() => (now = Date.now()), 1000);
		return () => clearInterval(timer);
	});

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
		if (!seen.has(k.id)) seen.set(k.id, Date.now() + clockOffset);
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
			// Stop stays disabled until the next refresh drops the row.
			stopping[id] = true;
		} catch (e) {
			const why = e instanceof ApiError ? problemText(e.problem) : '';
			failure = why ? `Could not stop the sub-agent: ${why}` : 'Could not stop the sub-agent.';
		} finally {
			busy[id] = false;
		}
	}
</script>

{#if running.length > 0}
	<div class="bg" data-testid="background-agents">
		<!-- The live region is outside the button, whose children are presentational. -->
		<span role="status" class="sr-only">{running.length === 1 ? '1 background agent running' : `${running.length} background agents running`}</span>
		<button type="button" class="toggle" bind:this={toggleEl} aria-expanded={open} aria-controls="bg-agents-list" onclick={() => (open = !open)}>
			<span aria-hidden="true">{open ? '▾' : '▸'}</span>
			<span>{running.length === 1 ? '1 background agent running...' : `${running.length} background agents running...`}</span>
		</button>
		<div id="bg-agents-list" hidden={!open}>
			<ul class="rows">
				{#each running as k (k.id)}
					<li class="row" data-testid="background-agent">
						<span class="name" title={k.name}>{k.name}</span>
						<span class="state">{stopping[k.id] ? 'stopping' : k.status === 'queued' ? 'starting' : 'running'}</span>
						<span class="time" data-testid="background-agent-time">{elapsed(now + clockOffset - start(k))}</span>
						{#if onopenchild}
							<button type="button" class="open" aria-label={`Open ${k.name}`} onclick={() => onopenchild(k.id)}>Open</button>
						{/if}
						<StopConfirm title={k.name} busy={busy[k.id] === true || stopping[k.id] === true} onstop={() => stop(k.id)} afterStop={() => toggleEl} />
					</li>
				{/each}
			</ul>
			{#if failure}<p class="failure" role="alert">{failure}</p>{/if}
		</div>
	</div>
{/if}

<style>
	.bg {
		position: relative;
		margin: 0.5rem 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}
	.sr-only {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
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
