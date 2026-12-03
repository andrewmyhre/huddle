<script lang="ts">
	import { onMount, untrack } from 'svelte';
	import ProjectProtectedNamespaces from './ProjectProtectedNamespaces.svelte';
	import {
		listProjectEgress,
		listDiscoveredEgress,
		addProjectEgress,
		deleteProjectEgress,
		getProjectInternetEgress,
		setProjectInternetEgress,
		problemText,
		ApiError,
		type ProjectEgressEntry,
		type AddProjectEgressInput,
		type DiscoveredNamespace,
		type DiscoveredService
	} from '$lib/api';

	/**
	 * A project's network allow-list (IMM-2465, ADR 0002 section 10): the
	 * in-cluster namespaces and Services its sessions may reach, and (IMM-2762)
	 * custom CIDR rules to hosts outside the cluster. Nothing
	 * is reachable by default. Everyone who can open the page sees the list;
	 * only a caller holding ProjectEgress Create and Delete (`canEdit`) sees
	 * the picker of discovered targets and the remove buttons. The API is the
	 * authority, so a 403 or a 422 (with the reason) is shown as it comes.
	 */
	let { projectID, canEdit = false, isGlobalAdmin = false }: { projectID: string; canEdit?: boolean; isGlobalAdmin?: boolean } = $props();

	let entries: ProjectEgressEntry[] = $state([]);
	let discovered: DiscoveredNamespace[] = $state([]);
	// 'off' covers a 503: discovery is disabled, or still reading the cluster.
	let discovery: 'idle' | 'ready' | 'off' | 'failed' | 'forbidden' = $state('idle');
	let loading = $state(true);
	let listError: string | null = $state(null);
	let actionError: string | null = $state(null);
	let notice: string | null = $state(null);
	let busy = $state(false);
	let filter = $state('');
	// The internet egress toggle (IMM-2486): null until read, or when the
	// read failed (internetError says why).
	let internet: boolean | null = $state(null);
	let internetError: string | null = $state(null);

	function describe(e: unknown, what: string): string {
		if (e instanceof ApiError) {
			if (e.status === 403) return `You do not have permission to ${what} this project’s network access.`;
			if (e.status === 404) return 'That entry is already gone.';
			if (e.status === 409) return 'That is already on the allow-list.';
			if (e.status === 503) return 'Network discovery is not enabled on this server, or is still reading the cluster.';
			const text = problemText(e.problem);
			if (text !== '') return text;
			return `The server refused that (${e.status}). Please try again.`;
		}
		return 'Something went wrong. Please try again.';
	}

	async function loadEntries() {
		try {
			entries = await listProjectEgress(undefined, projectID);
			listError = null;
		} catch (e) {
			entries = [];
			listError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this project’s network access.'
					: 'Could not load the allow-list. Please try again.';
		}
	}

	async function loadDiscovered() {
		if (!canEdit) return;
		try {
			discovered = await listDiscoveredEgress(undefined, projectID);
			discovery = 'ready';
		} catch (e) {
			discovered = [];
			discovery = e instanceof ApiError ? (e.status === 503 ? 'off' : e.status === 403 ? 'forbidden' : 'failed') : 'failed';
		}
	}

	async function loadInternet() {
		try {
			internet = (await getProjectInternetEgress(undefined, projectID)).enabled;
			internetError = null;
		} catch (e) {
			internet = null;
			internetError =
				e instanceof ApiError && e.status === 403
					? 'You do not have permission to see this project’s internet access.'
					: 'Could not load the internet access setting. Please try again.';
		}
	}

	// Like the allow-list's checkboxes, a refused change puts the box back.
	async function toggleInternet(box: HTMLInputElement) {
		const want = box.checked;
		if (busy) {
			box.checked = !want;
			return;
		}
		busy = true;
		actionError = null;
		notice = null;
		try {
			internet = (await setProjectInternetEgress(undefined, projectID, want)).enabled;
			notice = `Internet access ${internet ? 'turned on' : 'turned off'}. ${internet ? 'Running sessions can use it at once.' : 'Running sessions lose it at once, including connections already open.'}`;
		} catch (e) {
			actionError = describe(e, 'change');
		} finally {
			busy = false;
			box.checked = internet === true;
		}
	}

	async function load() {
		loading = true;
		await Promise.all([loadEntries(), loadInternet()]);
		loading = false;
	}

	onMount(load);

	// The discovery list is read once the caller is known to hold the write
	// permission: /me can answer after the tab mounted, so this follows
	// canEdit, not the mount (the same pattern as ProjectImages, IMM-2484).
	$effect(() => {
		if (canEdit) untrack(loadDiscovered);
	});

	const clusterEntry = $derived(entries.find((e) => e.kind === 'cluster'));
	const nsEntry = (ns: string) => entries.find((e) => e.kind === 'namespace' && e.namespace === ns);
	// A Service entry that allows every selectable port (no port named).
	const svcEntry = (ns: string, svc: string) =>
		entries.find((e) => e.kind === 'service' && e.namespace === ns && e.service === svc && !e.port);

	// Why a Service cannot be chosen: its first unselectable port's reason, only when none of its ports is selectable.
	function svcReason(s: DiscoveredService): string | null {
		if (s.ports.some((p) => p.selectable)) return null;
		return s.ports.find((p) => !p.selectable)?.reason_text || 'It has no port that can be reached.';
	}

	const needle = $derived(filter.trim().toLowerCase());
	// A namespace whose own name matches shows all its Services; otherwise only the matching ones.
	const shown = $derived(
		discovered
			.map((n) => {
				if (needle === '') return { n, services: n.services };
				if (n.name.toLowerCase().includes(needle)) return { n, services: n.services };
				return { n, services: n.services.filter((s) => s.name.toLowerCase().includes(needle)) };
			})
			.filter((v) => needle === '' || v.services.length > 0 || v.n.name.toLowerCase().includes(needle))
	);

	// Entries the discovery no longer lists (or lists as not selectable targets at all).
	function notFound(e: ProjectEgressEntry): boolean {
		if (discovery !== 'ready' || e.kind === 'cluster' || e.kind === 'cidr' || e.floor) return false;
		const n = discovered.find((d) => d.name === e.namespace);
		if (!n) return true;
		if (e.kind === 'namespace') return false;
		const s = n.services.find((x) => x.name === e.service);
		if (!s) return true;
		return e.port ? !s.ports.some((p) => p.port === e.port) : false;
	}

	// A custom rule in words: "192.168.77.29/32 (TCP 8123)", "(UDP, every port)", "(every protocol and port)".
	function cidrWords(e: { cidr?: string; protocol?: string; ports?: number[] | null }): string {
		const proto = e.protocol ? e.protocol.toUpperCase() : '';
		const ports = e.ports ?? [];
		if (proto === '') return `${e.cidr} (every protocol and port)`;
		if (ports.length === 0) return `${e.cidr} (${proto}, every port)`;
		return `${e.cidr} (${proto} ${ports.join(', ')})`;
	}

	function label(e: ProjectEgressEntry): string {
		if (e.kind === 'cidr') return cidrWords(e);
		if (e.kind === 'cluster') return 'Whole cluster (except Huddle’s own and system namespaces)';
		if (e.kind === 'namespace') return `${e.namespace} (every pod and port in it)`;
		return `${e.namespace} / ${e.service}${e.port ? ` : ${e.port}` : ''}`;
	}

	// add and remove answer whether the server accepted the change. A second
	// tap while one is in flight is dropped, not queued.
	async function add(input: AddProjectEgressInput, what: string): Promise<boolean> {
		if (busy) return false;
		busy = true;
		actionError = null;
		notice = null;
		try {
			await addProjectEgress(undefined, projectID, input);
			notice = `${what} added. Running sessions can use it at once.`;
			await loadEntries();
			return true;
		} catch (e) {
			actionError = describe(e, 'change');
			if (e instanceof ApiError && e.status === 409) await loadEntries();
			return false;
		} finally {
			busy = false;
		}
	}

	async function remove(entry: ProjectEgressEntry): Promise<boolean> {
		if (busy) return false;
		busy = true;
		actionError = null;
		notice = null;
		try {
			await deleteProjectEgress(undefined, projectID, entry.id);
			notice = `${label(entry)} removed. Running sessions lose that access at once, including connections already open.`;
			await loadEntries();
			return true;
		} catch (e) {
			actionError = describe(e, 'change');
			if (e instanceof ApiError && e.status === 404) await loadEntries();
			return false;
		} finally {
			busy = false;
		}
	}

	// The custom CIDR rule form (IMM-2762). Checked here only for shape so a
	// typo answers at once; the server is the authority on the floor and on
	// everything else, and its reason is shown as it comes.
	let ruleCIDR = $state('');
	let ruleProtocol: '' | 'tcp' | 'udp' = $state('tcp');
	let rulePorts = $state('');
	let ruleError: string | null = $state(null);

	const looksLikeCIDR = (v: string) =>
		/^(\d{1,3}\.){3}\d{1,3}(\/\d{1,2})?$/.test(v) || (/^[0-9a-fA-F:]+(\/\d{1,3})?$/.test(v) && v.includes(':'));

	// The ports as numbers, or an error: "80, 8123" (commas or spaces), 1 to 65535, at most 16.
	function parsePorts(v: string): { ports: number[] } | { error: string } {
		const parts = v.split(/[\s,]+/).filter((x) => x !== '');
		if (parts.length > 16) return { error: 'Name at most 16 ports.' };
		const ports: number[] = [];
		for (const p of parts) {
			if (!/^\d{1,5}$/.test(p) || Number(p) < 1 || Number(p) > 65535) return { error: `“${p}” is not a port (1 to 65535).` };
			ports.push(Number(p));
		}
		return { ports };
	}

	// Reads select.value directly: the test DOM (happy-dom) does not implement
	// :checked for <option>, which bind:value on <select> relies on (as in
	// ProviderForm).
	function onProtocolChange(e: Event) {
		ruleProtocol = (e.currentTarget as HTMLSelectElement).value as '' | 'tcp' | 'udp';
	}

	async function addRule(ev: SubmitEvent) {
		ev.preventDefault();
		ruleError = null;
		const cidr = ruleCIDR.trim();
		if (!looksLikeCIDR(cidr)) {
			ruleError = 'Enter an address or a range, such as 192.168.77.29 or 192.168.77.0/24.';
			return;
		}
		const parsed = ruleProtocol === '' ? { ports: [] as number[] } : parsePorts(rulePorts);
		if ('error' in parsed) {
			ruleError = parsed.error;
			return;
		}
		const input: AddProjectEgressInput = { kind: 'cidr', cidr };
		if (ruleProtocol !== '') input.protocol = ruleProtocol;
		if (parsed.ports.length > 0) input.ports = parsed.ports;
		const ok = await add(input, cidr);
		if (ok) {
			ruleCIDR = '';
			rulePorts = '';
		}
	}

	// A checkbox's `checked` is one-way: when the server refuses, the state it
	// is bound to does not change, so the browser's own tick must be undone by
	// hand or the box would claim access the server did not grant.
	async function toggleNamespace(n: DiscoveredNamespace, box: HTMLInputElement) {
		const existing = nsEntry(n.name);
		const ok = existing ? await remove(existing) : await add({ kind: 'namespace', namespace: n.name }, n.name);
		if (!ok) box.checked = existing !== undefined;
	}

	async function toggleCluster(box: HTMLInputElement) {
		const existing = clusterEntry;
		const ok = existing ? await remove(existing) : await add({ kind: 'cluster' }, 'The whole cluster');
		if (!ok) box.checked = existing !== undefined;
	}

	// Ticking a Service whose only entry names one port adds a whole-Service
	// entry beside the port entry; both stay on the list.
	async function toggleService(ns: string, s: DiscoveredService, box: HTMLInputElement) {
		const existing = svcEntry(ns, s.name);
		const ok = existing ? await remove(existing) : await add({ kind: 'service', namespace: ns, service: s.name }, `${ns} / ${s.name}`);
		if (!ok) box.checked = existing !== undefined;
	}

	// Namespaces start collapsed (a cluster can have a hundred or more). One
	// opens when the user opens it, while a filter is typed, or when it holds
	// an entry.
	let expanded: Set<string> = $state(new Set());
	const holdsEntry = (ns: string) => entries.some((e) => e.namespace === ns);
	const forcedOpen = (ns: string) => needle !== '' || holdsEntry(ns);
	const isOpen = (ns: string) => forcedOpen(ns) || expanded.has(ns);
	function onToggle(ns: string, ev: Event) {
		// A toggle the page caused by forcing it open is not the user's choice.
		if (forcedOpen(ns)) return;
		const next = new Set(expanded);
		if ((ev.currentTarget as HTMLDetailsElement).open) next.add(ns);
		else next.delete(ns);
		expanded = next;
	}
</script>

<section class="network" aria-labelledby="network-heading">
	<h2 id="network-heading">Network</h2>
	<p class="lede">
		The services inside the cluster, and the hosts outside it, this project’s sessions may reach. Nothing is reachable
		unless it is listed here. Changes reach running sessions at once.
	</p>

	{#if actionError}
		<p class="error" role="alert">{actionError}</p>
	{/if}
	{#if notice}
		<p class="notice" role="status">{notice}</p>
	{/if}

	{#if loading}
		<p role="status">Loading network access…</p>
	{:else}
		<h3>Internet</h3>
		{#if internetError}
			<p class="error" role="alert">{internetError}</p>
		{:else if canEdit}
			<label class="check">
				<input type="checkbox" checked={internet === true} disabled={busy} onchange={(ev) => toggleInternet(ev.currentTarget)} />
				<span class="name">Allow internet access</span>
			</label>
		{:else}
			<p class="internet-state">Internet access is {internet ? 'on' : 'off'}.</p>
		{/if}
		<p class="meta">Public addresses on ports 80 and 443 (HTTP and HTTPS) only; never the LAN or the cluster’s internal addresses.</p>

		<h3>Allowed</h3>
		{#if listError}
			<p class="error" role="alert">{listError}</p>
		{:else if entries.length === 0}
			<p class="empty">No in-cluster or custom network access is allowed.</p>
		{:else}
			<ul class="list" aria-label="Allow-list">
				{#each entries as e (e.id)}
					<li class="row">
						<div class="row-main">
							<code class="name">{label(e)}</code>
							{#if e.floor}
								<span class="meta">Protected (granted by Admin)</span>
							{/if}
							{#if notFound(e)}
								<span class="meta warn">not found: the cluster no longer lists it, so it is skipped at launch</span>
							{/if}
						</div>
						{#if canEdit && !e.floor}
							<button type="button" class="button danger" onclick={() => remove(e)} disabled={busy} aria-label={`Remove ${label(e)}`}>
								Remove
							</button>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}

		{#if !canEdit}
			<p class="meta">Only an organization admin can change this list.</p>
		{:else}
			<h3>Add custom rule</h3>
			<form class="rule" onsubmit={addRule} aria-label="Add custom rule">
				<div class="field">
					<label for="rule-cidr">Address or range (CIDR)</label>
					<input id="rule-cidr" type="text" bind:value={ruleCIDR} placeholder="192.168.77.29 or 192.168.77.0/24" autocomplete="off" autocapitalize="off" spellcheck="false" />
				</div>
				<div class="field">
					<label for="rule-protocol">Protocol</label>
					<select id="rule-protocol" value={ruleProtocol} onchange={onProtocolChange}>
						<option value="tcp">TCP</option>
						<option value="udp">UDP</option>
						<option value="">Any protocol, every port</option>
					</select>
				</div>
				<div class="field">
					<label for="rule-ports">Ports</label>
					<input
						id="rule-ports"
						type="text"
						bind:value={rulePorts}
						disabled={ruleProtocol === ''}
						placeholder="8123, 443 (empty: every port)"
						inputmode="numeric"
						autocomplete="off"
						spellcheck="false"
					/>
				</div>
				{#if ruleError}
					<p class="error" role="alert">{ruleError}</p>
				{/if}
				<div><button type="submit" class="button primary" disabled={busy}>Add custom rule</button></div>
			</form>
			<p class="meta">
				A custom rule reaches hosts outside the cluster, such as a device on the LAN. It can never reach the cluster’s own
				addresses (its nodes, pods and services), loopback or link-local space: a range that contains them is allowed
				without them, and one inside them is refused.
			</p>
		{/if}

		{#if isGlobalAdmin}
			<ProjectProtectedNamespaces {projectID} grants={entries.filter((e) => e.floor)} onChanged={loadEntries} />
		{/if}

		{#if !canEdit}
			<!-- read-only: nothing to pick from -->
		{:else if discovery === 'off'}
			<p class="empty" role="status">Network discovery is not enabled on this server.</p>
			<div><button type="button" class="button" onclick={loadDiscovered}>Check again</button></div>
		{:else if discovery === 'forbidden'}
			<p class="error" role="alert">You do not have permission to browse the cluster’s services.</p>
		{:else if discovery === 'failed'}
			<p class="error" role="alert">Could not load the cluster’s services. Please try again.</p>
			<div><button type="button" class="button" onclick={loadDiscovered}>Try again</button></div>
		{:else if discovery === 'ready'}
			<h3>Add access</h3>
			<label class="check">
				<input type="checkbox" checked={clusterEntry !== undefined} disabled={busy} onchange={(ev) => toggleCluster(ev.currentTarget)} aria-label="Whole cluster" />
				<span class="name">Whole cluster (except Huddle’s own and system namespaces)</span>
			</label>
			<p class="meta">
				A namespace allow reaches every pod and every port in it, not only the pods behind a Service. The whole cluster
				covers every namespace but Huddle’s own and the system ones, and a Huddle or project namespace made after a
				session launches is reachable from that session until its next launch or the next change to this project’s network rules.
			</p>
			<div class="field">
				<label for="network-filter">Filter by namespace or service</label>
				<input id="network-filter" type="search" bind:value={filter} autocomplete="off" spellcheck="false" />
			</div>
			{#if shown.length === 0}
				<p class="empty">{discovered.length === 0 ? 'The cluster lists nothing to choose from.' : 'Nothing matches that filter.'}</p>
			{:else}
				<ul class="tree" aria-label="Discovered namespaces">
					{#each shown as { n, services } (n.name)}
						{@const whole = nsEntry(n.name)}
						<li class="ns">
						<details open={isOpen(n.name)} ontoggle={(ev) => onToggle(n.name, ev)}>
							<summary>
								<span class="name">{n.name}</span>
								<span class="meta">{clusterEntry ? 'in the whole cluster' : whole ? 'whole namespace allowed' : `${n.services.length} Service${n.services.length === 1 ? '' : 's'}`}</span>
							</summary>
							<label class="check">
								<input
									type="checkbox"
									checked={whole !== undefined}
									disabled={busy}
									onchange={(ev) => toggleNamespace(n, ev.currentTarget)}
									aria-label={`Namespace ${n.name}`}
								/>
								<span class="name">Allow every pod and port in {n.name}</span>
							</label>
							<ul class="services" aria-label={`Services in ${n.name}`}>
								{#each services as s (s.name)}
									{@const sr = svcReason(s)}
									{@const direct = svcEntry(n.name, s.name)}
									<li class:dim={sr !== null}>
										<label class="check">
											<input
												type="checkbox"
												checked={whole !== undefined || direct !== undefined}
												disabled={busy || whole !== undefined || (sr !== null && direct === undefined)}
												onchange={(ev) => toggleService(n.name, s, ev.currentTarget)}
												aria-label={`Service ${n.name} / ${s.name}`}
											/>
											<span class="name">{s.name}</span>
											<span class="meta">{s.ports.map((p) => p.port).join(', ')}</span>
										</label>
										{#if whole !== undefined && sr === null}
											<span class="meta">Included by the namespace</span>
										{/if}
										{#if sr}
											<span class="meta">Not selectable: {sr}</span>
										{/if}
									</li>
								{/each}
							</ul>
						</details>
						</li>
					{/each}
				</ul>
			{/if}
		{/if}
	{/if}
</section>

<style>
	.network {
		display: grid;
		gap: var(--space-s, 0.5rem);
		margin-top: var(--space-l, 1.5rem);
		min-width: 0;
	}

	h3 {
		margin: var(--space-s, 0.5rem) 0 0;
		font-size: 1rem;
	}

	.internet-state {
		margin: 0;
	}

	.lede,
	.empty {
		margin: 0;
		color: var(--ink-dim);
	}

	.error {
		margin: 0;
		color: var(--tone-red);
	}

	.notice {
		margin: 0;
		color: var(--tone-green, inherit);
	}

	.list,
	.tree,
	.services {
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
		min-width: 0;
	}

	.row-main {
		display: grid;
		gap: 0.15rem;
		min-width: 0;
	}

	.name {
		overflow-wrap: anywhere;
	}

	.meta {
		margin: 0;
		color: var(--ink-dim);
		font-size: 0.85rem;
		overflow-wrap: anywhere;
	}

	.warn {
		color: var(--tone-amber);
	}

	.dim {
		opacity: 0.6;
	}

	summary {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
		cursor: pointer;
		flex-wrap: wrap;
	}

	.check {
		display: flex;
		align-items: center;
		gap: var(--space-s, 0.5rem);
		min-height: 44px;
		flex-wrap: wrap;
	}

	.check input {
		width: 1.25rem;
		height: 1.25rem;
	}

	.field {
		display: grid;
		gap: var(--space-xs, 0.25rem);
		min-width: 0;
	}

	.field label {
		font-weight: var(--font-semibold);
	}

	.rule .button {
		min-height: 44px;
	}

	.rule {
		display: grid;
		gap: var(--space-s, 0.5rem);
		min-width: 0;
	}

	.field input,
	.field select {
		font: inherit;
		min-height: 44px;
		padding: 8px 10px;
		border: var(--edge-control) solid var(--border);
		border-radius: var(--radius-xs);
		background: var(--surface);
		color: var(--ink);
		max-width: 30rem;
		width: 100%;
		box-sizing: border-box;
	}
</style>
