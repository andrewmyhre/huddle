<script lang="ts">
	import { onMount } from 'svelte';
	import {
		ApiError,
		getInstallPermissionMode,
		getOrganizationPermissionMode,
		getProjectPermissionMode,
		problemText,
		setInstallPermissionMode,
		setOrganizationPermissionMode,
		setProjectPermissionMode,
		type PermissionDefault,
		type PermissionDefaultSource,
		type PermissionMode
	} from '$lib/api';

	/**
	 * The permission mode a new session starts in (IMM-2581, IMM-2928), at one of three tiers: a project, its
	 * organization or the install. A session takes the nearest tier that is set (project, organization, install, else
	 * Ask) when it is created and can be switched on its own afterwards, so changing a default moves no session that
	 * exists. The select's first option is Inherit, labelled with what it would give. Changing it needs the right
	 * to store an always-allow rule at that tier (PermissionRules: Create in a project, plus Answer for Auto);
	 * the API is the authority, so a 403 is shown like any error. Auto asks first, and so does Inherit when it would
	 * land on Auto.
	 */
	type Scope = { tier: 'project'; id: string } | { tier: 'organization'; id: string } | { tier: 'install' };
	let { scope }: { scope: Scope } = $props();

	const MODE_NAMES: Record<PermissionMode, string> = { ask: 'Ask', accept_edits: 'Auto-accept edits', auto: 'Auto' };
	const SOURCE_NAMES: Record<PermissionDefaultSource, string> = {
		project: 'project',
		organization: 'organization',
		install: 'install',
		default: 'the built-in default'
	};
	const TIER_NAMES = { project: 'project', organization: 'organization', install: 'install' } as const;

	let current = $state<PermissionDefault | null>(null);
	let loading = $state(true);
	let loadError: string | null = $state(null);
	let error: string | null = $state(null);
	let busy = $state(false);
	// A choice waiting for its confirmation ('inherit' is only held when it would land on Auto).
	let asking = $state<PermissionMode | 'inherit' | null>(null);

	const tier = $derived(TIER_NAMES[scope.tier]);

	function read(): Promise<PermissionDefault> {
		switch (scope.tier) {
			case 'project':
				return getProjectPermissionMode(undefined, scope.id);
			case 'organization':
				return getOrganizationPermissionMode(undefined, scope.id);
			default:
				return getInstallPermissionMode(undefined);
		}
	}

	function write(mode: PermissionMode | null): Promise<PermissionDefault> {
		switch (scope.tier) {
			case 'project':
				return setProjectPermissionMode(undefined, scope.id, mode);
			case 'organization':
				return setOrganizationPermissionMode(undefined, scope.id, mode);
			default:
				return setInstallPermissionMode(undefined, mode);
		}
	}

	async function load() {
		loading = true;
		loadError = null;
		try {
			current = await read();
		} catch (e) {
			current = null;
			loadError =
				e instanceof ApiError && e.status === 403
					? `You do not have permission to see this ${tier}’s default mode.`
					: 'Could not load the default mode. Please try again.';
		} finally {
			loading = false;
		}
	}

	onMount(load);

	async function save(next: PermissionMode | null) {
		busy = true;
		error = null;
		try {
			current = await write(next);
			asking = null;
		} catch (e) {
			error =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to change the default mode.'
					: e instanceof ApiError
						? problemText(e.problem) || `The server refused that (${e.status}). Please try again.`
						: 'Could not save the default mode. Please try again.';
		} finally {
			busy = false;
		}
	}

	/** The value the select shows: the tier's own mode, or inherit. */
	const shown = $derived(asking ?? current?.ownMode ?? 'inherit');

	/** What the Inherit option reads, e.g. "Inherit (auto from organization)". */
	const inheritLabel = $derived(
		current ? `Inherit (${MODE_NAMES[current.inheritedMode].toLowerCase()} from ${SOURCE_NAMES[current.inheritedSource]})` : 'Inherit'
	);

	function onchange(e: Event) {
		const value = (e.currentTarget as HTMLSelectElement).value as PermissionMode | 'inherit';
		error = null;
		const next = value === 'inherit' ? null : value;
		if (next === (current?.ownMode ?? null)) {
			asking = null;
		} else if ((next ?? current?.inheritedMode) === 'auto') {
			asking = value;
		} else {
			void save(next);
		}
	}

	const confirmText = $derived(
		scope.tier === 'project'
			? 'New sessions in this project will allow every tool call their agents ask for, with no prompt, including commands and file changes.'
			: scope.tier === 'organization'
				? 'New sessions in every project of this organization that has no default of its own will allow every tool call their agents ask for, with no prompt, including commands and file changes.'
				: 'New sessions in every project of every organization that has no default of its own will allow every tool call their agents ask for, with no prompt, including commands and file changes.'
	);
</script>

<section class="mode" aria-labelledby="mode-heading-{scope.tier}">
	<h2 id="mode-heading-{scope.tier}">Default permission mode</h2>
	<p class="lede">
		In Ask, every tool call an agent is held on waits for a person. In Auto-accept edits, a file edit inside the working
		directory is allowed at once and the rest waits. In Auto, each is allowed at once and shown in the session as allowed
		by Auto mode. A new session takes the nearest default that is set (project, then organization, then install, else
		Ask); a session started with a project token always starts in Ask. A session can be switched on its own afterwards, and
		changing a default here moves no session that already exists.
	</p>
	{#if loading}
		<p role="status">Loading…</p>
	{:else if loadError}
		<p class="error" role="alert">{loadError}</p>
	{:else if current}
		<label class="field">
			<span>Default permission mode</span>
			<select value={shown} disabled={busy} {onchange}>
				<option value="inherit">{inheritLabel}</option>
				<option value="ask">Ask: every tool call waits for a person</option>
				<option value="accept_edits">Auto-accept edits: file edits in the working directory run without a prompt</option>
				<option value="auto">Auto: every tool call is allowed at once</option>
			</select>
		</label>
		<p class="effective" role="status">
			New sessions start in {MODE_NAMES[current.mode]}{current.source === 'default' ? ' (nothing sets a default)' : ` (from the ${SOURCE_NAMES[current.source]})`}.
		</p>
		{#if asking}
			<div class="confirm" role="group" aria-label="Make Auto the default?">
				<p>{confirmText}</p>
				<button type="button" class="button danger" disabled={busy} onclick={() => save(asking === 'inherit' ? null : (asking as PermissionMode))}>
					{busy ? 'Saving…' : asking === 'inherit' ? 'Inherit Auto' : 'Make Auto the default'}
				</button>
				<button type="button" class="button" disabled={busy} onclick={() => (asking = null)}>Cancel</button>
			</div>
		{/if}
	{/if}
	{#if error}<p class="error" role="alert">{error}</p>{/if}
</section>

<style>
	.mode {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.lede,
	.effective,
	h2 {
		margin: 0;
	}

	.lede {
		color: var(--ink-dim);
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}

	select {
		max-width: 100%;
		min-width: 0;
	}

	.confirm {
		display: flex;
		flex-wrap: wrap;
		gap: var(--space-s, 0.5rem);
		align-items: center;
	}

	.confirm p {
		margin: 0;
		flex-basis: 100%;
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}
</style>
