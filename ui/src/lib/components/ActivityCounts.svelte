<script lang="ts">
	import StateIcon from './StateIcon.svelte';
	import type { ActivityOrganizationCounts } from '$lib/api';
	import { STATE_LABELS, TONE_VAR, stateMarker, type RowState } from '$lib/activity';

	/**
	 * The Admin's "Other organizations" section (IMM-2253, design 2.8): one
	 * non-interactive line per organization the Admin does not read in full,
	 * with its name and labelled count chips. Zero chips are dimmed rather
	 * than hidden so the columns line up. There is nothing behind a line (no
	 * panel, no full view, no Stop), so a line is not a button.
	 *
	 * Running, Waiting and Not responding are now; Failed, Interrupted and
	 * Stopped are since the Updated filter (`since` names it). Waiting reads
	 * `attention`, an open request anywhere in the agent tree, as the Waiting
	 * filter on the rows does.
	 *
	 * With `orgHref` (Settings > Activity, IMM-2946) the name is a link to that path and carries the whole summary as
	 * its accessible name, so a line is still read once; the chips stay inert.
	 */
	let {
		organizations,
		since,
		orgHref
	}: { organizations: ActivityOrganizationCounts[]; since: string; orgHref?: (o: ActivityOrganizationCounts) => string } = $props();

	type Key = 'running' | 'queued' | 'attention' | 'lost' | 'failed' | 'interrupted' | 'stopped';
	const CHIPS: readonly { key: Key; state: RowState; label: string; windowed: boolean }[] = [
		{ key: 'running', state: 'running', label: STATE_LABELS.running, windowed: false },
		{ key: 'queued', state: 'queued', label: STATE_LABELS.queued, windowed: false },
		{ key: 'attention', state: 'waiting', label: 'Waiting', windowed: false },
		{ key: 'lost', state: 'lost', label: STATE_LABELS.lost, windowed: false },
		{ key: 'failed', state: 'failed', label: STATE_LABELS.failed, windowed: true },
		{ key: 'interrupted', state: 'interrupted', label: STATE_LABELS.interrupted, windowed: true },
		{ key: 'stopped', state: 'stopped', label: STATE_LABELS.stopped, windowed: true }
	];

	/** "Acme: 3 running, 1 waiting", the chips with a number only; a quiet one says so. */
	function summary(o: ActivityOrganizationCounts): string {
		const parts = CHIPS.filter((c) => o.counts[c.key] > 0).map(
			(c) => `${o.counts[c.key]} ${c.label.toLowerCase()}${c.windowed ? ` ${since}` : ''}`
		);
		return `${o.name}: ${parts.length ? parts.join(', ') : 'nothing to count'}`;
	}
</script>

<section class="others" aria-labelledby="others-h">
	<h2 id="others-h">Other organizations</h2>
	<p class="hint">Counts only. Full activity needs a role in the organization.</p>
	<p class="hint window">Failed, Interrupted and Stopped: {since}.</p>
	{#if organizations.length === 0}
		<p class="hint">There are no organizations yet.</p>
	{/if}
	<ul>
		{#each organizations as o (o.id)}
			<li data-org-id={o.id}>
				{#if orgHref}
					<a class="name link" href={orgHref(o)} aria-label={summary(o)}>{o.name}</a>
				{:else}
					<span class="sr">{summary(o)}</span>
					<span class="name" aria-hidden="true">{o.name}</span>
				{/if}
				<span class="chips" aria-hidden="true">
					{#each CHIPS as c (c.key)}
						<span class="chip" data-state={c.state} style:--tone={TONE_VAR[c.state]} data-marker={stateMarker(c.state)} class:zero={o.counts[c.key] === 0}>
							<StateIcon state={c.state} size={14} />
							<span class="n">{o.counts[c.key]}</span>
							<span class="l">{c.label}{#if c.windowed}<small>{since}</small>{/if}</span>
						</span>
					{/each}
				</span>
			</li>
		{/each}
	</ul>
</section>

<style>
	.others {
		margin-top: var(--space-l);
		padding-top: var(--space-s);
		border-top: 1px solid var(--border);
	}

	h2 {
		font-size: var(--text-s);
		text-transform: uppercase;
		letter-spacing: 0.06em;
		color: var(--ink-dim);
		margin: 0 0 var(--space-xxs);
		font-weight: var(--font-semibold);
	}

	.hint {
		margin: 0 0 var(--space-s);
		font-size: var(--text-s);
		color: var(--ink-dim);
	}

	ul {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-s);
	}

	/* Phone: a card, the name over the chips, which wrap. */
	li {
		display: grid;
		gap: var(--space-xs);
		padding: var(--space-s) var(--space-m);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: calc(var(--radius-s) * 1.25);
		background: var(--surface);
	}

	.name {
		font-weight: var(--font-semibold);
		overflow-wrap: anywhere;
	}

	.link {
		color: inherit;
		text-decoration: underline;
		min-height: 44px;
		display: inline-flex;
		align-items: center;
	}

	.link:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 2px;
	}

	/* Phone: two columns, so the numbers line up and a card is three rows;
	   the window is said once, above, instead of on each chip. */
	.chips {
		display: grid;
		grid-template-columns: repeat(2, minmax(0, 1fr));
		gap: var(--space-xs);
	}

	.chip small {
		display: none;
	}

	.chip {
		display: inline-flex;
		align-items: center;
		gap: 0.3rem;
		padding: 0.15rem 0.6rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 999px;
		font-size: var(--text-s);
		white-space: nowrap;
		color: var(--tone);
	}

	.chip .n {
		font-variant-numeric: tabular-nums;
		font-weight: var(--font-semibold);
	}

	.chip .l {
		color: var(--ink);
	}

	.chip small {
		margin-left: 0.3rem;
		color: var(--ink-dim);
		font-size: inherit;
	}

	.window {
		margin-bottom: var(--space-s);
	}

	.chip.zero {
		opacity: 0.5;
	}

	.sr {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	/* Desktop: one entry per organization, the name then the six chips in three
	   fixed columns (now, then since the Updated window), so the numbers line up down the page. */
	@media (min-width: 761px) {
		li {
			position: relative;
			grid-template-columns: minmax(8rem, 14rem) minmax(0, 1fr);
			align-items: center;
			gap: var(--space-m);
			padding: var(--space-xs) var(--space-s);
			border: 0;
			border-bottom: 1px solid var(--border);
			border-radius: 0;
			background: none;
		}

		.chips {
			display: grid;
			grid-template-columns: repeat(3, minmax(0, 1fr));
			gap: var(--space-xxs) var(--space-s);
		}

		.chip {
			border: 0;
			padding: 0;
			justify-self: start;
		}

		.chip small {
			display: inline;
		}

		.window {
			display: none;
		}
	}
</style>
