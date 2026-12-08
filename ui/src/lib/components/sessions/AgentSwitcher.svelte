<script lang="ts">
	import { sessionChrome, type ChromeAgent } from './sessionChrome.svelte';
	import { switcherSections } from './agentSwitcherList';

	/**
	 * The agent switcher on a phone's session name (IMM-3104): "Main ▾" opens a menu of Main and each sub-agent session
	 * with its status, in place of the agent tabs row. A badge counts the background agents running. It is a button
	 * that discloses a list of buttons (the showing agent has aria-current), so the keyboard needs only Tab and Escape. It closes on
	 * Escape, a press outside and focus moving out, and focus goes into the list when it opens.
	 *
	 * The live sub-agents come first, then the five most recently ended; older ended ones fold behind "N finished"
	 * (IMM-3115), shown while the showing agent is among them.
	 */
	const chrome = $derived(sessionChrome.current);
	const sections = $derived(switcherSections(chrome?.agents ?? []));
	let open = $state(false);
	let moreOpen = $state(false);
	const showOlder = $derived(moreOpen || sections.older.some((a) => a.id === chrome?.active));

	$effect(() => {
		if (!open) moreOpen = false;
	});
	let button: HTMLButtonElement | undefined = $state();
	let root: HTMLElement | undefined = $state();
	let list: HTMLElement | undefined = $state();

	$effect(() => {
		if (open) list?.querySelector<HTMLElement>('[aria-current="true"], button')?.focus();
	});
	function outside(e: Event) {
		if (open && root && !root.contains(e.target as Node)) open = false;
	}
	function onfocusout(e: FocusEvent) {
		const to = e.relatedTarget as Node | null;
		if (open && to && root && !root.contains(to)) open = false;
	}

	function pick(id: string | null) {
		chrome?.select(id);
		open = false;
		button?.focus();
	}
	function onkeydown(e: KeyboardEvent) {
		if (e.key === 'Escape' && open) {
			e.stopPropagation();
			open = false;
			button?.focus();
		}
	}
</script>

{#snippet agent(a: ChromeAgent)}
	<li>
		<button type="button" aria-current={chrome?.active === a.id ? 'true' : undefined} data-agent-id={a.id} onclick={() => pick(a.id)}>
			<span class="pip {a.status}" aria-hidden="true"></span>{a.label}<span class="visually-hidden">{`, ${a.status}`}</span>
		</button>
	</li>
{/snippet}

<svelte:window onpointerdown={outside} />
{#if chrome}
	<!-- svelte-ignore a11y_no_static_element_interactions -->
	<div class="switcher" data-testid="agent-switcher" bind:this={root} {onkeydown} {onfocusout}>
		<button
			type="button"
			bind:this={button}
			class="trigger"
			data-testid="agent-switcher-button"
			aria-expanded={open}
			aria-controls="agent-switcher-list"
			aria-label="Agent: {chrome.activeLabel}{chrome.running > 0 ? `, ${chrome.running} running` : ''}"
			onclick={() => (open = !open)}
		>
			<span class="name">{chrome.activeLabel}</span>
			<span class="caret" aria-hidden="true">▾</span>
			{#if chrome.running > 0}<span class="badge" data-testid="agent-switcher-badge" aria-hidden="true">{chrome.running}</span>{/if}
		</button>
		{#if open}
			<ul class="menu" id="agent-switcher-list" bind:this={list} aria-label="Agents" data-testid="agent-switcher-menu">
				<li>
					<button type="button" aria-current={chrome.active === null ? 'true' : undefined} onclick={() => pick(null)}>
						<span class="pip" aria-hidden="true"></span>Main
					</button>
				</li>
				{#each [...sections.live, ...sections.recent] as a (a.id)}
					{@render agent(a)}
				{/each}
				{#if sections.older.length > 0}
					<li>
						<button
							type="button"
							class="more"
							data-testid="agent-switcher-more"
							aria-expanded={showOlder}
							onclick={() => (moreOpen = !showOlder)}
						>
							<span class="caret" aria-hidden="true">{showOlder ? '▾' : '▸'}</span>{sections.older.length} finished
						</button>
					</li>
					{#if showOlder}
						{#each sections.older as a (a.id)}
							{@render agent(a)}
						{/each}
					{/if}
				{/if}
			</ul>
		{/if}
	</div>
{/if}

<style>
	.switcher {
		position: relative;
		flex: none;
		min-width: 0;
	}

	.trigger {
		position: relative;
		display: inline-flex;
		align-items: center;
		gap: 0.2rem;
		max-width: 7rem;
		min-height: var(--touch, 44px);
		padding: 0 0.4rem;
		font: inherit;
		border: none;
		background: none;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.name {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.badge {
		position: absolute;
		top: 0.2rem;
		right: -0.1rem;
		min-width: 1rem;
		height: 1rem;
		border-radius: 999px;
		background: var(--accent);
		color: var(--text-on-accent);
		font-size: 0.7rem;
		font-weight: 700;
		line-height: 1rem;
		text-align: center;
	}

	.menu {
		position: absolute;
		top: 100%;
		left: 0;
		z-index: 20;
		display: grid;
		min-width: 12rem;
		max-width: 80vw;
		margin: 0;
		padding: 0.25rem;
		list-style: none;
		background: var(--surface, var(--page));
		border: 1px solid var(--border);
		border-radius: 0.5rem;
		box-shadow: 0 4px 16px var(--shadow);
	}

	.menu button {
		display: flex;
		align-items: center;
		gap: 0.5rem;
		width: 100%;
		min-height: var(--touch, 44px);
		padding: 0 0.6rem;
		font: inherit;
		text-align: left;
		border: none;
		border-radius: 0.35rem;
		background: none;
		color: inherit;
		cursor: pointer;
	}

	.menu button[aria-current='true'] {
		font-weight: 600;
		background: color-mix(in srgb, var(--accent) 14%, transparent);
	}

	.menu button.more {
		color: var(--ink-dim);
		font-size: 0.9em;
	}

	.pip {
		flex: none;
		width: 0.55rem;
		height: 0.55rem;
		border-radius: 50%;
		background: var(--ink-dim);
	}

	.pip.running,
	.pip.queued {
		background: var(--tone-green);
	}

	.pip.failed {
		background: var(--red);
	}
</style>
