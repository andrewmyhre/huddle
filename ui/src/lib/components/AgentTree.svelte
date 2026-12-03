<script lang="ts">
	import type { LabAgent } from '$lib/api';
	import { agentLook } from '$lib/agentLabel';
	import { isPermanentProviderError, providerErrorText } from '$lib/providerError';

	/** A capability or template error is permanent, so it does not say the provider is failing (IMM-2719). */
	function providerErrorLine(text: string): string {
		return isPermanentProviderError(text) ? providerErrorText(text) : `Provider failing: ${text}`;
	}

	/**
	 * A live agent tree (IMM-2111): one minimal card per agent with its name,
	 * state, model and current activity on one line, sub-agents nested under
	 * their parent with connector lines.
	 *
	 * Given `onselect` (the Activity panel, IMM-2155), each agent's name is a
	 * button that reports the agent's id, and the card of the agent whose id
	 * is `selected` is marked. Without it the tree is read-only, as before.
	 *
	 * Given `ondismiss` (the Agents dialog, IMM-2625), an agent for which
	 * `canDismiss` holds gets a Dismiss button that reports its id.
	 *
	 * Given `onopen` (the Agents dialog, IMM-2637), every agent gets an Open
	 * button that reports its id.
	 */
	let {
		roots,
		onselect,
		selected = null,
		ondismiss,
		canDismiss,
		onopen
	}: {
		roots: LabAgent[];
		onselect?: (agentID: string) => void;
		selected?: string | null;
		ondismiss?: (agentID: string) => void;
		canDismiss?: (a: LabAgent) => boolean;
		onopen?: (agentID: string) => void;
	} = $props();

</script>

{#snippet node(a: LabAgent)}
	{@const look = agentLook(a)}
	<li class="node" data-agent-id={a.id}>
		<div class="card" class:selected={!!onselect && selected === a.id}>
			{#if onselect}
				<button
					type="button"
					class="name pick"
					aria-pressed={selected === a.id}
					onclick={() => onselect(a.id)}>{a.name || a.id}</button
				>
			{:else}
				<span class="name">{a.name || a.id}</span>
			{/if}
			<span class="state" data-tone={look.tone} title={look.text}>{look.text}</span>
			{#if a.model}<span class="model">{a.model}</span>{/if}
			{#if onopen}
				<button type="button" class="open" aria-label="Open {a.name || a.id}" onclick={() => onopen(a.id)}>Open</button>
			{/if}
			{#if ondismiss && canDismiss?.(a)}
				<button type="button" class="dismiss" aria-label="Dismiss {a.name || a.id}" onclick={() => ondismiss(a.id)}>Dismiss</button>
			{/if}
		</div>
		{#if a.error}<p class="error" title={a.error}>{providerErrorText(a.error)}</p>{/if}
		{#if a.provider_error}<p class="error" title={a.provider_error}>{providerErrorLine(a.provider_error)}</p>{/if}
		{#if a.children.length > 0}
			<ul class="children" aria-label="Sub-agents of {a.name || a.id}">
				{#each a.children as c (c.id)}
					{@render node(c)}
				{/each}
			</ul>
		{/if}
	</li>
{/snippet}

<ul class="tree" aria-label="Agent tree">
	{#each roots as a (a.id)}
		{@render node(a)}
	{/each}
</ul>

<style>
	.tree,
	.children {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: 0.3rem;
	}

	.children {
		/* The vertical connector runs down the left of the children. */
		margin-top: 0.3rem;
		padding-left: 1.25rem;
	}

	.node {
		position: relative;
		min-width: 0;
	}

	/* Each child gets an elbow from the vertical line to its card. */
	.children > .node::before {
		content: '';
		position: absolute;
		left: -0.75rem;
		top: -0.3rem;
		width: 0.65rem;
		height: 1.2rem;
		border-left: 1px solid var(--border);
		border-bottom: 1px solid var(--border);
		border-bottom-left-radius: 4px;
	}

	/* A child with a later sibling carries the vertical line on past its elbow. */
	.children > .node:not(:last-child)::after {
		content: '';
		position: absolute;
		left: -0.75rem;
		top: 0.9rem;
		bottom: -0.3rem;
		border-left: 1px solid var(--border);
	}

	.card {
		display: flex;
		align-items: baseline;
		gap: 0.5rem;
		min-width: 0;
		padding: 0.3rem 0.5rem;
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: var(--radius-xs);
		font-size: var(--text-s);
	}

	.name {
		flex: none;
		font-weight: var(--font-semibold);
	}

	/* A pickable name: it reads as the name, with a link's colour. Long
	   names shrink with an ellipsis rather than push the state off. */
	.pick {
		flex: none;
		max-width: 50%;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		font: inherit;
		font-weight: var(--font-semibold);
		text-align: left;
		padding: 0;
		border: 0;
		background: none;
		color: var(--tone-blue);
		cursor: pointer;
	}

	.pick:hover {
		text-decoration: underline;
	}

	.pick:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	.card.selected {
		border-color: var(--tone-blue);
		background: color-mix(in srgb, var(--tone-blue) 10%, transparent);
	}

	.card.selected .pick {
		color: inherit;
	}

	/* The label shrinks with an ellipsis rather than push the card past a phone's edge; the full text is its title. */
	.state {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		font-weight: var(--font-medium);
		color: var(--tone-gray);
	}

	.state[data-tone='blue'] {
		color: var(--tone-blue);
	}
	.state[data-tone='green'] {
		color: var(--tone-green);
	}
	.state[data-tone='amber'] {
		color: var(--tone-amber);
	}
	.state[data-tone='red'] {
		color: var(--tone-red);
	}

	/* Open (IMM-2637): the same 44px target; it takes the card's end and Dismiss follows it. */
	.open {
		flex: none;
		margin-left: auto;
		min-height: 2.75rem;
		padding: 0 0.75rem;
		font: inherit;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: none;
		color: inherit;
		cursor: pointer;
	}

	.open + .dismiss {
		margin-left: 0;
	}

	.open:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	/* Dismiss (IMM-2625): a 44px tall target at the card's end, for a phone. */
	.dismiss {
		flex: none;
		margin-left: auto;
		min-height: 2.75rem;
		padding: 0 0.75rem;
		font: inherit;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: none;
		color: inherit;
		cursor: pointer;
	}

	.dismiss:hover {
		background: color-mix(in srgb, var(--tone-red) 10%, transparent);
	}

	.dismiss:focus-visible {
		outline: 2px solid var(--tone-blue);
		outline-offset: 1px;
	}

	/* In a narrow card (the Activity panel) the model gives way before the
	   name and the state do. */
	.model {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		white-space: nowrap;
		text-overflow: ellipsis;
		color: var(--ink-dim);
	}

	.error {
		margin: 0.2rem 0 0 0.5rem;
		font-size: var(--text-s);
		color: var(--tone-red);
	}
</style>
