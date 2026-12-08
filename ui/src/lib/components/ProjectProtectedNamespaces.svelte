<script lang="ts">
	import { onMount } from 'svelte';
	import {
		listEgressFloor,
		addEgressGrant,
		deleteEgressGrant,
		problemText,
		ApiError,
		type FloorNamespace,
		type ProjectEgressEntry,
		type AddEgressGrantInput
	} from '$lib/api';

	/**
	 * The "Protected namespaces" section of a project's Network tab (IMM-2915,
	 * ADR 0002 D1): the system and infrastructure namespaces the allow-list
	 * cannot name, which the global Admin may grant this project one at a time
	 * ("Whole network" reaches them anyway, IMM-3114).
	 * Mounted for the global Admin only; the API is the authority and refuses
	 * everyone else, and its refusal text (403, 422) is shown as it comes.
	 * `grants` are the project's floor entries from the normal allow-list;
	 * `onChanged` asks the parent to reload it after a grant or a revoke.
	 */
	let {
		projectID,
		grants,
		onChanged
	}: { projectID: string; grants: ProjectEgressEntry[]; onChanged: () => Promise<void> | void } = $props();

	let floor: FloorNamespace[] = $state([]);
	let status: 'loading' | 'ready' | 'off' | 'failed' = $state('loading');
	let error: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);

	// What granting each namespace exposes. Everything else gets the generic line only.
	const GENERIC_WARNING =
		'Protected: this is a system or infrastructure namespace. A grant lets every session of this project reach it, and sessions can run code.';
	const SPECIFIC_WARNING: Record<string, string> = {
		'kube-system': 'It holds the cluster’s own components (DNS, networking, the control plane’s helpers).',
		'longhorn-system': 'It serves the storage UI, which can delete volumes and the data on them.',
		argocd: 'It holds CI and deploy credentials: reaching it can change what runs in the cluster.',
		woodpecker: 'It runs CI pipelines and holds the credentials they use: reaching it can run or change them.',
		registry: 'It is the image registry: reaching it can read and replace the images the cluster runs.'
	};
	const HUDDLE_WARNING = 'It is an earlier Huddle deployment, which may hold its own API and data.';
	// The grantable huddle* namespaces are the old Huddle's (huddle-go* is core and never listed as grantable).
	const specificWarning = (name: string): string | undefined => SPECIFIC_WARNING[name] ?? (name.startsWith('huddle') ? HUDDLE_WARNING : undefined);
	const warningsFor = (name: string): string[] => [GENERIC_WARNING, ...(specificWarning(name) ? [specificWarning(name) as string] : [])];

	// Why a core namespace can never be granted.
	function coreReason(name: string): string {
		if (name.startsWith('huddle-go')) return 'Huddle Go itself (its API, database and Redis).';
		if (name.startsWith('proj-')) return 'It holds other projects’ sessions.';
		if (name === 'ingress-nginx') return 'It reaches every Ingress in the cluster.';
		return 'It holds cluster secrets.';
	}

	function describe(e: unknown, what: string): string {
		if (e instanceof ApiError) {
			const text = problemText(e.problem);
			if (e.status === 404) return 'That grant is already gone.';
			if (e.status === 409) return 'That is already granted.';
			if (e.status === 503) return 'Network discovery is not enabled on this server, or is still reading the cluster.';
			if (text !== '') return text;
			if (e.status === 403) return `Only the global Admin can ${what} a protected namespace.`;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function loadFloor() {
		status = 'loading';
		try {
			floor = await listEgressFloor();
			status = 'ready';
		} catch (e) {
			floor = [];
			status = e instanceof ApiError && e.status === 503 ? 'off' : 'failed';
		}
	}

	onMount(loadFloor);

	// A grant whose namespace (or Service) the floor no longer lists, because it was deleted or hidden:
	// it would otherwise have no revoke anywhere. Only judged once the floor has loaded.
	function stranded(g: ProjectEgressEntry): boolean {
		const n = floor.find((f) => f.name === g.namespace);
		if (!n || !n.grantable) return true;
		return g.kind === 'service' && !n.services.some((s) => s.name === g.service);
	}
	const floorReady = () => status === 'ready';
	const orphans = $derived(floorReady() ? grants.filter((g) => g.floor && stranded(g)) : []);
	const grantsIn = (ns: string) => grants.filter((g) => g.floor && g.namespace === ns && !stranded(g));
	const wholeGrant = (ns: string) => grantsIn(ns).find((g) => g.kind === 'namespace');
	const svcGrant = (ns: string, svc: string) => grantsIn(ns).find((g) => g.kind === 'service' && g.service === svc && !g.port);

	function words(g: ProjectEgressEntry): string {
		return g.kind === 'namespace' ? `${g.namespace} (every pod and port in it)` : `${g.namespace} / ${g.service}${g.port ? ` : ${g.port}` : ''}`;
	}

	async function grant(input: AddEgressGrantInput, what: string) {
		if (busy) return;
		busy = true;
		error = null;
		notice = null;
		try {
			await addEgressGrant(undefined, projectID, input);
			notice = `${what} granted. Running sessions can reach it at once.`;
			await onChanged();
		} catch (e) {
			error = describe(e, 'grant');
			if (e instanceof ApiError && e.status === 409) await onChanged();
		} finally {
			busy = false;
		}
	}

	async function revoke(g: ProjectEgressEntry) {
		if (busy) return;
		busy = true;
		error = null;
		notice = null;
		try {
			await deleteEgressGrant(undefined, projectID, g.id);
			notice = `${words(g)} revoked. Running sessions lose that access at once, including connections already open.`;
			await onChanged();
		} catch (e) {
			error = describe(e, 'revoke');
			if (e instanceof ApiError && e.status === 404) await onChanged();
		} finally {
			busy = false;
		}
	}
</script>

<section class="protected" aria-labelledby="protected-heading">
	<h3 id="protected-heading">Protected namespaces</h3>
	<p class="meta">
		Only the global Admin sees this. The allow-list cannot name these; here one can be granted to this project, a namespace or a
		single Service at a time. “Whole network” already reaches them.
	</p>

	{#if error}
		<p class="error" role="alert">{error}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if status === 'loading'}
		<p role="status">Loading protected namespaces…</p>
	{:else if status === 'off'}
		<p class="empty" role="status">Network discovery is not enabled on this server.</p>
		<div><button type="button" class="button" onclick={loadFloor}>Check again</button></div>
	{:else if status === 'failed'}
		<p class="error" role="alert">Could not load the protected namespaces. Please try again.</p>
		<div><button type="button" class="button" onclick={loadFloor}>Try again</button></div>
	{:else if floor.length === 0}
		<p class="empty">The cluster lists no protected namespaces.</p>
	{:else}
		<ul class="tree" aria-label="Protected namespaces">
			{#each floor as n (n.name)}
				{@const whole = wholeGrant(n.name)}
				{@const mine = grantsIn(n.name)}
				<li class="ns" class:dim={!n.grantable} data-namespace={n.name}>
					<details open={mine.length > 0}>
						<summary>
							<span class="name">{n.name}</span>
							{#if !n.grantable}
								<span class="meta">Not grantable</span>
							{:else if mine.length > 0}
								<span class="meta">granted</span>
							{/if}
						</summary>
						{#if !n.grantable}
							<p class="meta" data-testid={`core-${n.name}`}>Never grantable, by anyone: {coreReason(n.name)}</p>
						{:else}
							<ul class="warnings" aria-label={`Warnings for ${n.name}`}>
								{#each warningsFor(n.name) as w (w)}
									<li class="meta warn">{w}</li>
								{/each}
							</ul>
							{#if mine.length > 0}
								<ul class="list" aria-label={`Grants in ${n.name}`}>
									{#each mine as g (g.id)}
										<li class="row">
											<code class="name">{words(g)}</code>
											<button type="button" class="button danger" disabled={busy} onclick={() => revoke(g)} aria-label={`Revoke ${words(g)}`}>
												Revoke
											</button>
										</li>
									{/each}
								</ul>
							{/if}
							{#if !whole}
								<div>
									<button
										type="button"
										class="button"
										disabled={busy}
										onclick={() => grant({ namespace: n.name }, n.name)}
										aria-label={`Grant namespace ${n.name}`}
									>
										Grant whole namespace
									</button>
								</div>
							{/if}
							<ul class="services" aria-label={`Services in ${n.name}`}>
								{#each n.services as s (s.name)}
									{@const selectable = s.ports.some((p) => p.selectable)}
									{@const direct = svcGrant(n.name, s.name)}
									<li class:dim={!selectable}>
										<span class="name">{s.name}</span>
										<span class="meta">{s.ports.map((p) => p.port).join(', ')}</span>
										{#if whole}
											<span class="meta">Included by the namespace grant</span>
										{:else if direct}
											<span class="meta">granted</span>
										{:else if !selectable}
											<span class="meta">Not selectable: {s.ports.find((p) => !p.selectable)?.reason_text || 'It has no port that can be reached.'}</span>
										{:else}
											<button
												type="button"
												class="button"
												disabled={busy}
												onclick={() => grant({ namespace: n.name, service: s.name }, `${n.name} / ${s.name}`)}
												aria-label={`Grant Service ${n.name} / ${s.name}`}
											>
												Grant Service
											</button>
										{/if}
									</li>
								{/each}
							</ul>
						{/if}
					</details>
				</li>
			{/each}
		</ul>
	{/if}

	{#if orphans.length > 0}
		<h4>Other grants</h4>
		<p class="meta">These are no longer in the cluster or are hidden, so they are not listed above. Revoke them here.</p>
		<ul class="list" aria-label="Other grants">
			{#each orphans as g (g.id)}
				<li class="row">
					<code class="name">{words(g)}</code>
					<span class="meta warn">no longer in the cluster or hidden</span>
					<button type="button" class="button danger" disabled={busy} onclick={() => revoke(g)} aria-label={`Revoke ${words(g)}`}>Revoke</button>
				</li>
			{/each}
		</ul>
	{/if}
</section>

<style>
	.protected {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}
	h4 {
		margin: var(--space-s, 0.5rem) 0 0;
		font-size: 0.95rem;
	}
	h3 {
		margin: var(--space-s, 0.5rem) 0 0;
		font-size: 1rem;
	}
	.empty,
	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}
	.error {
		margin: 0;
		color: var(--tone-red);
	}
	.notice {
		margin: 0;
		color: var(--tone-green, inherit);
	}
	.warn {
		color: var(--tone-amber);
	}
	.dim {
		opacity: 0.6;
	}
	.tree,
	.services,
	.list,
	.warnings {
		list-style: none;
		margin: 0;
		padding: 0;
		display: grid;
		gap: var(--space-xs, 0.25rem);
	}
	.services {
		padding-left: var(--space-m, 1rem);
	}
	.row {
		display: flex;
		align-items: center;
		justify-content: space-between;
		gap: var(--space-s, 0.5rem);
		flex-wrap: wrap;
	}
	.name {
		overflow-wrap: anywhere;
	}
	summary {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
		cursor: pointer;
		flex-wrap: wrap;
	}
	.button {
		min-height: 44px;
	}
</style>
